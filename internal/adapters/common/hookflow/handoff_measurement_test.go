package hookflow

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMeasureHandoffReadsBeyondObservationBudget(t *testing.T) {
	stamp := time.Now().Add(-time.Hour)
	root, path := scanFixture(t, stamp)
	const size = 60 << 20
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	if got := scanWorktree(t.Context(), root, false); got.Gap == "" || got.Files["notes"].Reason != "file_read_limit" {
		t.Fatal("ordinary scan exceeded its per-tool budget")
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var previous string
	for _, tail := range []byte{' ', '\n'} {
		if _, err := f.WriteAt([]byte{tail}, size-1); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		snapshot, err := measureHandoff(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		got := checkoutDigest(snapshot)
		if got == "" || got == previous || snapshot.Files["notes"].Text != nil {
			t.Fatal("handoff missed a same-size tail edit or retained file contents")
		}
		previous = got
	}
}

func TestMeasureHandoffRejectsIncompleteSnapshot(t *testing.T) {
	root, path := scanFixture(t, time.Now())
	if err := os.Truncate(path, (256<<20)+1); err != nil {
		t.Fatal(err)
	}
	snapshot, err := measureHandoff(t.Context(), root)
	if snapshot != nil || err == nil || !strings.Contains(err.Error(), "256 MiB") || strings.Contains(err.Error(), "notes") {
		t.Fatalf("expected path-free handoff budget error, got %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if snapshot, err := measureHandoff(ctx, root); snapshot != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled measurement: %v", err)
	}
}

func TestMeasureHandoffMatchesToolDigestWithoutRetainingText(t *testing.T) {
	root, _ := scanFixture(t, time.Now())
	ordinary := scanWorktree(t.Context(), root, true)
	if ordinary.Files["notes"].Text == nil {
		t.Fatal("expected captured baseline")
	}
	snapshot, err := measureHandoff(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Files["notes"].Text != nil || checkoutDigest(snapshot) != checkoutDigest(ordinary) {
		t.Fatal("handoff retained text or diverged from tool measurement")
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if snapshot, err := measureHandoff(ctx, root); snapshot != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired measurement: %v", err)
	}
}
