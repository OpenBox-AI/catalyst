package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/datatransfer"
)

func TestDesktopTransferRollbackAfterInterruption(t *testing.T) {
	home := t.TempDir()
	for name, body := range map[string]string{"rules.yaml": "previous", "retention.json": "previous"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	staged := t.TempDir()
	if err := os.WriteFile(filepath.Join(staged, "rules.yaml"), []byte("incoming"), 0o600); err != nil {
		t.Fatal(err)
	}
	interrupted := errors.New("interrupted")
	err := applyTransferFiles(t.Context(), home, staged, []string{"rules.yaml", "retention.json"}, func() error {
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	if err := recoverTransferFiles(home); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rules.yaml", "retention.json"} {
		b, err := os.ReadFile(filepath.Join(home, name))
		if err != nil || string(b) != "previous" {
			t.Fatalf("%s = %q, %v", name, b, err)
		}
	}
}

func TestDesktopTransferCommitAndRecovery(t *testing.T) {
	home, staged := t.TempDir(), t.TempDir()
	for _, name := range []string{"rules.yaml", "retention.json"} {
		if err := os.WriteFile(filepath.Join(staged, name), []byte("incoming"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyTransferFiles(t.Context(), home, staged, []string{"rules.yaml", "retention.json"}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := recoverTransferFiles(home); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rules.yaml", "retention.json"} {
		b, err := os.ReadFile(filepath.Join(home, name))
		if err != nil || string(b) != "incoming" {
			t.Fatalf("%s = %q, %v", name, b, err)
		}
	}
}

func TestDesktopTransferFenceWaitsForOpenJournalWriter(t *testing.T) {
	home := t.TempDir()
	release, err := lockDesktopTransfer(t.Context(), home, false)
	if err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(home, "writer.jsonl")
	writer, err := os.OpenFile(journal, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		release()
		t.Fatal(err)
	}
	defer writer.Close()
	t.Run("busy before writer closes", func(t *testing.T) {
		ctx, stop := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer stop()
		if done, err := lockDesktopTransfer(ctx, home, true); err == nil {
			done()
			t.Fatal("exclusive transfer acquired while writer owned the journal")
		}
	})
	if _, err := writer.WriteString("{}\n"); err != nil {
		release()
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		release()
		t.Fatal(err)
	}
	release()
	exclusive, err := lockDesktopTransfer(t.Context(), home, true)
	if err != nil {
		t.Fatal(err)
	}
	defer exclusive()
	if b, err := os.ReadFile(journal); err != nil || string(b) != "{}\n" {
		t.Fatalf("writer commit missing: %v", err)
	}
}

func TestDesktopTransferRecoveryUsesCodexDenyContract(t *testing.T) {
	home := isolateHome(t)
	if err := datatransfer.MkdirPrivate(filepath.Join(home, transferTransactionDir)); err != nil {
		t.Fatal(err)
	}
	a, out, _ := testApp(nil)
	code := a.transferEntry([]string{"hook", "codex", "--home", home, "PreToolUse"})
	if code != exitOK || !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("maintenance gate returned %d %s", code, out)
	}
}
