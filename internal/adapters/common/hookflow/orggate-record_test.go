package hookflow

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The pack the organization rule record is checked against: rules of every
// scope, one per kind of result.
const (
	orgRuleBackend   = "aaaaaaaa-0000-4000-8000-000000000001" // organization: the edit breaks it
	orgRuleDocs      = "aaaaaaaa-0000-4000-8000-000000000002" // group: the edit passes it
	orgRuleJudged    = "aaaaaaaa-0000-4000-8000-000000000003" // organization, judged: cannot be checked here
	orgRuleRepo      = "aaaaaaaa-0000-4000-8000-000000000004" // repository scope: not organization policy
	orgRuleFrontend  = "aaaaaaaa-0000-4000-8000-000000000005" // organization: the edit is outside its trigger
	orgRuleText      = "SENTINEL_ORG_RULE_TEXT never edit the backend"
	orgRuleLabel     = "SENTINEL_ORG_RULE_LABEL"
	orgCoreReason    = "SENTINEL_CORE_REASON"
	orgFindingReason = "SENTINEL_FINDING_REASON"
)

func orgRecordRules() []orgconstraints.Rule {
	rule := func(uid, scope, trigger, check string) orgconstraints.Rule {
		return orgconstraints.Rule{RuleUID: uid, RuleRevisionUID: strings.Replace(uid, "aaaaaaaa", "bbbbbbbb", 1), ScopeType: scope,
			Label: orgRuleLabel, Status: "active", Instruction: orgRuleText, Trigger: json.RawMessage(trigger), Check: json.RawMessage(check),
			OnViolation: "block", OnTimeout: "allow"}
	}
	deny := func(glob string) string { return `{"kind":"path_scope","deny":["` + glob + `"],"allow":[]}` }
	return []orgconstraints.Rule{
		rule(orgRuleBackend, "org", `{"paths":["**"]}`, deny("example-backend/**")),
		rule(orgRuleDocs, "group", `{"paths":["**"]}`, deny("docs/**")),
		rule(orgRuleJudged, "org", `{"paths":["**"]}`, `{"engine":"judge","criterion":"`+orgRuleText+`"}`),
		rule(orgRuleRepo, "repo", `{"paths":["**"]}`, deny("example-backend/**")),
		rule(orgRuleFrontend, "org", `{"paths":["frontend/**"]}`, deny("frontend/**")),
	}
}

type orgTraceRecord struct {
	line   string
	rec    trace.Record
	detail struct {
		Tool       string       `json:"tool"`
		Verdict    string       `json:"verdict"`
		Coverage   string       `json:"coverage"`
		Considered []Considered `json:"considered"`
	}
}

func orgTraceRecords(t *testing.T, dir string) []orgTraceRecord {
	t.Helper()
	var out []orgTraceRecord
	for _, line := range strings.Split(strings.TrimSpace(readTraceFiles(t, dir)), "\n") {
		var r trace.Record
		if json.Unmarshal([]byte(line), &r) != nil || r.Stage != trace.StagePerCall || r.Outcome != OrgPerCallOutcome {
			continue
		}
		got := orgTraceRecord{line: line, rec: r}
		raw, _ := json.Marshal(r.Detail)
		if err := json.Unmarshal(raw, &got.detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, got)
	}
	return out
}

// runOrgRecord runs one governed Edit of example-backend/a.ts in organization
// mode, with Core answering ans, and returns the organization rule records
// the call wrote and the activity it ran under.
func runOrgRecord(t *testing.T, ans client.Evaluation) ([]orgTraceRecord, TraceActivity, string) {
	t.Helper()
	dir := withTraceDir(t)
	a := NewTraceActivity("claude-code", "PreToolUse")
	gov := &orgGovernor{rules: orgRecordRules(), answers: []client.Evaluation{ans}}
	_, _, org := runOrgGateIn(t, WithTraceActivity(context.Background(), a), gov)
	return orgTraceRecords(t, dir), a, org.Scope.Checkout
}

// wantRows checks the rows by rule: result, source, method and grade.
func wantRows(t *testing.T, got []Considered, want map[string]Considered) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("rows = %+v, want %d rows", got, len(want))
	}
	for _, c := range got {
		w, ok := want[c.RuleUID]
		if !ok {
			t.Fatalf("unexpected row %+v", c)
		}
		if c.Result != w.Result || c.Source != w.Source || c.Method != w.Method || c.Grade != w.Grade || c.Quiet != w.Quiet ||
			c.RevisionUID != strings.Replace(c.RuleUID, "aaaaaaaa", "bbbbbbbb", 1) || c.Label != "" || c.Reason != "" {
			t.Fatalf("row %s = %+v, want %+v", c.RuleUID, c, w)
		}
	}
}

// assertContentFree fails when the record carries the call's input, its
// paths, a rule's text or label, or a reason.
func assertContentFree(t *testing.T, line, root string) {
	t.Helper()
	for _, leaked := range []string{root, "example-backend", "a.ts", `"old_string"`, `"new_string"`, orgRuleText, "SENTINEL_ORG_RULE",
		orgRuleLabel, orgCoreReason, orgFindingReason, "Do not edit"} {
		if strings.Contains(line, leaked) {
			t.Fatalf("the organization rule record carries %q: %s", leaked, line)
		}
	}
}

// Core held the call on the organization rule the edit breaks: that rule is
// the only one that breaks. The group rule passed, the judged rule Core did
// not name is no row (only Core judges it), and the repository-scope and untriggered rules are not
// organization policy for this call. The record is joined to the call by
// its hook invocation and carries no content.
func TestOrgRuleRecordCoreHeld(t *testing.T) {
	recs, a, root := runOrgRecord(t, client.Evaluation{Verdict: client.VerdictBlock, Reason: orgCoreReason,
		ConstraintDecision: &client.ConstraintDecision{DecisionID: "dec-held", Readiness: "ready", Unresolved: []client.ConstraintFinding{{
			FindingID: "f-held", RuleUID: orgRuleBackend, Label: orgRuleLabel, Result: "violation", Path: "example-backend/a.ts",
			Approver: "admin", Reason: orgFindingReason}}}})
	if len(recs) != 1 {
		t.Fatalf("%d organization rule records, want one", len(recs))
	}
	r := recs[0]
	if r.rec.HookInvocationID != a.InvocationID || r.rec.SessionID != "sess-1" || r.rec.Provider != "claude-code" {
		t.Fatalf("record identity = %+v", r.rec)
	}
	if r.detail.Verdict != "DENY" || r.detail.Tool != "Edit" || r.detail.Coverage != "partial" {
		t.Fatalf("detail = %+v", r.detail)
	}
	wantRows(t, r.detail.Considered, map[string]Considered{
		orgRuleBackend: {Source: constraints.SourceOrg, Method: constraints.MethodExact, Result: "breaks"},
		orgRuleDocs:    {Source: constraints.SourceGroup, Method: constraints.MethodExact, Result: "ok"},
	})
	assertContentFree(t, r.line, root)
}

// Core allowed the call: no rule breaks, even the one the local facts found
// violated, and a rule Core only noted, judged or exact, is advisory and
// quiet, since the answer carried no warning to the agent; a judged rule is
// never undecided here.
func TestOrgRuleRecordCoreAllowed(t *testing.T) {
	recs, _, root := runOrgRecord(t, client.Evaluation{Verdict: client.VerdictAllow, Reason: orgCoreReason,
		ConstraintDecision: &client.ConstraintDecision{DecisionID: "dec-allow", Readiness: "ready", Unresolved: []client.ConstraintFinding{},
			Advisory: []client.ConstraintFinding{{FindingID: "f-note", RuleUID: orgRuleDocs, Label: orgRuleLabel, Result: "violation",
				Reason: "warned"}, {FindingID: "f-judged", RuleUID: orgRuleJudged, Result: "violation"}}}})
	if len(recs) != 1 {
		t.Fatalf("%d organization rule records, want one", len(recs))
	}
	r := recs[0]
	if r.detail.Verdict != "ALLOW" {
		t.Fatalf("verdict = %s", r.detail.Verdict)
	}
	wantRows(t, r.detail.Considered, map[string]Considered{
		orgRuleBackend: {Source: constraints.SourceOrg, Method: constraints.MethodExact, Result: "ok"},
		orgRuleDocs:    {Source: constraints.SourceGroup, Method: constraints.MethodExact, Result: "advisory", Quiet: true},
		orgRuleJudged:  {Source: constraints.SourceOrg, Method: constraints.MethodJudged, Result: "advisory", Quiet: true},
	})
	assertContentFree(t, r.line, root)
}

// A pack refresh Core asked for that left the call denied is no rule
// breaking: Core held on no rule.
func TestOrgRuleRecordRetryableDenyBreaksNoRule(t *testing.T) {
	recs, _, _ := runOrgRecord(t, client.Evaluation{Verdict: client.VerdictBlock, Reason: orgCoreReason,
		ConstraintDecision: &client.ConstraintDecision{Readiness: "ready", Retryable: true, Reason: "constraint_policy_changed",
			Unresolved: []client.ConstraintFinding{{FindingID: "f-r", RuleUID: orgRuleBackend, Result: "violation"}}}})
	if len(recs) == 0 {
		t.Fatal("no organization rule record")
	}
	for _, r := range recs {
		for _, c := range r.detail.Considered {
			if c.Result == "breaks" {
				t.Fatalf("a retryable deny broke a rule: %+v", c)
			}
		}
	}
}

// Without Core's decision there is nothing to record: an unreachable Core
// (no client) writes no organization rule record, and nor does a Core that
// did not answer the escalation.
func TestOrgRuleRecordNeedsCoresDecision(t *testing.T) {
	t.Run("no client", func(t *testing.T) {
		dir := withTraceDir(t)
		isolateConfig(t)
		org := &OrgGate{Scope: constraints.Scope{Provider: "claude-code", AgentID: "agent-1", Checkout: t.TempDir(), SessionID: "sess-1"},
			Remote: func() string { return "github.com/example-co/example-fe" }}
		gate := EnforceGate{Contract: testContract{approval: "ask"}, Org: org,
			Evaluator: Evaluator{NewClient: func(*log.Logger) (Governor, error) { return nil, errors.New("offline") }},
			Record:    func(decision.Decision, ApplyResult) {}}
		var out strings.Builder
		gate.Run(WithTraceActivity(context.Background(), NewTraceActivity("claude-code", "PreToolUse")), discard(), &out, editTarget{root: org.Scope.Checkout})
		if recs := orgTraceRecords(t, dir); len(recs) != 0 {
			t.Fatalf("an unreachable Core wrote %d organization rule records", len(recs))
		}
	})
	t.Run("not decided by Core", func(t *testing.T) {
		dir := withTraceDir(t)
		att := &orgAttempt{facts: orgconstraints.Facts{Coverage: "complete"}}
		(&OrgGate{}).record(NewTraceActivity("claude-code", "PreToolUse"), "Edit", att, EvaluationFailOpen("control plane unreachable"), ApplyResult{Refused: true})
		if recs := orgTraceRecords(t, dir); len(recs) != 0 {
			t.Fatalf("a call Core did not decide wrote %d organization rule records", len(recs))
		}
	})
	t.Run("standalone rule files", func(t *testing.T) {
		dir := withTraceDir(t)
		att := &orgAttempt{facts: orgconstraints.Facts{Coverage: "complete"}}
		dec := EvaluationDecision(client.Evaluation{Verdict: client.VerdictAllow})
		standalone := &OrgGate{Source: orgSourceStub{}}
		standalone.record(NewTraceActivity("claude-code", "PreToolUse"), "Edit", att, dec, ApplyResult{})
		if recs := orgTraceRecords(t, dir); len(recs) != 0 {
			t.Fatalf("the standalone gate wrote %d organization rule records", len(recs))
		}
	})
}

// orgSourceStub stands for the developer's own rule files (standalone mode).
type orgSourceStub struct{}

func (orgSourceStub) FetchConstraintPack(context.Context, string, string, string) (client.ConstraintPack, error) {
	return client.ConstraintPack{}, errors.New("not used")
}
