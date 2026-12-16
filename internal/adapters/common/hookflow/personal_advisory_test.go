package hookflow

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestPersonalComponentCheckStagesAfterTheAction(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	if err := os.Mkdir(filepath.Join(f.root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := "src/components/NewPanel.tsx"
	input := f.edit(t, path, "export function NewPanel() { return null }")
	var out bytes.Buffer
	result := PerCallGate(t.Context(), &out, discard(), PerCallInput{
		Scope: f.scope, Cwd: f.root, Tool: "Write", Input: input, ToolUseID: "reuse",
	})
	job := staged(t, f)
	if result.Handled || out.Len() != 0 || job.Reuse == nil || job.Status != constraints.PostJudgeStaged {
		t.Fatalf("result = %+v, stdout %q, staged judgement = %+v", result, out.String(), job)
	}
	if !strings.Contains(strings.Join(job.Reuse.Change.Added, "\n"), "function NewPanel") {
		t.Fatalf("staged job lacked the component addition: %+v", job.Reuse)
	}

	// A private call still runs structural checks, and its body never becomes a
	// detached model request.
	result = PerCallGate(t.Context(), io.Discard, discard(), PerCallInput{
		Activity: TraceActivity{InvocationID: "private-test", ContentPrivate: true}, Scope: f.scope, Cwd: f.root,
		Tool: "Write", Input: input, ToolUseID: "private-reuse",
	})
	if result.Handled || staged(t, f).ID != job.ID {
		t.Fatalf("a private action staged a model request: %+v", staged(t, f))
	}
}

func TestPersonalCompletedComponentWarningReachesNextModelHook(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	now := time.Now().UTC()
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		s.PostJudgements = append(s.PostJudgements, constraints.PostJudgement{
			ID: "reuse-result", Tool: "Write", Trigger: "src/components/NewPanel.tsx",
			At: now, Finished: now, Status: constraints.PostJudgeDone,
			ReuseFinding: &constraints.Finding{Result: constraints.ResultViolation},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var note string
	CollectPersonalJudgements(t.Context(), discard(), f.scope, nil, func(s string) { note = s })
	for _, fragment := range []string{"OpenBox warning [component-reuse]", "Why:", "Next:", "existing implementation"} {
		if !strings.Contains(note, fragment) {
			t.Fatalf("warning lacked %q: %q", fragment, note)
		}
	}
	CollectPersonalJudgements(t.Context(), discard(), f.scope, nil, func(s string) { note = s })
	if note != "" {
		t.Fatalf("the completed warning was delivered twice: %q", note)
	}
}

func TestPersonalKeepsWorkingWhileTheGoalExtractionIsPending(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	setGoal(t, f)
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		rev := s.PromptRevision + 1
		s.PromptRevision = rev
		s.PendingExtraction = &constraints.Pending{ToRevision: rev}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	result := LocalGate(t.Context(), io.Discard, discard(), denyContract{}, f.scope, f.root,
		"Write", f.edit(t, "src/login/form.ts", "x"), "pending-extraction")
	if result.Handled || time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("the current action waited for unfinished extraction: %+v", result)
	}
}
