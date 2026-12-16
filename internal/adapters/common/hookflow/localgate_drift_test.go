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
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// The local gate's drift asks, as the developer meets them: what each mode
// asks, and what the scoped answers let through afterwards.

// driftSession is a session in action mode with the goal "update the login
// page" over src/login/**.
func driftSession(t *testing.T, sid, action string) (root string, scope constraints.Scope) {
	t.Helper()
	goalEnv(t, true)
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: action}}); err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	scope = testScope(t, sid, root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Extracted.Goal = constraints.Goal{Text: "update the login page", Source: constraints.SourceExtracted, Status: constraints.GoalActive,
			Revision: 1, AreaPaths: []string{"src/login/**"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return root, scope
}

// fileBudgetSession creates a real pending-approval trigger without a fake
// model verdict. Its one-file budget has already been used by earlier work.
func fileBudgetSession(t *testing.T, sid, action string) (root string, scope constraints.Scope) {
	t.Helper()
	root, scope = driftSession(t, sid, action)
	seedUsedFileBudget(t, scope, root)
	return root, scope
}

func seedUsedFileBudget(t *testing.T, scope constraints.Scope, root string) {
	t.Helper()
	dir, err := devconfig.IdentityDirFor(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, constraints.DriftConfigName), []byte(`{"max_files":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = constraints.Update(scope, func(s *constraints.State) error {
		s.Drift.FilesInSegment = []string{constraints.Canonical(filepath.Join(root, "src", "login", "previous.ts"))}
		s.Drift.CoverageExact = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func refuseBudgetFixtureWrite(r LocalGateResult) {
	r.SettleResponse(log.New(io.Discard, "", 0), ApplyResult{
		Refused: true, Decision: DecisionDeny, WriteState: "complete",
	}, "")
}

// driftWrite runs one Write of root/rel through the local gate.
func driftWrite(t *testing.T, scope constraints.Scope, root, rel, toolUseID string) (LocalGateResult, string) {
	t.Helper()
	return driftWriteContent(t, scope, root, rel, "x", toolUseID)
}

// driftWriteContent runs one Write of content to root/rel through the local
// gate; a different content is a different call.
func driftWriteContent(t *testing.T, scope constraints.Scope, root, rel, content, toolUseID string) (LocalGateResult, string) {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, filepath.FromSlash(rel)), "content": content})
	var out bytes.Buffer
	r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, scope, root, "Write", in, toolUseID)
	return r, out.String()
}

// untilAsked repeats a drifting Write until the gate asks; it must ask by
// the second attempt.
func untilAsked(t *testing.T, scope constraints.Scope, root, rel string) {
	t.Helper()
	for i := range 2 {
		if r, _ := driftWrite(t, scope, root, rel, "until-asked-"+rel+"-"+string(rune('a'+i))); r.Handled {
			s, _ := constraints.Load(scope)
			if s.Drift.PendingQuestion == nil {
				t.Fatalf("%s was denied without a drift question", rel)
			}
			return
		}
	}
	t.Fatalf("%s was never asked", rel)
}

func ackLocal(t *testing.T, scope constraints.Scope, prompt string) string {
	t.Helper()
	var out bytes.Buffer
	if !LocalAck(&out, log.New(io.Discard, "", 0), denyContract{}, scope, prompt) {
		t.Fatalf("%q was not consumed", prompt)
	}
	return out.String()
}

func TestBlockModeConstraintBreakStillDenies(t *testing.T) {
	goalEnv(t, true)
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	root, _ := seedLocalChecks(t, "block-constraint")
	scope := testScope(t, "block-constraint", root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Extracted.Goal = constraints.Goal{Text: "rework the login page", Source: constraints.SourceExtracted, Status: constraints.GoalActive,
			Revision: 1, AreaPaths: []string{"example-fe/**"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		r, out := driftWrite(t, scope, root, "example-backend/src/x.ts", "block-constraint-"+string(rune('a'+i)))
		if !r.Handled || !strings.Contains(out, "C-2") {
			t.Fatalf("attempt %d: a constraint break was let through: %+v %s", i, r, out)
		}
	}
	if s, _ := constraints.Load(scope); s.Pending["C-2"].ID == "" {
		t.Fatalf("pending = %+v", s.Pending)
	}
}

func TestNotifyModeNeverAsksAboutDrift(t *testing.T) {
	root, scope := driftSession(t, "notify-never", devconfig.LocalActionNotify)
	for i := range 3 {
		r, out := driftWrite(t, scope, root, "package.json", "notify-never-"+string(rune('a'+i)))
		if r.Handled || out != "" || r.Notification != "" {
			t.Fatalf("attempt %d in notify mode: %+v %s", i, r, out)
		}
	}
	s, _ := constraints.Load(scope)
	if s.Drift.PendingQuestion != nil || s.Interruptions.Total != 0 {
		t.Fatalf("notify mode asked: %+v", s.Drift)
	}
}

func TestScopedDriftAnswersStillLetTheRetryThrough(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	t.Run("once", func(t *testing.T) {
		root, scope := fileBudgetSession(t, "answer-once", devconfig.LocalActionBlock)
		untilAsked(t, scope, root, "src/api/a.ts")
		ackLocal(t, scope, "ack drift once just this one")
		if r, out := driftWrite(t, scope, root, "src/api/a.ts", "answer-once-retry"); r.Handled {
			t.Fatalf("the answered retry was denied: %s", out)
		} else {
			refuseBudgetFixtureWrite(r)
		}
		// The answer holds for this exact call for the rest of the session.
		if r, out := driftWrite(t, scope, root, "src/api/a.ts", "answer-once-fresh"); r.Handled {
			t.Fatalf("a fresh identical call was asked again: %s", out)
		} else {
			refuseBudgetFixtureWrite(r)
		}
		// One changed argument is a different call, and is not covered.
		if r, out := driftWriteContent(t, scope, root, "src/api/a.ts", "y", "answer-once-changed"); !r.Handled {
			t.Fatalf("a changed call reused the answer: %+v %s", r, out)
		}
	})
	t.Run("exception", func(t *testing.T) {
		root, scope := fileBudgetSession(t, "answer-exception", devconfig.LocalActionBlock)
		untilAsked(t, scope, root, "src/lib/a.ts")
		ackLocal(t, scope, "ack drift exception the task needs more files")
		for _, rel := range []string{"src/lib/a.ts", "src/lib/b.ts"} {
			if r, out := driftWrite(t, scope, root, rel, "answer-exception-"+rel); r.Handled {
				t.Fatalf("%s under the confirmed directory was denied: %s", rel, out)
			}
		}
	})
	t.Run("task", func(t *testing.T) {
		root, scope := fileBudgetSession(t, "answer-task", devconfig.LocalActionBlock)
		untilAsked(t, scope, root, "docs/login.md")
		ackLocal(t, scope, "ack drift task also document the login page")
		if r, out := driftWrite(t, scope, root, "docs/login.md", "answer-task-retry"); r.Handled {
			t.Fatalf("the new task's own change was denied: %s", out)
		}
	})
}
