package durablefs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPublishNewNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "staging")
	destination := filepath.Join(dir, "backup.zip")
	if err := os.WriteFile(source, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PublishNew(source, destination); err == nil {
		t.Fatal("published over an existing backup")
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != "existing" {
		t.Fatalf("existing backup changed: %q, %v", got, err)
	}
	if err := os.Remove(destination); err != nil {
		t.Fatal(err)
	}
	if err := PublishNew(source, destination); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != "new" {
		t.Fatalf("published data: %q, %v", got, err)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("staging file still present: %v", err)
	}
}
