package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/datatransfer"
)

func TestDesktopBackupExportProtectsTarget(t *testing.T) {
	seedTimelineCLI(t)
	home, _ := devconfig.Home()
	stage := filepath.Join(home, "private")
	if err := datatransfer.MkdirPrivate(stage); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(stage, "stage")
	code, status := transferTestCLI(t, map[string]any{"passphrase": "backup path fixture"}, "export", "--output", out, "--destination", filepath.Join(home, "protected.zip"))
	if code == exitOK || status != "{\"error\":\"protected_destination\"}\n" {
		t.Fatalf("protected status %d %q", code, status)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage exists after failure: %v", err)
	}
}

func TestDesktopBackupExportRejectsDestinationAliases(t *testing.T) {
	seedTimelineCLI(t)
	home, _ := devconfig.Home()
	dir := t.TempDir()
	source := filepath.Join(home, "owned.db")
	if err := os.WriteFile(source, []byte("protected"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []struct {
		name string
		link func(string, string) error
		old  string
	}{
		{"hardlink", os.Link, source},
		{"symlink", os.Symlink, source},
		{"symlink-parent", os.Symlink, home},
	} {
		t.Run(alias.name, func(t *testing.T) {
			p := filepath.Join(dir, alias.name)
			if err := alias.link(alias.old, p); err != nil {
				t.Skipf("fixture link unavailable: %v", err)
			}
			dest := p
			if alias.old == home {
				dest = filepath.Join(p, "alias.db")
			}
			stage := filepath.Join(filepath.Dir(dest), "private")
			if err := os.MkdirAll(stage, 0700); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(stage, "file")
			code, status := transferTestCLI(t, map[string]any{"passphrase": "backup alias fixture"}, "export", "--output", out, "--destination", dest)
			if code == exitOK || status != "{\"error\":\"protected_destination\"}\n" {
				t.Fatalf("alias status %d %q", code, status)
			}
			if b, err := os.ReadFile(source); err != nil || string(b) != "protected" {
				t.Fatalf("protected file changed: %v", err)
			}
		})
	}
}
