package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// reasonContract renders the decision and its reason, so a test can read
// exactly what the developer is shown.
type reasonContract struct{}

func (reasonContract) ApprovalDecision() string   { return "ask" }
func (reasonContract) ContentFieldKeys() []string { return nil }
func (reasonContract) Render(d, reason string, _ json.RawMessage) ([]byte, string) {
	if d == "" {
		return nil, ""
	}
	return []byte(d + ": " + reason), d
}

// localEdit is an Edit of one file under a checkout.
type localEdit struct{ root, rel string }

func (localEdit) SessionID() string { return "sess-local" }
func (localEdit) ToolName() string  { return "Edit" }
func (e localEdit) ToolInput() json.RawMessage {
	b, _ := json.Marshal(map[string]any{"file_path": filepath.Join(e.root, filepath.FromSlash(e.rel)), "old_string": "a", "new_string": "b"})
	return b
}
func (localEdit) HighRisk() bool { return false }
func (localEdit) DecisionRequest(bool) decision.DecisionRequest {
	return decision.DecisionRequest{SessionID: "sess-local", Tool: client.Tool{Name: "Edit", Kind: client.ToolFile}}
}
func (localEdit) DevEvent(*client.Content) (client.DevEvent, bool) {
	return client.DevEvent{SchemaVersion: client.SchemaVersion, EventID: "evt-local", EventType: client.EventToolCall,
		SessionID: "sess-local", Timestamp: "2026-11-09T01:00:00Z", Tool: client.Tool{Name: "Edit", Kind: client.ToolFile}}, true
}

type localGateFixture struct {
	root  string
	spool string
	gate  EnforceGate
	last  decision.Decision
}

// newLocalGate is a standalone install with one repo rule file in a
// checkout that has no git remote, and the gate the adapters build for it.
func newLocalGate(t *testing.T, onViolation, onTimeout string) *localGateFixture {
	t.Helper()
	standaloneInstall(t)
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(t.TempDir(), "enforcements.jsonl"))
	t.Setenv(devconfig.EnvPendingApprovalDir, filepath.Join(t.TempDir(), "pending"))
	isolateMarkers(t)
	f := &localGateFixture{spool: t.TempDir()}
	t.Setenv(devconfig.EnvSpoolRoot, f.spool)
	t.Setenv(devconfig.EnvSpoolDir, "")
	os.Unsetenv(devconfig.EnvSpoolDir)

	root := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(filepath.Join(root, ".openbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if canon, err := filepath.EvalSymlinks(root); err == nil {
		root = canon
	}
	f.root = root
	rules := "version: 1\nrules:\n" +
		"  - label: no-forbidden\n" +
		"    instruction: Leave the forbidden directory alone\n" +
		"    check:\n      kind: path_scope\n      deny: [\"forbidden/**\"]\n" +
		"    on_violation: " + onViolation + "\n" +
		"    on_timeout: " + onTimeout + "\n" +
		"    reason_policy: optional\n" +
		"    owner: me\n"
	if err := os.WriteFile(filepath.Join(root, ".openbox", "constraints.yaml"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}

	client.OnNew = func() { t.Errorf("standalone built a server client") }
	t.Cleanup(func() { client.OnNew = nil })

	org := NewOrgGate("claude-code", "sess-local", root, root, nil,
		func(string) string { return "" }, func(string) string { return "main" })
	if org == nil {
		t.Fatal("no org gate in standalone")
	}
	f.gate = EnforceGate{
		Contract:  reasonContract{},
		Evaluator: NewEvaluator(provider.HookCeiling{Gating: 30 * time.Second}),
		Record:    func(dec decision.Decision, _ ApplyResult) { f.last = dec },
		SpoolObserve: func() {
			t.Errorf("standalone spooled the observe copy")
		},
		SpoolObserveHead: func() {
			t.Errorf("standalone spooled the observe copy at the head")
		},
		Org: org,
	}
	return f
}

func (f *localGateFixture) run(t *testing.T, rel string) string {
	t.Helper()
	var out, warning bytes.Buffer
	f.gate.Warn = func(text string) { warning.WriteString(text) }
	result := f.gate.Run(t.Context(), discard(), &out, localEdit{root: f.root, rel: rel})
	if out.Len() != 0 || result.Decision != "" || result.Refused {
		t.Fatalf("local policy changed native permissions: %+v, stdout %q", result, out.String())
	}
	return warning.String()
}

// seedHistoricalOrgFinding represents a handle already stored by an older hook.
func (f *localGateFixture) seedHistoricalOrgFinding(t *testing.T) {
	t.Helper()
	gate := f.gate.Org
	input := localEdit{root: f.root, rel: "forbidden/x.txt"}.ToolInput()
	key := constraints.NewAttempt("Edit", input, gate.Cwd, "").Fingerprint
	cd := f.last.Evaluation.ConstraintDecision
	if cd == nil || len(cd.Unresolved) == 0 {
		t.Fatal("an unresolved rule is needed for the historical fixture")
	}
	st := gate.Store.Load(gate.Scope)
	if len(st.Handles) != 0 {
		t.Fatalf("the active hook wrote a historical reply handle: %+v", st.Handles)
	}
	if _, _, err := gate.Store.RecordFindings(t.Context(), gate.Scope, cd, key, gate.now()); err != nil {
		t.Fatal(err)
	}
}

func (f *localGateFixture) assertNothingSpooled(t *testing.T) {
	t.Helper()
	_ = filepath.WalkDir(f.spool, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("standalone spooled %s", p)
		}
		return nil
	})
}

func TestGateLocalBlockRuleWarnsInsideTheForbiddenPath(t *testing.T) {
	f := newLocalGate(t, "block", "block")

	out := f.run(t, "forbidden/x.txt")
	for _, want := range []string{"OpenBox warning", "no-forbidden", "forbidden/x.txt", "Next:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("warning %q lacks %q", out, want)
		}
	}

	if f.last.Evaluation.Verdict != client.VerdictBlock || f.last.Source != SourceEvaluate || f.last.FailOpen {
		t.Fatalf("decision = %+v", f.last)
	}

	out = f.run(t, "allowed/x.txt")
	if out != "" || f.last.Evaluation.Verdict != client.VerdictAllow || f.last.FailOpen {
		t.Fatalf("allowed edit rendered %q with %+v, want a silent allow", out, f.last)
	}
	f.assertNothingSpooled(t)
}

func TestGateLocalAcknowledgeRuleRoundTrip(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	f := newLocalGate(t, "acknowledge", "acknowledge")

	out := f.run(t, "forbidden/x.txt")
	if !strings.Contains(out, "no-forbidden") || !strings.Contains(out, "Next:") || strings.Contains(out, "ack O-1") {
		t.Fatalf("acknowledge rule rendered %q, want an advisory without a reply request", out)
	}
	if !f.last.Evaluation.SelfApproval() {
		t.Fatalf("decision = %+v, want a self approval", f.last.Evaluation)
	}

	f.seedHistoricalOrgFinding(t)
	var line bytes.Buffer
	if !OrgAck(context.Background(), &line, discard(), reasonContract{}, f.gate.Evaluator, f.gate.Org, "sess-local",
		"ack O-1 exception: the migration needs it") {
		t.Fatal("the acknowledgement was not consumed")
	}
	if !strings.Contains(line.String(), "O-1 exception for this session") {
		t.Fatalf("acknowledgement line = %q", line.String())
	}

	if out := f.run(t, "forbidden/x.txt"); !strings.Contains(out, "Next:") || f.last.Evaluation.Verdict != client.VerdictRequireApproval {
		t.Fatalf("retry after the exception rendered %q (%+v), want unchanged advisory evaluation", out, f.last.Evaluation)
	}
	f.assertNothingSpooled(t)
}

func TestGateLocalApproveRuleIsTheDevelopersOwn(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	f := newLocalGate(t, "approve", "block")
	if out := f.run(t, "forbidden/x.txt"); !strings.Contains(out, "Next:") {
		t.Fatalf("approve rule rendered %q, want an acknowledgement the developer can give", out)
	}
	f.seedHistoricalOrgFinding(t)
	var line bytes.Buffer
	OrgAck(context.Background(), &line, discard(), reasonContract{}, f.gate.Evaluator, f.gate.Org, "sess-local", "ack O-1 exception: mine")
	if !strings.Contains(line.String(), "your acknowledgement is the approval") {
		t.Fatalf("acknowledgement line = %q, want the self-approval note", line.String())
	}
}

func TestGateLocalWithoutOrgGateAllows(t *testing.T) {
	f := newLocalGate(t, "block", "block")
	f.gate.Org = nil
	if out := f.run(t, "forbidden/x.txt"); out != "" || f.last.Evaluation.Verdict != client.VerdictAllow || f.last.FailOpen {
		t.Fatalf("no org gate rendered %q (%+v), want allow", out, f.last)
	}
}

func (f *localGateFixture) repoRuleFile() string {
	return filepath.Join(f.root, ".openbox", "constraints.yaml")
}

func personalRuleFile(t *testing.T) string {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, "rules.yaml")
}

func writeRuleFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

const brokenRuleFileTail = "). The rule file could not be evaluated."

func TestGateLocalBrokenRuleFileWarns(t *testing.T) {
	for name, file := range map[string]func(*testing.T, *localGateFixture) string{
		"repo":     func(_ *testing.T, f *localGateFixture) string { return f.repoRuleFile() },
		"personal": func(t *testing.T, _ *localGateFixture) string { return personalRuleFile(t) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newLocalGate(t, "block", "block")
			path := file(t, f)
			writeRuleFile(t, path, "version: 3\nrules: []\n")

			for _, rel := range []string{"forbidden/x.txt", "allowed/x.txt"} {
				out := strings.TrimSuffix(f.run(t, rel), "\n")
				head := "your rule file " + path + " could not be parsed ("
				if !strings.Contains(out, head) || !strings.Contains(out, brokenRuleFileTail) ||
					!strings.Contains(out, "version must be 1 or 2") {
					t.Fatalf("%s with a broken rule file rendered %q, want a block naming %s and the parse error", rel, out, path)
				}
				if strings.Contains(out, "O-") || strings.Contains(out, "ack ") || strings.Contains(out, "feedback") {
					t.Fatalf("a broken rule file offered a handle or a reply: %q", out)
				}
				if f.last.Evaluation.Verdict != client.VerdictBlock || f.last.FailOpen {
					t.Fatalf("decision = %+v, want a final block", f.last)
				}
			}

			// Fixing the file takes effect on the next call.
			writeRuleFile(t, path, "version: 1\nrules: []\n")
			if out := f.run(t, "allowed/x.txt"); out != "" || f.last.Evaluation.Verdict != client.VerdictAllow {
				t.Fatalf("after the fix rendered %q (%+v), want allow", out, f.last.Evaluation)
			}
			f.assertNothingSpooled(t)
		})
	}
}

func TestOrgContextNamesABrokenRuleFile(t *testing.T) {
	f := newLocalGate(t, "block", "block")
	writeRuleFile(t, f.repoRuleFile(), "version: 3\nrules: []\n")
	got := OrgContext(context.Background(), discard(), f.gate.Evaluator, f.gate.Org, "")
	head := "OpenBox: your rule file " + f.repoRuleFile() + " could not be parsed ("
	if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, brokenRuleFileTail) || !strings.Contains(got, "version must be 1 or 2") {
		t.Fatalf("SessionStart context = %q, want the broken-rule-file notice", got)
	}
}

func TestOrgContextStandaloneSaysYourRules(t *testing.T) {
	f := newLocalGate(t, "block", "block")
	got := OrgContext(context.Background(), discard(), f.gate.Evaluator, f.gate.Org, "")
	if !strings.HasPrefix(got, "Your rules for "+f.gate.Org.repo()+" (checked by OpenBox before each change):\n- [no-forbidden] ") ||
		strings.Contains(got, "rganization") {
		t.Fatalf("standalone SessionStart context = %q", got)
	}
}

func TestOrgContextDefersSavedReminderOnlyWhenTurnTrackingIsOn(t *testing.T) {
	f := newLocalGate(t, "block", "block")
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, localcore.UserRuleFile)
	fixture := reminderFixture{home: home, userFile: file}
	fixture.writeRules(t, file, "version: 2\nrules:\n  - id: plan\n    text: "+planRule+"\n", localcore.UserRuleOptions(home), nil)
	approvalsigtest.Confirmed(t, false)
	if err := rulechoice.Put(t.Context(), home, rulechoice.Choice{Source: file, Rule: "user:plan", TextHash: ruleclass.TextHash(planRule), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		on   bool
	}{{"on", true}, {"off", false}} {
		t.Run(tc.name, func(t *testing.T) {
			devconfigtest.SetLocalConstraints(t, tc.on)
			got := OrgContext(t.Context(), discard(), f.gate.Evaluator, f.gate.Org, "")
			if strings.Contains(got, planRule) == tc.on || !strings.Contains(got, "no-forbidden") {
				t.Errorf("local constraints %s: %q", tc.name, got)
			}
		})
	}
}

func TestGateLocalStandaloneWarningWording(t *testing.T) {
	for _, action := range []string{"acknowledge", "block"} {
		t.Run(action, func(t *testing.T) {
			f := newLocalGate(t, action, action)
			warning := f.run(t, "forbidden/x.txt")
			for _, want := range []string{"OpenBox warning", "no-forbidden", "forbidden/x.txt", "Why:", "Next:"} {
				if !strings.Contains(warning, want) {
					t.Fatalf("warning lacks %q: %q", want, warning)
				}
			}
			if strings.Contains(warning, "reply ack") || strings.Contains(warning, "then retry") {
				t.Fatalf("warning sought a developer acknowledgement: %q", warning)
			}
		})
	}
}

func TestOrgAckStandaloneRefusalWording(t *testing.T) {
	f := newLocalGate(t, "acknowledge", "acknowledge")
	f.run(t, "forbidden/x.txt")
	f.seedHistoricalOrgFinding(t)
	var line bytes.Buffer
	OrgAck(context.Background(), &line, discard(), reasonContract{}, f.gate.Evaluator, f.gate.Org, "another-session",
		"ack O-1 exception: not this session")
	if got := line.String(); !strings.Contains(got, "OpenBox: the acknowledgement was refused (") || strings.Contains(got, "organization") {
		t.Fatalf("standalone refusal line = %q", got)
	}
}

func TestGateLocalWarnsWhenThePackCacheCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a read-only directory is writable by root")
	}
	f := newLocalGate(t, "block", "block")
	dir := filepath.Join(t.TempDir(), "packs")
	if err := os.MkdirAll(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	f.gate.Org.Packs.Dir = dir

	for i := 0; i < 2; i++ { // the second call still finds no cached pack
		out := f.run(t, "forbidden/x.txt")
		if !strings.Contains(out, "no-forbidden") || !strings.Contains(out, "forbidden/x.txt") || !strings.Contains(out, "Next:") {
			t.Fatalf("call %d with a read-only pack cache rendered %q, want the local rule enforced", i+1, out)
		}
		if f.last.Evaluation.Verdict != client.VerdictBlock || f.last.FailOpen {
			t.Fatalf("decision = %+v, want a final block", f.last)
		}
	}
	if out := f.run(t, "allowed/x.txt"); out != "" || f.last.Evaluation.Verdict != client.VerdictAllow {
		t.Fatalf("allowed edit rendered %q (%+v), want allow", out, f.last.Evaluation)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("read-only pack cache gained %d entries", len(entries))
	}
	f.assertNothingSpooled(t)
}

// failingSource is a local pack source whose packaging fails after the
// rule files were read, as a marshal or policy-hash error does.
type failingSource struct{}

func (failingSource) FetchConstraintPack(context.Context, string, string, string) (client.ConstraintPack, error) {
	return client.ConstraintPack{}, errors.New("local constraint pack: marshal: boom")
}

func TestGateLocalPackPackagingErrorWarns(t *testing.T) {
	t.Run("source error", func(t *testing.T) {
		f := newLocalGate(t, "block", "block")
		f.gate.Org.Source = failingSource{}
		out := strings.TrimSuffix(f.run(t, "allowed/x.txt"), "\n")
		want := "your rule files could not be parsed (local constraint pack: marshal: boom" + brokenRuleFileTail
		if !strings.Contains(out, want) || !strings.Contains(out, "Next:") {
			t.Fatalf("packaging error rendered %q, want %q", out, want)
		}
		if f.last.Evaluation.Verdict != client.VerdictBlock || f.last.FailOpen {
			t.Fatalf("decision = %+v, want a final block", f.last)
		}
		got := OrgContext(context.Background(), discard(), f.gate.Evaluator, f.gate.Org, "")
		if got != "OpenBox: your rule files could not be parsed (local constraint pack: marshal: boom"+brokenRuleFileTail {
			t.Fatalf("SessionStart context = %q", got)
		}
	})
	t.Run("policy hash input", func(t *testing.T) {
		f := newLocalGate(t, "block", "block")
		long := "local/me/" + strings.Repeat("a", 260) // canonical shape, too long to package
		f.gate.Org.Remote = func() string { return long }
		out := strings.TrimSuffix(f.run(t, "allowed/x.txt"), "\n")
		if !strings.Contains(out, "your rule files could not be parsed (") ||
			!strings.Contains(out, brokenRuleFileTail) || !strings.Contains(out, "not a canonical host/owner/repo") {
			t.Fatalf("packaging error rendered %q", out)
		}
		if f.last.Evaluation.Verdict != client.VerdictBlock || f.last.FailOpen {
			t.Fatalf("decision = %+v, want a final block", f.last)
		}
	})
}

// A rule block shown in the agent's chat can be answered from the terminal or
// the app instead, under the run the finding was decided for, with the same
// result as the chat reply.
func TestGateLocalAcknowledgeFromTheTerminal(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	f := newLocalGate(t, "acknowledge", "acknowledge")
	if out := f.run(t, "forbidden/x.txt"); !strings.Contains(out, "Next:") {
		t.Fatalf("acknowledge rule rendered %q", out)
	}
	f.seedHistoricalOrgFinding(t)
	scope := f.gate.Org.Scope
	if _, err := AcknowledgeOrg(context.Background(), discard(), scope, "claude-code", []string{"O-7"}, "exception", "x"); err == nil {
		t.Fatal("an unknown handle was accepted")
	}
	line, err := AcknowledgeOrg(context.Background(), discard(), scope, "claude-code", []string{"O-1"}, "exception", "the migration needs it")
	if err != nil || !strings.Contains(line, "O-1 exception for this session") {
		t.Fatalf("AcknowledgeOrg = %q, %v", line, err)
	}
	if out := f.run(t, "forbidden/x.txt"); !strings.Contains(out, "Next:") || f.last.Evaluation.Verdict != client.VerdictRequireApproval {
		t.Fatalf("retry after the exception rendered %q (%+v), want unchanged advisory evaluation", out, f.last.Evaluation)
	}
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	acks := localcore.OpenAckStore(home, devconfig.RetentionWindow()).Acknowledgements()
	if len(acks) != 1 || acks[0].Channel != "cli" || acks[0].Reason != "the migration needs it" {
		t.Fatalf("acknowledgements = %+v", acks)
	}
}

// Outside standalone an organization's rule is answered through its server,
// from the agent's chat; the terminal says so and records nothing.
func TestAcknowledgeOrgNeedsStandalone(t *testing.T) {
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	if _, err := AcknowledgeOrg(context.Background(), discard(), constraints.Scope{SessionID: "s"}, "claude-code", []string{"O-1"}, "exception", "x"); !errors.Is(err, ErrOrgAckNotLocal) {
		t.Fatalf("err = %v, want ErrOrgAckNotLocal", err)
	}
}

// The enforcement sink names the rule, result and file of every finding a
// verdict waited on, so the review surfaces can list rule blocks.
func TestRecordEnforcementNamesTheRuleFindings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enforcements.jsonl")
	t.Setenv(devconfig.EnvEnforcementFile, path)
	dec := EvaluationDecision(client.Evaluation{Verdict: client.VerdictRequireApproval, ConstraintDecision: &client.ConstraintDecision{
		Unresolved: []client.ConstraintFinding{{FindingID: "f-1", Label: "no-backend", Result: "violation", Path: "example-backend/a.ts"}},
		Advisory:   []client.ConstraintFinding{{FindingID: "f-2", Label: "advice", Result: "violation"}},
	}})
	RecordEnforcement(discard(), "s1", "Write", dec, ApplyResult{Decision: "deny", Emitted: true})
	raw, err := ReadSegments(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec EnforcementRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	want := []EnforcementFinding{{FindingID: "f-1", Label: "no-backend", Result: "violation", Path: "example-backend/a.ts"}}
	if !reflect.DeepEqual(rec.Findings, want) {
		t.Fatalf("findings = %+v, want %+v", rec.Findings, want)
	}
}

func TestOrgContextStandaloneRecordsRulesNotCheckedYet(t *testing.T) {
	f := newLocalGate(t, "block", "block")
	writeRuleFile(t, f.repoRuleFile(), "version: 2\nrules: []\n")
	clean := OrgContext(t.Context(), discard(), f.gate.Evaluator, f.gate.Org, "")
	dir := withTraceDir(t)
	a := NewTraceActivity("codex", "SessionStart")
	writeRuleFile(t, f.repoRuleFile(), "version: 2\nrules:\n  - text: Do not change example-backend\n  - text: Keep the API stable\n")
	got := OrgContext(WithTraceActivity(t.Context(), a), discard(), f.gate.Evaluator, f.gate.Org, "")
	if got != clean {
		t.Fatalf("SessionStart context %q, clean %q", got, clean)
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool {
		return r.Stage == trace.StageNoticeGap && r.HookInvocationID == a.InvocationID
	})
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0].Detail, map[string]any{"source": "rule", "ref": "rules-not-checked", "reason_code": "rules_not_checked", "hook": "SessionStart", "tool_kind": "other"}) {
		t.Fatalf("session-start gap %+v, %v", rows, err)
	}
	rules := f.gate.Org.PerCallRules()
	if len(rules) != 2 || string(rules[0].Check) != "null" || string(rules[1].Check) != "null" {
		t.Fatalf("per-call rules = %+v, want the two unchecked rules", rules)
	}
}
