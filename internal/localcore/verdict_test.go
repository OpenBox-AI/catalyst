package localcore

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// vectorID turns a vector's readable id ("r-b", "act-1") into the UUID the
// facts schema requires, the same one every time.
func vectorID(s string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("vector\x00"+s)).String()
}

// vectorPack is the vector's snapshot as a pack: every rule repo-agnostic
// (org scope), so applicability is the snapshot's own.
func vectorPack(in decide.Input) orgconstraints.Pack {
	p := orgconstraints.Pack{PackVersion: 1, AgentID: testAgent, Readiness: in.Snapshot.Readiness,
		Generation: in.Snapshot.Generation, PolicyHash: in.Snapshot.PolicyHash, Rules: []orgconstraints.Rule{}}
	if in.Facts != nil {
		p.Repo = in.Facts.Repo
	}
	for _, r := range in.Snapshot.Rules {
		p.Rules = append(p.Rules, orgconstraints.Rule{RuleUID: vectorID(r.RuleUID), RuleRevisionUID: vectorID(r.RuleRevisionUID),
			ScopeType: "org", Label: r.Label, Status: r.Status, Instruction: r.Instruction, CheckKind: r.CheckKind,
			OnViolation: r.OnViolation, OnTimeout: r.OnTimeout, ReasonPolicy: "optional", Owner: r.Owner})
	}
	return p
}

// vectorFacts is the vector's facts as the hook would report them. A
// vector without facts becomes facts with no results: the hook always
// reports, and an unreported rule is unavailable exactly as with no facts.
func vectorFacts(t *testing.T, in decide.Input, continuation string) orgconstraints.Facts {
	t.Helper()
	type occ struct {
		Path        string `json:"path"`
		Fingerprint string `json:"fingerprint"`
	}
	type res struct {
		RuleUID         string `json:"rule_uid"`
		RuleRevisionUID string `json:"rule_revision_uid"`
		Result          string `json:"result"`
		ReasonCode      string `json:"reason_code,omitempty"`
		Occurrences     []occ  `json:"occurrences,omitempty"`
	}
	f := in.Facts
	if f == nil {
		f = &decide.Facts{ActionID: "act-0", AttemptID: "att-0", Repo: "github.com/example-co/example-fe",
			PackGeneration: in.Snapshot.Generation, PackPolicyHash: in.Snapshot.PolicyHash}
	}
	doc := map[string]any{
		"facts_version": 1, "action_id": vectorID(f.ActionID), "attempt_id": vectorID(f.AttemptID), "repo": f.Repo,
		"pack":     map[string]any{"generation": f.PackGeneration, "policy_hash": f.PackPolicyHash, "etag": `"` + f.PackPolicyHash + `"`},
		"coverage": "complete",
	}
	if continuation != "" {
		doc["continuation"] = continuation
	}
	results := []res{}
	for _, r := range f.Results {
		x := res{RuleUID: vectorID(r.RuleUID), RuleRevisionUID: vectorID(r.RuleRevisionUID), Result: r.Result, ReasonCode: r.ReasonCode}
		for _, o := range r.Occurrences {
			x.Occurrences = append(x.Occurrences, occ{o.Path, o.Fingerprint})
		}
		results = append(results, x)
	}
	doc["results"] = results
	if f.ManagedSettings != nil {
		doc["host"] = map[string]any{"managed_settings": *f.ManagedSettings}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var out orgconstraints.Facts
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var vectorAction = Action{SessionID: testRun, ActivityType: "Edit", ActivityInput: json.RawMessage(`{"file_path":"/repo/a.ts"}`)}

// seedVector stores the vector's grants, suppressions and judged count so
// the local verdict sees what core's leg would load.
func seedVector(t *testing.T, st *AckStore, in decide.Input, facts orgconstraints.Facts) {
	t.Helper()
	wire, code := decide.ParseFacts(facts.Marshal())
	if code != "" {
		t.Fatalf("vector facts rejected: %s", code)
	}
	digest := decide.InputDigest(vectorAction.ActivityType, vectorAction.ActivityInput, wire)
	err := st.update(context.Background(), func(s *ackState) error {
		for i, g := range in.Grants {
			sg := storedGrant{GrantID: vectorID("grant-" + string(rune('a'+i))), Kind: g.Kind, SessionID: testRun,
				RuleRevisionUID: vectorID(g.RuleRevisionUID), InputDigest: g.InputDigest, Path: g.Path,
				Fingerprint: g.Fingerprint, ExpiresAt: g.ExpiresAt, CreatedAt: in.Now}
			if g.InputDigest == in.InputDigest {
				sg.InputDigest = digest // the grant was for this very action
			}
			if g.Kind == grantOnce {
				sg.ContinuationHash = decide.ContinuationHash(testToken)
			}
			if g.Consumed {
				sg.ConsumedAt = in.Now.Add(-time.Minute)
			}
			s.Grants = append(s.Grants, sealedGrant(t, sg))
		}
		for _, sp := range in.Suppressions {
			s.Suppressions = append(s.Suppressions, sealedSuppression(t, storedSuppression{RuleRevisionUID: vectorID(sp.RuleRevisionUID),
				Repo: sp.Repo, Path: sp.Path, CheckKind: sp.CheckKind, Fingerprint: sp.Fingerprint, CreatedAt: in.Now}))
		}
		for i := 0; i < in.JudgedInterruptions; i++ {
			s.Judged = append(s.Judged, judgedAction{SessionID: testRun, ActionID: vectorID("judged-" + string(rune('a'+i))), At: in.Now})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var verdictNames = map[int]client.Verdict{
	decide.VerdictAllow: client.VerdictAllow, decide.VerdictRequireApproval: client.VerdictRequireApproval,
	decide.VerdictBlock: client.VerdictBlock,
}

func TestLocalVerdictMatchesTheDecisionVectors(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	for _, v := range loadDecisionVectors(t) {
		t.Run(v.Name, func(t *testing.T) {
			st := OpenAckStore(t.TempDir(), testFindingRetention)
			st.now = func() time.Time { return v.Input.Now }
			facts := vectorFacts(t, v.Input, testToken)
			seedVector(t, st, v.Input, facts)
			eval, err := Evaluate(facts, vectorPack(v.Input), st, vectorAction, v.Input.Now)
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if want := verdictNames[v.Want.Verdict]; eval.Verdict != want {
				t.Fatalf("verdict = %s, want %s (%+v)", eval.Verdict, want, eval.ConstraintDecision)
			}
			if eval.Verdict == client.VerdictAllow {
				return
			}
			cd := eval.ConstraintDecision
			if cd == nil || len(cd.Unresolved) != len(v.Want.Unresolved) {
				t.Fatalf("constraint decision = %+v, want %d unresolved", cd, len(v.Want.Unresolved))
			}
			if eval.Verdict == client.VerdictRequireApproval {
				if eval.Approval == nil || eval.Approval.Approver != "self" || !eval.SelfApproval() {
					t.Fatalf("approval route = %+v, want self", eval.Approval)
				}
			}
			if eval.Reason == "" {
				t.Fatal("a deny without a reason")
			}
		})
	}
}

func TestLocalVerdictRejectsBadFactsClosed(t *testing.T) {
	st := OpenAckStore(t.TempDir(), testFindingRetention)
	var f orgconstraints.Facts
	if err := json.Unmarshal([]byte(`{"facts_version":1,"action_id":"nope","attempt_id":"nope","repo":"x","coverage":"complete","results":[]}`), &f); err != nil {
		t.Fatal(err)
	}
	eval, err := Evaluate(f, orgconstraints.Pack{Readiness: "ready", Generation: 1}, st, vectorAction, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if eval.Verdict != client.VerdictBlock || !strings.HasPrefix(eval.Reason, "constraint facts rejected: ") {
		t.Fatalf("evaluation = %+v, want a fail-closed block", eval)
	}
}

// A recorded finding is acknowledgeable through the store, and the retry
// of the same call is then admitted: the local loop end to end.
func TestLocalVerdictFindingsAreAcknowledgeable(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	var v decisionVector
	for _, c := range loadDecisionVectors(t) {
		if c.Name == "two_rules_violate_two_self_findings" {
			v = c
		}
	}
	if v.Name == "" {
		t.Fatal("vector missing")
	}
	st := OpenAckStore(t.TempDir(), testFindingRetention)
	now := time.Now().UTC()
	facts := vectorFacts(t, v.Input, "")
	pack := vectorPack(v.Input)
	eval, err := Evaluate(facts, pack, st, vectorAction, now)
	if err != nil || eval.Verdict != client.VerdictRequireApproval || len(eval.ConstraintDecision.Unresolved) != 2 {
		t.Fatalf("first attempt = %+v (%v)", eval, err)
	}
	req := client.AckRequest{RequestID: uuid.NewString(), SessionID: testRun, Channel: "prompt"}
	for _, f := range eval.ConstraintDecision.Unresolved {
		if len(f.Replies) == 0 || f.FindingID == "" {
			t.Fatalf("finding offers no reply: %+v", f)
		}
		req.Items = append(req.Items, client.AckItem{FindingID: f.FindingID, Type: "exception"})
	}
	if _, err := st.Acknowledge(context.Background(), req); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	again, err := Evaluate(vectorFacts(t, v.Input, ""), pack, st, vectorAction, now)
	if err != nil || again.Verdict != client.VerdictAllow {
		t.Fatalf("retry after the exceptions = %+v (%v)", again, err)
	}
}

func TestLocalVerdictSpendsAOnceGrantOnce(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	var v decisionVector
	for _, c := range loadDecisionVectors(t) {
		if c.Name == "once_grant_admits_the_matching_retry" {
			v = c
		}
	}
	st := OpenAckStore(t.TempDir(), testFindingRetention)
	st.now = func() time.Time { return v.Input.Now }
	facts := vectorFacts(t, v.Input, testToken)
	seedVector(t, st, v.Input, facts)
	pack := vectorPack(v.Input)
	if eval, err := Evaluate(facts, pack, st, vectorAction, v.Input.Now); err != nil || eval.Verdict != client.VerdictAllow {
		t.Fatalf("first retry = %+v (%v)", eval, err)
	}
	if eval, err := Evaluate(facts, pack, st, vectorAction, v.Input.Now); err != nil || eval.Verdict == client.VerdictAllow {
		t.Fatalf("a spent once grant admitted a second call: %+v (%v)", eval, err)
	}
}

// A violation of a warn rule is allowed: nothing waits on it and the
// developer is asked nothing, while the finding is still recorded, as
// advisory with the warned reason, so the call can be reported as warned.
func TestLocalVerdictWarnAllowsAndRecords(t *testing.T) {
	var v decisionVector
	for _, c := range loadDecisionVectors(t) {
		if c.Name == "two_rules_violate_two_self_findings" {
			v = c
		}
	}
	if v.Name == "" {
		t.Fatal("vector missing")
	}
	for i := range v.Input.Snapshot.Rules {
		v.Input.Snapshot.Rules[i].OnViolation = decide.ActionWarn
	}
	st := OpenAckStore(t.TempDir(), testFindingRetention)
	eval, err := Evaluate(vectorFacts(t, v.Input, ""), vectorPack(v.Input), st, vectorAction, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cd := eval.ConstraintDecision
	if eval.Verdict != client.VerdictAllow || eval.Approval != nil || eval.Reason != "" || cd == nil || len(cd.Unresolved) != 0 {
		t.Fatalf("evaluation = %+v, want an allow with nothing unresolved", eval)
	}
	if len(cd.Advisory) != 2 {
		t.Fatalf("advisory = %+v, want both warned findings", cd.Advisory)
	}
	for _, f := range cd.Advisory {
		if f.Reason != decide.ReasonWarned || f.Approver != decide.ApproverNone || len(f.Replies) != 0 {
			t.Errorf("finding = %+v, want a warned finding with no reply", f)
		}
	}
}
