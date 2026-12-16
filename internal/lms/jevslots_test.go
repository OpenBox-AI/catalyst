package lms

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func useJevSlots(t *testing.T, n int) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "jev-slots")
	oldDir, oldCount := jevSlotDir, jevSlotCount
	jevSlotDir = func() string { return dir }
	jevSlotCount = func() int { return n }
	t.Cleanup(func() { jevSlotDir, jevSlotCount = oldDir, oldCount })
	return dir
}

func wantSlotTimeout(t *testing.T, wait time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	release, err := acquireJevSlot(ctx)
	var judgeErr *Error
	if !errors.As(err, &judgeErr) || judgeErr.Code != CodeTimeout {
		if release != nil {
			release()
		}
		t.Fatalf("slot past the limit = %v, want a timeout", err)
	}
}

func TestJevSlotsBoundScorersAndSpendTheCallersDeadline(t *testing.T) {
	useJevSlots(t, 2)
	first, err := acquireJevSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second, err := acquireJevSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	wantSlotTimeout(t, 60*time.Millisecond)
	if waited := time.Since(start); waited < 50*time.Millisecond {
		t.Fatalf("a full pool answered after %v, before the deadline", waited)
	}

	// A waiter takes the slot a release frees.
	got := make(chan error, 1)
	go func() {
		release, err := acquireJevSlot(t.Context())
		if err == nil {
			release()
		}
		got <- err
	}()
	first()
	first() // Releasing twice frees nothing more.
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a waiter did not take the released slot")
	}
	second()
}

func TestJevSlotsRefuseAnExpiredDeadlineWithoutTakingASlot(t *testing.T) {
	useJevSlots(t, 1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if release, err := acquireJevSlot(ctx); err == nil {
		release()
		t.Fatal("an expired deadline took a slot")
	}
	release, err := acquireJevSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestJevSlotsLeaveTheScorerUnboundedWhenTheFolderIsUnusable(t *testing.T) {
	dir := useJevSlots(t, 1)
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		release, err := acquireJevSlot(ctx)
		cancel()
		if err != nil {
			t.Fatalf("an unusable slot folder failed the check: %v", err)
		}
		release()
	}
}

// A native action session holds its slot for the life of its scorer process
// and frees it when the action ends.
func TestNativeJevSessionHoldsItsScorerSlot(t *testing.T) {
	assets := os.Getenv("OPENBOX_TEST_JEV_BUNDLE")
	if assets == "" {
		t.Skip("set OPENBOX_TEST_JEV_BUNDLE to the native scorer and model directory")
	}
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	useJevSlots(t, 1)
	j := jevStyleActionJudge{executable: filepath.Join(assets, jevExecutableName())}
	sess := Session{Provider: Claude, AgentID: "local", CheckoutKey: CheckoutKey(t.TempDir()), SessionID: "jev-slot"}
	input := AdjudicationInput{Attempt: strings.Repeat("c", 64), Action: "Write docs/release.txt: Audience: customer",
		Items: []AdjudicationItem{{Kind: "contextual", Criterion: "The new release note explicitly declares an audience."}}}

	ctx, closeSession := WithActionJudgeSession(t.Context(), j)
	if result, err := j.JudgeAction(ctx, sess, input); err != nil || len(result.Scores) != 1 || result.Failures != nil {
		closeSession()
		t.Fatalf("first action = %+v, %v", result, err)
	}
	// The worker is still alive between batches, so the only slot is taken.
	wantSlotTimeout(t, 100*time.Millisecond)
	closeSession()

	result, err := j.JudgeAction(t.Context(), sess, input)
	if err != nil || len(result.Scores) != 1 || result.Failures != nil {
		t.Fatalf("action after the first ended = %+v, %v", result, err)
	}
	release, err := acquireJevSlot(t.Context())
	if err != nil {
		t.Fatalf("the slot was not freed after the action: %v", err)
	}
	release()
}
