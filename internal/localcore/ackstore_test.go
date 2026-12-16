package localcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
)

// testFindingRetention is the product default window the store tests pin.
const testFindingRetention = 7 * 24 * time.Hour

// ackFixtureNow is when flowInput's findings are recorded.
var ackFixtureNow = time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)

// openTestAckStore opens a store whose clock reads the fixture time, so the
// fixture's findings stay inside the retention window whatever the date is.
func openTestAckStore(home string) *AckStore {
	st := OpenAckStore(home, testFindingRetention)
	st.now = func() time.Time { return ackFixtureNow }
	return st
}

type decisionVector struct {
	Name  string       `json:"name"`
	Input decide.Input `json:"input"`
	Want  struct {
		Verdict    int               `json:"verdict"`
		Approver   string            `json:"approver"`
		Unresolved []json.RawMessage `json:"unresolved"`
	} `json:"want"`
}

// loadDecisionVectors reads core's frozen decision vectors, the copy the
// decide package already runs.
func loadDecisionVectors(t *testing.T) []decisionVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("decide", "testdata", "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []decisionVector `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 40 {
		t.Fatalf("only %d decision vectors", len(doc.Cases))
	}
	return doc.Cases
}

const (
	testRun   = "run-1"
	testToken = "continuation-token-for-tests-0001"
)

// TestAckStoreKeepsVectorGrantsAndSuppressions stores every vector's grants
// and suppressions, reopens the store from disk, and feeds what it serves
// back into the decider: the vector's expected decision must come out.
func TestAckStoreKeepsVectorGrantsAndSuppressions(t *testing.T) {
	ran := 0
	for _, v := range loadDecisionVectors(t) {
		if len(v.Input.Grants) == 0 && len(v.Input.Suppressions) == 0 {
			continue
		}
		ran++
		t.Run(v.Name, func(t *testing.T) {
			home := t.TempDir()
			st := openTestAckStore(home)
			st.now = func() time.Time { return v.Input.Now }
			err := st.update(context.Background(), func(s *ackState) error {
				for i, g := range v.Input.Grants {
					sg := storedGrant{GrantID: "g-" + string(rune('a'+i)), Kind: g.Kind, SessionID: testRun,
						RuleRevisionUID: g.RuleRevisionUID, InputDigest: g.InputDigest, Path: g.Path,
						Fingerprint: g.Fingerprint, ExpiresAt: g.ExpiresAt, CreatedAt: v.Input.Now}
					if g.Kind == "once" {
						sg.ContinuationHash = decide.ContinuationHash(testToken)
					}
					if g.Consumed {
						sg.ConsumedAt = v.Input.Now.Add(-time.Minute)
					}
					s.Grants = append(s.Grants, sealedGrant(t, sg))
				}
				for _, sp := range v.Input.Suppressions {
					s.Suppressions = append(s.Suppressions, sealedSuppression(t, storedSuppression{RuleRevisionUID: sp.RuleRevisionUID,
						Repo: sp.Repo, Path: sp.Path, CheckKind: sp.CheckKind, Fingerprint: sp.Fingerprint, CreatedAt: v.Input.Now}))
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}

			reopened := openTestAckStore(home)
			in := v.Input
			in.Grants = reopened.Grants(testRun, testToken, in.Now)
			in.Suppressions = nil
			if in.Facts != nil {
				in.Suppressions = reopened.Suppressions(in.Facts.Repo)
			}
			got := decide.Decide(in)
			if got.Verdict != v.Want.Verdict || got.Approver != v.Want.Approver || len(got.Unresolved) != len(v.Want.Unresolved) {
				t.Fatalf("decision = verdict %d approver %q unresolved %d, want %d %q %d",
					got.Verdict, got.Approver, len(got.Unresolved), v.Want.Verdict, v.Want.Approver, len(v.Want.Unresolved))
			}
			// Another session never sees this session's grants.
			if other := reopened.Grants("run-2", testToken, in.Now); len(other) != 0 {
				t.Fatalf("grants leaked across sessions: %+v", other)
			}
		})
	}
	if ran < 10 {
		t.Fatalf("only %d vectors exercise grants or suppressions", ran)
	}
}

// flowInput is one rule and one call that violates it at one occurrence.
func flowInput(onViolation, result string) (decide.Input, storedFinding) {
	const (
		ruleUID = "11111111-1111-4111-8111-111111111111"
		revUID  = "22222222-2222-4222-8222-222222222222"
		repo    = "local/dev/project"
		path    = "gen/a.go"
		fp      = "3333333333333333333333333333333333333333333333333333333333333333"
		digest  = "4444444444444444444444444444444444444444444444444444444444444444"
	)
	now := ackFixtureNow
	res := decide.Result{RuleUID: ruleUID, RuleRevisionUID: revUID, Result: result}
	f := storedFinding{FindingID: "55555555-5555-4555-8555-555555555555", DecisionID: "d-1", SessionID: testRun,
		Repo: repo, RuleUID: ruleUID, RuleRevisionUID: revUID, Label: "no-gen", Result: result, CheckKind: "path_scope",
		InputDigest: digest, Approver: decide.ApproverSelf, OnViolation: onViolation, ReasonPolicy: "optional",
		Unresolved: true, At: now}
	if result == decide.ResultViolation {
		res.Occurrences = []decide.Occurrence{{Path: path, Fingerprint: fp}}
		f.Path, f.Fingerprint = path, fp
	}
	if onViolation == decide.ActionBlock {
		f.Approver = decide.ApproverNone
	}
	effective := onViolation
	if effective == decide.ActionApprove {
		effective = decide.ActionAcknowledge
	}
	in := decide.Input{
		Snapshot: decide.Snapshot{Readiness: decide.ReadinessReady, Generation: 1, PolicyHash: digest,
			Rules: []decide.Rule{{RuleUID: ruleUID, RuleRevisionUID: revUID, Label: "no-gen", Status: decide.StatusActive,
				CheckKind: "path_scope", OnViolation: effective, OnTimeout: decide.ActionAcknowledge}}},
		Facts:       &decide.Facts{Repo: repo, PackGeneration: 1, PackPolicyHash: digest, Results: []decide.Result{res}},
		InputDigest: digest,
		Now:         now,
	}
	return in, f
}

// seedFinding records f as the engine records it: signed.
func seedFinding(t *testing.T, st *AckStore, f storedFinding) {
	t.Helper()
	f.Sig = testSig(t, sigFinding, f.fields())
	if err := st.update(context.Background(), func(s *ackState) error {
		s.Findings = append(s.Findings, f)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func ackRequest(id, findingID, typ string) client.AckRequest {
	return client.AckRequest{RequestID: id, SessionID: testRun, Channel: "prompt",
		Items: []client.AckItem{{FindingID: findingID, Type: typ}}}
}

func decideWithStore(st *AckStore, in decide.Input, token string) decide.Decision {
	in.Grants = st.Grants(testRun, token, in.Now)
	in.Suppressions = st.Suppressions(in.Facts.Repo)
	return decide.Decide(in)
}

func TestAckStoreExceptionGrantsTheSession(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	st := openTestAckStore(t.TempDir())
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictRequireApproval {
		t.Fatalf("before the reply verdict = %d", d.Verdict)
	}
	resp, err := st.Acknowledge(context.Background(), ackRequest("aaaaaaaa-0000-4000-8000-000000000001", f.FindingID, "exception"))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Acknowledgements) != 1 || resp.Acknowledgements[0].Grant != "session_exception" || resp.Continuation != "" {
		t.Fatalf("response = %+v", resp)
	}
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictAllow {
		t.Fatalf("after the exception verdict = %d, want allow", d.Verdict)
	}
}

func TestAckStoreWrongSuppressesTheExactMatch(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	st := openTestAckStore(t.TempDir())
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	resp, err := st.Acknowledge(context.Background(), ackRequest("aaaaaaaa-0000-4000-8000-000000000002", f.FindingID, "wrong"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Acknowledgements[0].Grant != "suppression" {
		t.Fatalf("response = %+v", resp)
	}
	sups := st.Suppressions(f.Repo)
	if len(sups) != 1 || sups[0].RuleRevisionUID != f.RuleRevisionUID || sups[0].Path != f.Path || sups[0].Fingerprint != f.Fingerprint {
		t.Fatalf("suppressions = %+v", sups)
	}
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictAllow {
		t.Fatalf("suppressed verdict = %d", d.Verdict)
	}
	// Another fingerprint is another match.
	in.Facts.Results[0].Occurrences[0].Fingerprint = "6666666666666666666666666666666666666666666666666666666666666666"
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictRequireApproval {
		t.Fatalf("a different match was suppressed: verdict %d", d.Verdict)
	}
}

func TestAckStoreUnavailableExceptionIsOnceForTheSameAction(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	st := openTestAckStore(t.TempDir())
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultUnavailable)
	seedFinding(t, st, f)
	st.now = func() time.Time { return in.Now }
	resp, err := st.Acknowledge(context.Background(), ackRequest("aaaaaaaa-0000-4000-8000-000000000003", f.FindingID, "exception"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Acknowledgements[0].Grant != "once" || resp.Continuation == "" || resp.ContinuationExpiresAt == "" {
		t.Fatalf("response = %+v", resp)
	}
	if d := decideWithStore(st, in, ""); d.Verdict == decide.VerdictAllow {
		t.Fatal("a once grant admitted a retry that presented no continuation")
	}
	d := decideWithStore(st, in, resp.Continuation)
	if d.Verdict != decide.VerdictAllow || len(d.ConsumedOnce) != 1 {
		t.Fatalf("retry with the continuation = %+v", d)
	}
	other := in
	other.InputDigest = "7777777777777777777777777777777777777777777777777777777777777777"
	if d := decideWithStore(st, other, resp.Continuation); d.Verdict == decide.VerdictAllow {
		t.Fatal("a once grant admitted another action")
	}
}

func TestAckStoreWrongOnABlockRuleIsRecordedOnly(t *testing.T) {
	home := t.TempDir()
	st := openTestAckStore(home)
	in, f := flowInput(decide.ActionBlock, decide.ResultViolation)
	seedFinding(t, st, f)
	resp, err := st.Acknowledge(context.Background(), ackRequest("aaaaaaaa-0000-4000-8000-000000000004", f.FindingID, "wrong"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Acknowledgements[0].Grant != "none" {
		t.Fatalf("response = %+v", resp)
	}
	if d := decideWithStore(st, in, resp.Continuation); d.Verdict != decide.VerdictBlock {
		t.Fatalf("a wrong reply relaxed a block rule: verdict %d", d.Verdict)
	}
	acks := st.Acknowledgements()
	if len(acks) != 1 || acks[0].Type != "wrong" || acks[0].FindingID != f.FindingID {
		t.Fatalf("the wrong reply was not recorded: %+v", acks)
	}
	_, err = st.Acknowledge(context.Background(), ackRequest("aaaaaaaa-0000-4000-8000-000000000005", f.FindingID, "exception"))
	var refusal *client.AckRefusal
	if !errors.As(err, &refusal) || refusal.Code != "not_self_acknowledgeable" {
		t.Fatalf("exception on a block rule err = %v", err)
	}
}

func TestAckStoreApproveRuleIsYoursToAcknowledge(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	st := openTestAckStore(t.TempDir())
	in, f := flowInput(decide.ActionApprove, decide.ResultViolation)
	seedFinding(t, st, f)
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictRequireApproval || d.Approver != decide.ApproverSelf {
		t.Fatalf("approve rule decision = %+v", d)
	}
	if !st.SelfApproved(f.FindingID) {
		t.Fatal("an approve rule's finding is not reported as approved by the developer")
	}
	resp, err := st.Acknowledge(context.Background(), ackRequest("aaaaaaaa-0000-4000-8000-000000000006", f.FindingID, "exception"))
	if err != nil || resp.Acknowledgements[0].Grant != "session_exception" {
		t.Fatalf("response = %+v (%v)", resp, err)
	}
}

func TestAckStoreRefusalsAndReplay(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	st := openTestAckStore(t.TempDir())
	_, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	req := ackRequest("aaaaaaaa-0000-4000-8000-000000000007", f.FindingID, "exception")
	first, err := st.Acknowledge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := st.Acknowledge(context.Background(), req)
	if err != nil || !again.Acknowledgements[0].Replayed || again.Acknowledgements[0].AcknowledgementID != first.Acknowledgements[0].AcknowledgementID {
		t.Fatalf("replay = %+v (%v)", again, err)
	}

	refused := func(req client.AckRequest, code string) {
		t.Helper()
		_, err := st.Acknowledge(context.Background(), req)
		var r *client.AckRefusal
		if !errors.As(err, &r) || r.Code != code {
			t.Fatalf("err = %v, want refusal %s", err, code)
		}
	}
	refused(ackRequest("aaaaaaaa-0000-4000-8000-000000000008", "99999999-9999-4999-8999-999999999999", "exception"), "finding_not_found")
	other := ackRequest("aaaaaaaa-0000-4000-8000-000000000009", f.FindingID, "wrong")
	other.SessionID = "run-2"
	refused(other, "session_mismatch")
	refused(ackRequest("not-a-uuid", f.FindingID, "exception"), "invalid_request")
	refused(ackRequest("aaaaaaaa-0000-4000-8000-00000000000a", f.FindingID, "wrong"), "already_acknowledged")

	g := f
	g.FindingID, g.ReasonPolicy = "88888888-8888-4888-8888-888888888888", "required"
	seedFinding(t, st, g)
	refused(ackRequest("aaaaaaaa-0000-4000-8000-00000000000b", g.FindingID, "exception"), "reason_required")
	withReason := ackRequest("aaaaaaaa-0000-4000-8000-00000000000c", g.FindingID, "exception")
	withReason.Reason = "generated by the build"
	if _, err := st.Acknowledge(context.Background(), withReason); err != nil {
		t.Fatalf("a reasoned reply was refused: %v", err)
	}
}

func TestAckStoreFileIsPrivate(t *testing.T) {
	home := t.TempDir()
	st := openTestAckStore(home)
	_, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	p := filepath.Join(home, "standalone", "acks.json")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("acks.json mode = %o, want 600", fi.Mode().Perm())
	}
}

func TestAckStoreQuarantinesACorruptFile(t *testing.T) {
	home := t.TempDir()
	p := filepath.Join(home, "standalone", "acks.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := openTestAckStore(home)
	if g := st.Grants(testRun, "", time.Now()); len(g) != 0 {
		t.Fatalf("grants from a corrupt file: %+v", g)
	}
	_, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	matches, _ := filepath.Glob(p + ".corrupt-*")
	if len(matches) != 1 {
		t.Fatalf("corrupt file not set aside: %v", matches)
	}
}

func TestAckStoreFindingRetentionFollowsConfiguredWindow(t *testing.T) {
	_, f := flowInput(decide.ActionBlock, decide.ResultViolation)
	now := f.At.Add(10 * 24 * time.Hour)
	for _, tc := range []struct {
		window time.Duration
		kept   bool
	}{{7 * 24 * time.Hour, false}, {30 * 24 * time.Hour, true}} {
		st := OpenAckStore(t.TempDir(), tc.window)
		st.now = func() time.Time { return now }
		seedFinding(t, st, f)
		if _, kept := st.FindingSession(f.FindingID); kept != tc.kept {
			t.Errorf("%v window: a 10-day-old finding kept=%v, want %v", tc.window, kept, tc.kept)
		}
	}
}
