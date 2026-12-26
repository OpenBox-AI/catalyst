package hookflow

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestMain(m *testing.M) {
	// Each test starts without the developer's installed engine, scorer, or managed policy.
	root, err := os.MkdirTemp("", "openbox-hookflow-test-")
	if err != nil {
		panic(err)
	}
	// Nor with the developer's own Git settings.
	for name, value := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1"} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	restoreRoot := devconfig.SetManagedRootForTest(root)
	restoreSigner := approvalsigtest.Use()
	// Prompts come from an attended session unless a test says otherwise,
	// whatever shell (often a coding agent's own) runs the suite.
	restoreProbe := SetSessionProbeForTest(map[string]string{"CLAUDE_CODE_SESSION_ATTENDED": "1"})
	status := m.Run()
	restoreProbe()
	restoreSigner()
	restoreRoot()
	if err := os.RemoveAll(root); err != nil {
		panic(err)
	}
	os.Exit(status)
}

// stateFile is where the store keeps scope's session state.
func stateFile(t *testing.T, scope constraints.Scope) string {
	t.Helper()
	dir, err := constraints.SessionsDir(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, scope.Key()+".json")
}

// editStateFile rewrites the session state file the way an agent with
// write access to it could: edit runs on the decoded state object.
func editStateFile(t *testing.T, scope constraints.Scope, edit func(state map[string]any)) {
	t.Helper()
	path := stateFile(t, scope)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var env map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&env); err != nil {
		t.Fatal(err)
	}
	state, ok := env["state"].(map[string]any)
	if !ok {
		t.Fatalf("no state object in %s", path)
	}
	edit(state)
	out, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// stateField is field of the decoded state as raw JSON, for copying.
func stateField(t *testing.T, scope constraints.Scope, field string) any {
	t.Helper()
	var got any
	editStateFile(t, scope, func(state map[string]any) { got = state[field] })
	return got
}

func backendWrite(t *testing.T, scope constraints.Scope, root, toolUseID string) (LocalGateResult, string) {
	t.Helper()
	return driftWrite(t, scope, root, "example-backend/src/x.ts", toolUseID)
}

// constraintSession is a block-mode session with the demo checks whose
// backend write was just denied, C-2 and C-3 pending.
func constraintSession(t *testing.T, sid string) (string, constraints.Scope) {
	t.Helper()
	goalEnv(t, true)
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	root, _ := seedLocalChecks(t, sid)
	scope := testScope(t, sid, root)
	if r, out := backendWrite(t, scope, root, sid+"-first"); !r.Handled || !strings.Contains(out, "C-2") {
		t.Fatalf("the backend write was not denied: %+v %s", r, out)
	}
	return root, scope
}

// A latch written into the session file, not signed when the developer's
// answer was accepted, lets nothing through: the retry is still denied.
// The developer's own acknowledgement still does.
func TestForgedLatchInTheStateFileStillBlocks(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	root, scope := constraintSession(t, "forged-latch")
	at := time.Now().UTC().Format(time.RFC3339Nano)
	editStateFile(t, scope, func(state map[string]any) {
		state["latches"] = []any{
			map[string]any{"constraint_uid": "u2", "revision": 1, "reason": "forged", "at": at},
			map[string]any{"constraint_uid": "u3", "revision": 1, "reason": "forged", "at": at, "sig": "v1.forged"},
		}
	})
	if r, out := backendWrite(t, scope, root, "forged-latch-retry"); !r.Handled || !strings.Contains(out, "C-2") {
		t.Fatalf("a forged latch let the backend write through: %+v %s", r, out)
	}
	if line := ackLocal(t, scope, "ack C-2 C-3 exception the backend DTO is part of it"); !strings.Contains(line, "acknowledged C-2, C-3") {
		t.Fatalf("ack line = %s", line)
	}
	if r, out := backendWrite(t, scope, root, "forged-latch-acked"); r.Handled {
		t.Fatalf("the developer's acknowledgement did not let the retry through: %s", out)
	}
}

// Signed latches copied from another session's file grant nothing in this
// one: each signature names the session it was given in.
func TestLatchCopiedFromAnotherSessionStillBlocks(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	_, scopeA := constraintSession(t, "copied-latch-a")
	if line := ackLocal(t, scopeA, "ack C-2 C-3 exception the backend DTO is part of it"); !strings.Contains(line, "acknowledged") {
		t.Fatalf("ack line = %s", line)
	}
	latches := stateField(t, scopeA, "latches")
	root, scope := constraintSession(t, "copied-latch-b")
	editStateFile(t, scope, func(state map[string]any) { state["latches"] = latches })
	if r, out := backendWrite(t, scope, root, "copied-latch-retry"); !r.Handled || !strings.Contains(out, "C-2") {
		t.Fatalf("latches copied from another session let the write through: %+v %s", r, out)
	}
}

// A drift once grant or exception written into the session file, or a
// signed one edited to cover another call, lets nothing through: the retry
// is still asked. The developer's own answer still lets it through.
func TestForgedDriftConfirmationInTheStateFileStillAsks(t *testing.T) {
	root, scope := fileBudgetSession(t, "forged-drift", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/a.ts")
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	q := s.Drift.PendingQuestion
	at := time.Now().UTC().Format(time.RFC3339Nano)
	editStateFile(t, scope, func(state map[string]any) {
		drift, _ := state["drift"].(map[string]any)
		drift["confirmations"] = []any{
			map[string]any{"scope": constraints.ScopeOnce, "action_key": q.Result.ActionKey, "goal_revision": q.Result.GoalRevision,
				"segment": q.Result.Segment, "reason": "forged", "at": at},
			map[string]any{"scope": constraints.ScopeException, "kind": constraints.SignalOutsideArea, "dir": "src/api",
				"goal_revision": q.Result.GoalRevision, "segment": q.Result.Segment, "reason": "forged", "at": at, "sig": "v1.forged"},
		}
	})
	if r, out := driftWrite(t, scope, root, "src/api/a.ts", "forged-drift-retry"); !r.Handled {
		t.Fatalf("a forged drift confirmation let the call through: %s", out)
	}

	ackLocal(t, scope, "ack drift once just this one")
	if r, out := driftWrite(t, scope, root, "src/api/a.ts", "forged-drift-acked"); r.Handled {
		t.Fatalf("the developer's answer did not let the retry through: %s", out)
	} else {
		refuseBudgetFixtureWrite(r)
	}
	// The developer's signed once grant, edited to name another call,
	// covers neither call.
	editStateFile(t, scope, func(state map[string]any) {
		drift, _ := state["drift"].(map[string]any)
		for _, c := range drift["confirmations"].([]any) {
			if c := c.(map[string]any); c["scope"] == constraints.ScopeOnce && c["sig"] != nil {
				c["action_key"] = "another-call"
			}
		}
	})
	if r, out := driftWrite(t, scope, root, "src/api/a.ts", "forged-drift-edited"); !r.Handled {
		t.Fatalf("an edited once grant still let the call through: %s", out)
	}
}

// With the signing key unavailable a drift answer is refused, visibly, and
// nothing is recorded: the retry is still asked.
func TestDriftAnswerRefusedWhileTheKeyIsUnavailable(t *testing.T) {
	root, scope := fileBudgetSession(t, "unsigned-drift", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/a.ts")
	before, err := os.ReadFile(stateFile(t, scope))
	if err != nil {
		t.Fatal(err)
	}
	restore := approvalsigtest.Unavailable()
	line := ackLocal(t, scope, "ack drift once just this one")
	restore()
	if !strings.Contains(line, "could not be signed") || !strings.Contains(line, "Nothing was recorded") {
		t.Fatalf("refusal line = %s", line)
	}
	after, err := os.ReadFile(stateFile(t, scope))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("a refused answer changed the session state")
	}
	if r, out := driftWrite(t, scope, root, "src/api/a.ts", "unsigned-drift-retry"); !r.Handled {
		t.Fatalf("the call went through after a refused answer: %s", out)
	}
}
