package scanner

import (
	"os"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func TestWindowsInboxOwner(t *testing.T) {
	dir := t.TempDir()
	f, err := store.CreateInboxFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	const block = "synthetic scanner input"
	if _, err := f.WriteString(block); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	scanner := &Server{Dir: dir}
	if text, err := scanner.readInbox(f.Name()); err != nil || text != block {
		t.Fatalf("read account-owned inbox file: %q, %v", text, err)
	}
	if _, err := os.Stat(f.Name()); !os.IsNotExist(err) {
		t.Fatalf("consumed inbox file remains: %v", err)
	}
}
