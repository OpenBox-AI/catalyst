package hookflow

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
)

func TestDesktopApprovalRequiresCurrentTurn(t *testing.T) {
	oldHash := desktopapproval.DialogCDHash
	desktopapproval.DialogCDHash = strings.Repeat("a", 40)
	t.Cleanup(func() { desktopapproval.DialogCDHash = oldHash })
	root := t.TempDir()
	t.Setenv("OPENBOX_HOME", filepath.Join(root, "openbox"))
	scope := testScope(t, "session", root)
	logger := log.New(io.Discard, "", 0)
	RecordDesktopTurn(logger, scope, "turn-one")
	state, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fixture.txt")
	input, _ := json.Marshal(map[string]string{"file_path": path, "content": "fixture"})
	attempt := constraints.NewAttempt("Write", input, "", "attempt")
	changes := constraints.Normalise("Write", input, root, nil)

	for _, turn := range []string{"", "turn-other"} {
		ctx := WithDesktopTurn(context.Background(), turn)
		if got := desktopGateEdit(ctx, scope, state, root, "Write", "scope", attempt, changes); got.attempt != "" {
			t.Fatalf("uncorrelated tool call with turn %q is eligible", turn)
		}
	}
	ctx := WithDesktopTurn(context.Background(), "turn-one")
	first := desktopGateEdit(ctx, scope, state, root, "Write", "scope", attempt, changes)
	if first.attempt == "" {
		t.Fatal("current turn is ineligible")
	}
	RecordDesktopTurn(logger, scope, "turn-two")
	RecordDesktopTurn(logger, scope, "turn-one")
	state, err = constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	replayed := desktopGateEdit(ctx, scope, state, root, "Write", "scope", attempt, changes)
	if replayed.attempt == "" || replayed.action.Turn == first.action.Turn {
		t.Fatal("a replayed provider turn reused the old approval identity")
	}
}

// The desktop app is one more way to answer a drift question: with it
// available, a typed answer is still recorded and lets the retry through.
func TestTypedDriftAnswerStillWorksWithTheDesktopApp(t *testing.T) {
	oldHash := desktopapproval.DialogCDHash
	desktopapproval.DialogCDHash = strings.Repeat("a", 40)
	t.Cleanup(func() { desktopapproval.DialogCDHash = oldHash })
	if !desktopapproval.Available() {
		t.Fatal("the desktop app is not available to the test")
	}
	root, scope := fileBudgetSession(t, "typed-with-desktop", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/a.ts")
	if out := ackLocal(t, scope, "ack drift once just this one"); strings.Contains(out, "Allow once button") || !strings.Contains(out, "acknowledged") {
		t.Fatalf("typed answer: %s", out)
	}
	if r, out := driftWrite(t, scope, root, "src/api/a.ts", "typed-with-desktop-retry"); r.Handled {
		t.Fatalf("the answered retry was denied: %s", out)
	}
}
