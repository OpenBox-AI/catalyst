package hookflow

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A transcript read again after collection goes through the collector's own
// guards, and its identity survives appends but not a replacement.
func TestFinopsSourceRereadUsesTheCollectorGuards(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, identity, err := ReadFinopsSource(path)
	if err != nil || string(raw) != "{}\n" {
		t.Fatalf("read %q (%v)", raw, err)
	}
	if got, err := FinopsSourceIdentity(path); err != nil || got != identity {
		t.Fatalf("identity %q (%v), want %q", got, err, identity)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{}\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if got, _ := FinopsSourceIdentity(path); got != identity {
		t.Fatal("an append changed the transcript's identity")
	}
	replacement := filepath.Join(dir, "replacement.jsonl")
	if err = os.WriteFile(replacement, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if got, _ := FinopsSourceIdentity(path); got == identity {
		t.Fatal("a replaced transcript kept its identity")
	}
	if _, err = FinopsSourceIdentity(filepath.Join(dir, "absent.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("absent transcript: %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	link := filepath.Join(dir, "link.jsonl")
	if err = os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err = ReadFinopsSource(link); err == nil {
		t.Fatal("read a transcript through a symlink")
	}
	if _, err = FinopsSourceIdentity(link); err == nil {
		t.Fatal("identified a transcript through a symlink")
	}
}
