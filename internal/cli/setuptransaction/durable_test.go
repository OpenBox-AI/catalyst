package setuptransaction

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDurableCreatesAndReplacesWithoutTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.json")
	for _, body := range []string{`{"state":"active"}`, `{"state":"recovering"}`, `{"state":"rolled_back"}`} {
		if err := durable(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if got := read(t, path); got != body {
			t.Fatalf("replacement = %q, want %q", got, body)
		}
	}
	assertNoTemporaryFiles(t, dir)
}

func TestDurableReportsReplacementFailureAndKeepsDestination(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "directory")
	sentinel := filepath.Join(target, "untouched")
	write(t, sentinel, "original")
	// Read-only output also checks cleanup of a failed temporary file on Windows.
	if err := durable(target, []byte("replacement"), 0400); err == nil {
		t.Fatal("replacing a directory reported success")
	}
	if got := read(t, sentinel); got != "original" {
		t.Fatal("destination changed after failure")
	}
	assertNoTemporaryFiles(t, dir)
}

func TestDurableReportsParentFailure(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "file")
	write(t, parent, "original")
	if err := durable(filepath.Join(parent, "journal.json"), []byte("replacement"), 0600); err == nil {
		t.Fatal("file used as a parent directory reported success")
	}
	if got := read(t, parent); got != "original" {
		t.Fatal("parent file changed after failure")
	}
	assertNoTemporaryFiles(t, dir)
}

func assertNoTemporaryFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".setup-") {
			t.Fatalf("failed replacement left temporary file %s", entry.Name())
		}
	}
}
