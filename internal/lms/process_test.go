//go:build darwin || linux

package lms

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAbandonedLaneOnlyKillsItsOwnProcessAndCleansProfile(t *testing.T) {
	// Run a real process group, with a child that would otherwise survive its parent.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	ready, leaked := filepath.Join(dir, "ready"), filepath.Join(dir, "leaked")
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `(sleep 0.7 && touch "$2") & touch "$1"; wait`, "fixture", ready, leaked)
	prepareProcess(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer killTree(cmd.Process.Pid)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("fixture did not start")
		}
		time.Sleep(time.Millisecond)
	}
	birth := processBirth(cmd.Process.Pid)
	if birth == 0 {
		t.Fatal("no kernel start time for live child")
	}
	l := lane{dir: dir, id: uuid.NewString()}
	journal := func(stamp uint64) {
		id := uuid.NewString()
		path := profileDir(id)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		entry := queueEntry{ID: id, Running: true, Child: cmd.Process.Pid, ChildBirth: stamp}
		if err := l.change(ctx, func(q *[]queueEntry) error { *q = append(*q, entry); return nil }); err != nil {
			t.Fatal(err)
		}
		if err := l.change(ctx, func(q *[]queueEntry) error {
			if len(*q) != 0 {
				t.Fatal("abandoned entry still occupies the lane")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("abandoned profile remains: %v", err)
		}
	}
	journal(birth + 1)
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("reused PID was signalled: %v", err)
	}
	journal(birth)
	if err := cmd.Wait(); err == nil {
		t.Fatal("matching abandoned child was allowed to complete")
	}
	time.Sleep(800 * time.Millisecond)
	if _, err := os.Stat(leaked); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("descendant survived cancellation: %v", err)
	}
}
