package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// deniedDemoSession seeds the demo session with C-2 checked as a deny on
// example-backend and one denied backend edit pending.
func deniedDemoSession(t *testing.T, sid string) {
	t.Helper()
	root := seedDemoSession(t, sid)
	if err := os.MkdirAll(filepath.Join(root, "example-backend", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "example-backend", "src", "dto.ts")
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error {
		if _, err := constraints.EditCheck(s, "C-2", constraints.CheckEdit{Kind: constraints.KindPathScope, Deny: []string{"example-backend"}, SetDeny: true}); err != nil {
			return err
		}
		in, _ := json.Marshal(map[string]string{"file_path": file, "content": "x"})
		d := constraints.Decide(*s, constraints.Normalise("Write", in, root, nil), constraints.NewAttempt("Write", in, "", ""))
		if !d.Deny {
			t.Fatalf("seed edit not denied: %+v", d)
		}
		d.Record(s, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The CLI and the prompt take the same path to the same result.
func TestSessionCLI_AckMatchesPrompt(t *testing.T) {
	isolateHome(t)
	const prompt = `ack C-2 exception "backend DTO rename is required"`

	deniedDemoSession(t, "sess-ack-prompt")
	// The prompt's acknowledgement is lasting: it is sealed once the
	// developer confirmed it out of band.
	approvalsigtest.Confirmed(t, false)
	ids, kind, reason, ok := constraints.ParseAck(prompt)
	if !ok {
		t.Fatal("prompt did not parse")
	}
	viaPrompt, err := hookflow.Acknowledge(goalScopeOf(t, "sess-ack-prompt"), ids, kind, reason)
	if err != nil {
		t.Fatal(err)
	}

	deniedDemoSession(t, "sess-ack-cli")
	a, out, errb := testApp(nil)
	code := a.run([]string{"session", "ack", "C-2", "exception", "backend DTO rename is required", "--session", "sess-ack-cli"})
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if got := strings.TrimSuffix(out.String(), "\n"); got != viaPrompt.Line ||
		got != "OpenBox: acknowledged C-2 (exception for this session); ask the agent to retry" {
		t.Fatalf("cli line %q, prompt line %q", got, viaPrompt.Line)
	}
	p, _ := constraints.Load(goalScopeOf(t, "sess-ack-prompt"))
	c, _ := constraints.Load(goalScopeOf(t, "sess-ack-cli"))
	if len(p.Latches) != 1 || len(c.Latches) != 1 || p.Latches[0].Reason != c.Latches[0].Reason ||
		p.Latches[0].ConstraintUID != p.Extracted.Constraints[1].UID || c.Latches[0].ConstraintUID != c.Extracted.Constraints[1].UID {
		t.Fatalf("latches differ: prompt %+v cli %+v", p.Latches, c.Latches)
	}

	// Refusals write nothing: a missing reason, an unknown id, no kind.
	for _, bad := range [][]string{
		{"session", "ack", "C-2", "exception", "--session", "sess-ack-cli"},
		{"session", "ack", "C-9", "exception", "why", "--session", "sess-ack-cli"},
		{"session", "ack", "C-2", "because", "--session", "sess-ack-cli"},
		{"session", "ack", "exception", "why", "--session", "sess-ack-cli"},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(bad); code != exitError || errb.Len() == 0 {
			t.Errorf("%q: exit %d stderr %q", bad, code, errb.String())
		}
	}
}

// A rule added directly gets a quick foreground attempt, then a detached
// worker if classification was temporarily interrupted.
func TestSessionConstraintAddCompilesAtOnce(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "sess-add-compile")
	if err := os.MkdirAll(filepath.Join(root, "example-backend"), 0o755); err != nil {
		t.Fatal(err)
	}
	client := fakeCheckHelper(t, lms.RuleCompileResult{Nodes: []lms.ConditionNode{{Op: "call", Call: "changed", Args: []string{"example-backend/**"}}}})
	prev := lmsCompiler
	t.Cleanup(func() { lmsCompiler = prev })
	lmsCompiler = func(*log.Logger) *lms.Client { return client }

	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "constraint", "add", "never touch example-backend"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if want := "C-4 \"never touch example-backend\" (added)\nC-4 cel (proposed)\n"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}

	state, err := constraints.Load(goalScopeOf(t, "sess-add-compile"))
	if err != nil {
		t.Fatal(err)
	}
	check := state.Accepted.Constraints[len(state.Accepted.Constraints)-1].Check
	if check == nil || check.Expr != `changed("example-backend/**")` || len(check.AppliesTo.Kinds) == 0 {
		t.Fatalf("compiled CEL check = %+v", check)
	}

	previousStart := startRuleCompilation
	t.Cleanup(func() { startRuleCompilation = previousStart })
	started := false
	startRuleCompilation = func(_ *log.Logger, scope constraints.Scope, revision int) {
		started = true
		if want := goalScopeOf(t, "sess-add-compile"); scope != want || revision != 1 {
			t.Errorf("worker got %+v revision %d, want %+v revision 1", scope, revision, want)
		}
	}
	lmsCompiler = func(*log.Logger) *lms.Client {
		return &lms.Client{Selection: lms.Selection{Reason: "test provider unavailable"}}
	}
	a, out, errb = testApp(nil)
	if code := a.run([]string{"session", "constraint", "add", "keep it accessible"}); code != exitOK {
		t.Fatalf("helper down: exit %d: %s", code, errb.String())
	}
	if out.String() != "C-5 \"keep it accessible\" (added)\n" || !strings.Contains(errb.String(), "C-5 check: pending") {
		t.Fatalf("helper down: out %q err %q", out.String(), errb.String())
	}
	if !started {
		t.Fatal("interrupted classification did not start the detached worker")
	}
}

func fakeCheckHelper(t *testing.T, res lms.RuleCompileResult) *lms.Client {
	t.Helper()
	return &lms.Client{Respond: func(context.Context, lms.Request) (lms.Result, error) { return json.Marshal(res) }}
}

// A rule block (O-n) the session showed is on its page with what it found
// and where, and the terminal routes an O-n answer to the rule store: here
// the finding has aged out of it, so the answer is refused and named.
func TestSessionShowListsRuleBlocksAndRoutesTheirAnswer(t *testing.T) {
	isolateHome(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	seedDemoSession(t, "sess-org")
	store, err := orgconstraints.StoreFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	cd := &client.ConstraintDecision{DecisionID: "d-1", Unresolved: []client.ConstraintFinding{{FindingID: "4b0d3d5e-1111-4222-8333-944445555666",
		Label: "no-backend", Result: "violation", Path: "example-backend/src/auth.ts", Replies: []string{"exception", "wrong"}}}}
	if _, _, err := store.RecordFindings(context.Background(), goalScopeOf(t, "sess-org"), cd, "k", time.Now()); err != nil {
		t.Fatal(err)
	}

	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "show", "--json", "--session", "sess-org"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb)
	}
	var v sessionView
	if err := json.Unmarshal([]byte(out.String()), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.OrgBlocks) != 1 || v.OrgBlocks[0].ID != "O-1" || v.OrgBlocks[0].Label != "no-backend" ||
		v.OrgBlocks[0].Path != "example-backend/src/auth.ts" || strings.Join(v.OrgBlocks[0].Replies, ",") != "exception,wrong" {
		t.Fatalf("org_blocks = %+v", v.OrgBlocks)
	}

	a, out, _ = testApp(nil)
	if code := a.run([]string{"session", "show", "--session", "sess-org"}); code != exitOK ||
		!strings.Contains(out.String(), "O-1 no-backend violation at example-backend/src/auth.ts    answer with `openbox session ack O-1 exception|wrong <reason>`") {
		t.Fatalf("session show:\n%s", out)
	}

	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	a, out, errb = testApp(nil)
	if code := a.run([]string{"session", "show", "--json", "--session", "sess-org"}); code != exitOK {
		t.Fatalf("Personal session show: exit %d: %s", code, errb)
	}
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !v.AdvisoryOnly || len(v.OrgBlocks) != 1 || len(v.OrgBlocks[0].Replies) != 0 {
		t.Fatalf("Personal history = %+v", v.OrgBlocks)
	}

	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "ack", "O-1", "exception", "the migration needs it", "--session", "sess-org"}); code == exitOK ||
		!strings.Contains(errb.String(), "O-1 is no longer on this machine") {
		t.Fatalf("ack of an aged-out finding: exit %d, stderr %s", code, errb)
	}
}
