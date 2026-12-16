package datatransfer

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateStage(t *testing.T) {
	parent := t.TempDir()
	stage, err := TempPrivateDir(parent, "preview-")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivateDir(stage); err != nil {
		t.Fatalf("new private stage rejected: %v", err)
	}
	inherited := filepath.Join(parent, "inherited")
	if err := os.Mkdir(inherited, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inherited, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivateDir(inherited); err == nil {
		t.Fatal("accepted directory with default permissions")
	}
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(parent, "alias")
		if err := os.Symlink(stage, link); err != nil {
			t.Skipf("directory links unavailable: %v", err)
		}
		if err := CheckPrivateDir(link); err == nil {
			t.Fatal("accepted link to private directory")
		}
	})
}
