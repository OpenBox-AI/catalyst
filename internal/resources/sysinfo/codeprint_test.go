//go:build darwin || linux

package sysinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

var t0Print = time.Unix(1700000000, 0)

func TestCodePrintChangesWithTheCode(t *testing.T) {
	for _, git := range []bool{true, false} {
		dir := t.TempDir()
		write := func(name, text string) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write("shard.sh", "one")
		write("lib.go", "one")
		repo := ""
		if git {
			repo = dir
			for _, a := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--no-verify", "-m", "x"}} {
				cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null"}, a...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", a, err, out)
				}
			}
		}
		print := func() string { return CodePrint(repo, dir, []string{"shard.sh"}, 10*time.Second) }
		first := print()
		if first == "" || print() != first {
			t.Fatalf("git=%v: not stable: %q", git, first)
		}
		if err := os.Chtimes(filepath.Join(dir, "lib.go"), t0Print, t0Print); err != nil {
			t.Fatal(err)
		}
		if print() != first {
			t.Errorf("git=%v: a new time alone counts as a change", git)
		}
		write("lib.go", "two")
		second := print()
		if second == first {
			t.Errorf("git=%v: an edit is not seen", git)
		}
		write("lib.go", "ten")
		if third := print(); third == second {
			t.Errorf("git=%v: a second edit of the same size is not seen", git)
		}
		write("new.go", "x")
		if print() == second {
			t.Errorf("git=%v: a new file is not seen", git)
		}
	}
}
