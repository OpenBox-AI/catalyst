package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

const orgTestRepo = "github.com/example-co/example-fe"

// orgGovernor serves a pack and answers each escalation from a script,
// recording every event it was sent and every approval poll.
type orgGovernor struct {
	mu                 sync.Mutex
	now                time.Time
	packs              int
	events             []client.DevEvent
	answers            []client.Evaluation
	polls              int
	emptyPackReadiness string
	// rules replaces the pack's one organization rule when set.
	rules []orgconstraints.Rule
}

func (g *orgGovernor) Emit(_ context.Context, ev client.DevEvent) (client.Evaluation, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.events = append(g.events, ev)
	i := len(g.events) - 1
	if i >= len(g.answers) {
		i = len(g.answers) - 1
	}
	return g.answers[i], nil
}

func (g *orgGovernor) PollApproval(context.Context, client.ApprovalKey) (client.ApprovalStatus, error) {
	g.mu.Lock()
	g.polls++
	g.mu.Unlock()
	return client.ApprovalStatus{}, nil
}

func (g *orgGovernor) FetchConstraintPack(_ context.Context, repo, _, _ string) (client.ConstraintPack, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.packs++
	p := orgconstraints.Pack{PackVersion: 1, AgentID: "agent-1", Repo: repo, Readiness: "ready", Generation: int64(g.packs),
		PolicyHash: strings.Repeat("a", 64), ValidUntil: g.now.Add(time.Minute),
		Rules: []orgconstraints.Rule{{RuleUID: "11111111-1111-4111-8111-111111111111", RuleRevisionUID: "22222222-2222-4222-8222-222222222222",
			ScopeType: "org", Label: "no-backend", Status: "active", Instruction: "Do not edit the backend",
			Trigger: json.RawMessage(`{"paths":["**"]}`), Check: json.RawMessage(`{"kind":"path_scope","deny":["example-backend/**"],"allow":[]}`),
			OnViolation: "acknowledge", OnTimeout: "acknowledge"}}}
	if g.rules != nil {
		p.Rules = g.rules
	}
	if g.emptyPackReadiness != "" {
		p.Readiness = g.emptyPackReadiness
		p.Rules = []orgconstraints.Rule{}
	}
	b, _ := json.Marshal(p)
	return client.ConstraintPack{Body: b, ETag: `"` + strings.Repeat("e", 64) + `"`}, nil
}

type editTarget struct{ root string }

func (editTarget) SessionID() string { return "sess-1" }
func (editTarget) ToolName() string  { return "Edit" }
func (t editTarget) ToolInput() json.RawMessage {
	b, _ := json.Marshal(map[string]any{"file_path": filepath.Join(t.root, "example-backend", "a.ts"), "old_string": "a", "new_string": "b"})
	return b
}
func (editTarget) HighRisk() bool { return false }
func (editTarget) DecisionRequest(bool) decision.DecisionRequest {
	return decision.DecisionRequest{SessionID: "sess-1", Tool: client.Tool{Name: "Edit", Kind: client.ToolFile}}
}
func (editTarget) DevEvent(*client.Content) (client.DevEvent, bool) {
	return client.DevEvent{SchemaVersion: client.SchemaVersion, EventID: "evt-1", EventType: client.EventToolCall,
		SessionID: "sess-1", DeveloperDID: "did:aip:dev", Timestamp: "2026-11-05T01:00:00Z",
		Tool: client.Tool{Name: "Edit", Kind: client.ToolFile}}, true
}

func selfFinding() *client.ConstraintDecision {
	return &client.ConstraintDecision{DecisionID: "dec-1", Readiness: "ready", Unresolved: []client.ConstraintFinding{{
		FindingID: "f-1", RuleUID: "11111111-1111-4111-8111-111111111111", Label: "no-backend", Result: "violation",
		Path: "example-backend/a.ts", Approver: "self", Replies: []string{"exception", "wrong"}}}}
}

func runOrgGate(t *testing.T, gov *orgGovernor) (string, decision.Decision, *OrgGate) {
	t.Helper()
	return runOrgGateIn(t, context.Background(), gov)
}

// runOrgGateIn runs one org-mode governed Edit under ctx, which may carry
// the hook's trace activity.
func runOrgGateIn(t *testing.T, ctx context.Context, gov *orgGovernor) (string, decision.Decision, *OrgGate) {
	t.Helper()
	isolateConfig(t)
	t.Setenv(devconfig.EnvTier2, "1")
	t.Setenv(devconfig.EnvApprovalHold, "2000")
	t.Setenv(devconfig.EnvEnforcementFile, t.TempDir()+"/enforcements.jsonl")
	isolateMarkers(t)
	defer devconfig.Pin()()
	root := t.TempDir()
	if canon, err := filepath.EvalSymlinks(root); err == nil {
		root = canon
	}
	gov.now = time.Now()
	org := &OrgGate{
		Scope:  constraints.Scope{Provider: "claude-code", AgentID: "agent-1", Checkout: root, SessionID: "sess-1"},
		Cwd:    root,
		Packs:  orgconstraints.Cache{Dir: t.TempDir(), Provider: "claude-code", AgentID: "agent-1"},
		Store:  orgconstraints.NewStore(t.TempDir()),
		Remote: func() string { return "github.com/example-co/example-fe" },
		Branch: func() string { return "feat/DEMO-1073-x" },
	}
	var recorded decision.Decision
	var out bytes.Buffer
	gate := EnforceGate{
		Contract: testContract{approval: "ask"},
		Evaluator: Evaluator{
			Ceiling:    provider.HookCeiling{Gating: 30 * time.Second},
			MaxTimeout: 4 * time.Second,
			NewClient:  func(*log.Logger) (Governor, error) { return gov, nil },
		},
		Record: func(dec decision.Decision, _ ApplyResult) { recorded = dec },
		Org:    org,
	}
	gate.Run(ctx, discard(), &out, editTarget{root: root})
	return out.String(), recorded, org
}

func TestOrgGate_SendsFactsAndRendersASelfApprovalWithoutPolling(t *testing.T) {
	gov := &orgGovernor{answers: []client.Evaluation{{
		Verdict: client.VerdictRequireApproval, Reason: "authored constraint needs your acknowledgement",
		ConstraintDecision: selfFinding(), Approval: &client.ApprovalRoute{Approver: "self", FindingID: "f-1"},
	}}}
	out, dec, org := runOrgGate(t, gov)

	if len(gov.events) != 1 {
		t.Fatalf("escalations = %d", len(gov.events))
	}
	ev := gov.events[0]
	if ev.SchemaVersion != client.SchemaVersionConstraintFacts {
		t.Fatalf("schema = %s, want 1.13", ev.SchemaVersion)
	}
	raw, ok := ev.Metadata[orgconstraints.FactsKey].(json.RawMessage)
	if !ok {
		t.Fatalf("metadata = %v", ev.Metadata)
	}
	var f orgconstraints.Facts
	if err := json.Unmarshal(raw, &f); err != nil || f.Repo != orgTestRepo || len(f.Results) != 1 ||
		f.Results[0].Result != "violation" || f.Session == nil || f.Session.TicketKey != "DEMO-1073" {
		t.Fatalf("facts = %s (%v)", raw, err)
	}
	if gov.polls != 0 {
		t.Fatalf("a self approval polled the admin approval %d times", gov.polls)
	}
	if !strings.Contains(out, "deny") {
		t.Fatalf("a self approval renders a deny, never the approval prompt: %s", out)
	}
	if d, reason := MapVerdict(dec.Evaluation, testContract{approval: "ask"}); d != DecisionDeny || !strings.Contains(reason, "ack O-1 exception") {
		t.Fatalf("mapped = %s %q", d, reason)
	}
	if dec.Evaluation.PolicyID != "" || !strings.Contains(dec.Evaluation.Reason, "O-1") {
		t.Fatalf("decision = %+v", dec.Evaluation)
	}
	if h := org.Store.Load(org.Scope).Handles["O-1"]; h.FindingID != "f-1" {
		t.Fatalf("handle = %+v", h)
	}
}

func TestOrgGate_RefreshesOnceOnARetryableDenyAsANewDelivery(t *testing.T) {
	gov := &orgGovernor{answers: []client.Evaluation{
		{Verdict: client.VerdictBlock, Reason: "authored constraints not current",
			ConstraintDecision: &client.ConstraintDecision{Readiness: "ready", Retryable: true, Reason: "constraint_policy_changed"}},
		{Verdict: client.VerdictAllow, ConstraintDecision: &client.ConstraintDecision{DecisionID: "dec-2", Readiness: "ready"}},
	}}
	out, dec, _ := runOrgGate(t, gov)
	if len(gov.events) != 2 || gov.packs != 2 {
		t.Fatalf("escalations = %d packs = %d", len(gov.events), gov.packs)
	}
	first, second := gov.events[0], gov.events[1]
	if first.EventID == second.EventID || !strings.HasSuffix(second.EventID, "-refresh") {
		t.Fatalf("the refreshed attempt needs its own delivery key: %q %q", first.EventID, second.EventID)
	}
	var f1, f2 orgconstraints.Facts
	_ = json.Unmarshal(first.Metadata[orgconstraints.FactsKey].(json.RawMessage), &f1)
	_ = json.Unmarshal(second.Metadata[orgconstraints.FactsKey].(json.RawMessage), &f2)
	if f1.AttemptID == f2.AttemptID || f2.Pack.Generation != 2 {
		t.Fatalf("attempts %s/%s generation %d", f1.AttemptID, f2.AttemptID, f2.Pack.Generation)
	}
	if dec.Evaluation.Verdict != client.VerdictAllow || strings.Contains(out, "deny") {
		t.Fatalf("verdict %s output %s", dec.Evaluation.Verdict, out)
	}
}

func TestOrgGate_EmptyRulePack(t *testing.T) {
	for _, readiness := range []string{"ready", "ready-empty"} {
		t.Run(readiness, func(t *testing.T) {
			gov := &orgGovernor{emptyPackReadiness: readiness, answers: []client.Evaluation{{Verdict: client.VerdictAllow}}}
			runOrgGate(t, gov)
			if len(gov.events) != 1 {
				t.Fatalf("got %d events, want one tool call", len(gov.events))
			}
			ev := gov.events[0]
			if readiness == "ready-empty" {
				if _, ok := ev.Metadata[orgconstraints.FactsKey]; ok {
					t.Fatal("unexpected constraint facts for a globally empty snapshot")
				}
				return
			}

			raw, ok := ev.Metadata[orgconstraints.FactsKey].(json.RawMessage)
			if !ok || ev.SchemaVersion != client.SchemaVersionConstraintFacts {
				t.Fatalf("missing constraint facts for the repository: schema=%s metadata=%v", ev.SchemaVersion, ev.Metadata)
			}
			var facts orgconstraints.Facts
			if err := json.Unmarshal(raw, &facts); err != nil {
				t.Fatal(err)
			}
			if facts.Repo != orgTestRepo || facts.Pack.Generation != 1 ||
				facts.Pack.PolicyHash != strings.Repeat("a", 64) || facts.Pack.ETag != `"`+strings.Repeat("e", 64)+`"` {
				t.Fatalf("unexpected repository or pack identity: %s", raw)
			}
			if facts.Results == nil || len(facts.Results) != 0 || facts.Coverage != "complete" {
				t.Fatalf("want complete coverage with an empty results array, got %s", raw)
			}
		})
	}
}

func TestOrgGate_DefaultOnAndExplicitChoices(t *testing.T) {
	for _, tc := range []struct {
		name, config, env, managed string
		want                       bool
	}{
		{name: "existing config without setting", config: `{}`, want: true},
		// An opt-out counts only sealed by `openbox config set` after the
		// developer's confirmation; written by hand it is ignored.
		{name: "hand-written config opt out is ignored", config: `{"org_constraints":false}`, want: true},
		// The environment can only turn org checks on.
		{name: "environment cannot opt out", config: `{"org_constraints":true}`, env: "0", want: true},
		{name: "environment opt in", config: `{"org_constraints":false}`, env: "1", want: true},
		{name: "managed default opt out", config: `{}`, managed: `{"org_constraints":false}`, want: false},
		{name: "managed mandate wins", config: `{"org_constraints":false}`, env: "0", managed: `{"org_constraints":true,"locked":["org_constraints"]}`, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv(devconfig.EnvHome, t.TempDir())
			t.Setenv(devconfig.EnvAgentID, "agent-1")
			t.Setenv(devconfig.EnvOrgConstraints, tc.env)
			if tc.env == "" {
				os.Unsetenv(devconfig.EnvOrgConstraints)
			}
			if err := os.WriteFile(os.Getenv(devconfig.EnvConfigPath), []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			managedPath := filepath.Join(t.TempDir(), "managed.json")
			t.Setenv(devconfig.EnvManagedConfig, managedPath)
			if tc.managed != "" {
				if err := os.WriteFile(managedPath, []byte(tc.managed), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			defer devconfig.Pin()()
			root := t.TempDir()
			g := NewOrgGate("claude-code", "sess-1", root, root, nil,
				func(string) string { return orgTestRepo }, func(string) string { return "main" })
			if (g != nil) != tc.want {
				t.Fatalf("org gate enabled = %t, want %t", g != nil, tc.want)
			}
			if g == nil {
				return
			}
			gov := &orgGovernor{now: time.Now()}
			input, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "example-backend", "a.ts"), "content": "safe fixture"})
			attempt := g.prepare(context.Background(), log.New(&bytes.Buffer{}, "", 0), gov, "Write", input, false)
			if attempt == nil || len(attempt.facts.Results) != 1 || attempt.facts.Results[0].Result != orgconstraints.ResultViolation {
				t.Fatalf("enabled org gate did not check the authored rule: %+v", attempt)
			}
		})
	}
}

// A session started outside every repository (a folder holding several
// checkouts) has no pack of its own. Its calls must neither bypass the rules
// of a repository whose files they change nor all fall to the rules'
// unavailable policy when they touch no repository at all.
func TestOrgGate_SessionOutsideEveryRepository(t *testing.T) {
	isolateConfig(t)
	parent := t.TempDir()
	if canon, err := filepath.EvalSymlinks(parent); err == nil {
		parent = canon
	}
	repoDir := filepath.Join(parent, "example-fe")
	other := filepath.Join(parent, "other")
	for _, d := range []string{filepath.Join(repoDir, ".git"), filepath.Join(other, ".git")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gov := &orgGovernor{now: time.Now()}
	org := &OrgGate{
		Scope:  constraints.Scope{Provider: "claude-code", AgentID: "agent-1", Checkout: parent, SessionID: "sess-1"},
		Cwd:    parent,
		Packs:  orgconstraints.Cache{Dir: t.TempDir(), Provider: "claude-code", AgentID: "agent-1"},
		Store:  orgconstraints.NewStore(t.TempDir()),
		Remote: func() string { return "" },
		Branch: func() string { return "" },
		RemoteAt: func(dir string) string {
			if dir == repoDir {
				return "github.com/example-co/example-fe"
			}
			return ""
		},
		BranchAt: func(string) string { return "main" },
	}
	schema := orgFactsSchema(t)
	prepare := func(tool string, in map[string]any) *orgAttempt {
		b, _ := json.Marshal(in)
		return org.prepare(context.Background(), log.New(io.Discard, "", 0), gov, tool, b, false)
	}
	valid := func(a *orgAttempt) {
		t.Helper()
		var v any
		if err := json.Unmarshal(a.facts.Marshal(), &v); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(v); err != nil {
			t.Fatalf("facts %s do not satisfy constraintFacts: %v", a.facts.Marshal(), err)
		}
	}

	// Editing a file of a repository is checked against that repository.
	a := prepare("Write", map[string]any{"file_path": filepath.Join(repoDir, "example-backend", "a.ts"), "content": "x"})
	if a == nil || a.facts.Repo != orgTestRepo || a.facts.Scope != "" || len(a.facts.Results) != 1 ||
		a.facts.Results[0].Result != orgconstraints.ResultViolation {
		t.Fatalf("edit in a repository = %+v", a)
	}
	valid(a)

	// A call that changes no repository file says so explicitly.
	for name, call := range map[string]struct {
		tool string
		in   map[string]any
	}{
		"shell read":          {"Bash", map[string]any{"command": "date"}},
		"file outside a repo": {"Write", map[string]any{"file_path": filepath.Join(parent, "notes.txt"), "content": "x"}},
	} {
		a := prepare(call.tool, call.in)
		if a == nil || a.facts.Scope != orgconstraints.ScopeOutsideRepository || a.facts.Repo != "" ||
			a.facts.Pack != nil || len(a.facts.Results) != 0 {
			t.Fatalf("%s = %+v", name, a)
		}
		valid(a)
	}

	// An unknown path cannot be placed: no facts, Core's unavailable policy.
	if a := prepare("Write", map[string]any{"file_path": "", "content": "x"}); a != nil {
		t.Fatalf("unknown path sent facts %s", a.facts.Marshal())
	}

	// Two repositories in one call cannot be checked against one pack.
	two := []constraints.FileChange{
		{Path: filepath.Join(repoDir, "a.ts"), CanonicalPath: filepath.Join(repoDir, "a.ts")},
		{Path: filepath.Join(other, "b.ts"), CanonicalPath: filepath.Join(other, "b.ts")},
	}
	if root, placed := changedCheckout(two); placed {
		t.Fatalf("two repositories placed in %q", root)
	}
}

func orgFactsSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "api", "dev-event.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	const url = "https://openbox.ai/schemas/dev-event.json"
	if err := c.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(url + "#/$defs/constraintFacts")
	if err != nil {
		t.Fatal(err)
	}
	return s
}
