package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestSessionProtectionIndependentOfAlignment(t *testing.T) {
	goalEnv(t, false)
	root := constraints.Canonical(t.TempDir())
	scope := testScope(t, "protection-off", root)
	if _, err := constraints.SetProtection(context.Background(), scope, 0, []string{".github/workflows/**"}, constraints.ProtectionUntilSessionEnd); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	for _, input := range []string{`{"file_path":"` + filepath.Join(root, ".github/workflows/a.yml") + `","content":"changed"}`, `{"content":"missing path"}`} {
		var out bytes.Buffer
		if !LocalGate(context.Background(), &out, logger, denyContract{}, scope, root, "Write", json.RawMessage(input), "write-1").Handled {
			t.Fatalf("preset bypassed: %s", out.String())
		}
	}
	var read bytes.Buffer
	if LocalGate(context.Background(), &read, logger, denyContract{}, scope, root, "Read", json.RawMessage(`{}`), "read-1").Handled {
		t.Fatal("read denied")
	}
	LifecycleGoalHooks(logger, "SessionEnd", GoalEvent{Scope: scope, Reason: "clear"}, time.Now(), io.Discard)
	s, err := constraints.Load(scope)
	if err != nil || constraints.ActiveProtectionCount(s) != 0 {
		t.Fatalf("end did not expire: %+v %v", s.Protection, err)
	}
}

func TestSessionProtectionClearAndResumeWithoutEnd(t *testing.T) {
	goalEnv(t, false)
	root := constraints.Canonical(t.TempDir())
	scope := testScope(t, "protection-reconnect", root)
	if _, err := constraints.SetProtection(context.Background(), scope, 0, []string{"src/**"}, constraints.ProtectionUntilSessionEnd); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: scope, Source: "resume"}, time.Now(), io.Discard)
	s, _ := constraints.Load(scope)
	if constraints.ActiveProtectionCount(s) != 1 {
		t.Fatal("resume inferred an end")
	}
	LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: scope, Source: "clear"}, time.Now(), io.Discard)
	s, _ = constraints.Load(scope)
	if constraints.ActiveProtectionCount(s) != 0 {
		t.Fatal("recorded same-id clear retained temporary protection")
	}
}

func TestSessionProtectionOffDoesNotChangeLegacyLifecycle(t *testing.T) {
	goalEnv(t, false)
	root := constraints.Canonical(t.TempDir())
	scope := testScope(t, "legacy-protection", root)
	_, err := constraints.Update(scope, func(s *constraints.State) error { constraints.SetGoal(s, "keep legacy goal"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := constraints.SetProtection(context.Background(), scope, 0, []string{"src/**"}, constraints.ProtectionUntilSessionEnd); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	LifecycleGoalHooks(logger, "SessionEnd", GoalEvent{Scope: scope, Reason: "clear"}, time.Now(), io.Discard)
	s, _ := constraints.Load(scope)
	if constraints.ActiveProtectionCount(s) != 0 || s.Protection.LastSessionEnd.IsZero() {
		t.Fatal("protection did not expire")
	}
	if !s.SealedAt.IsZero() || s.SealedReason != "" || s.EffectiveGoal().Text != "keep legacy goal" {
		t.Fatal("off protection changed legacy lifecycle")
	}
}
