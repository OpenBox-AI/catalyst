package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

func shellInput(t *testing.T, cwd, home, command string) check.Input {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return check.Input{Kind: check.KindShell, Tool: "Bash", Input: raw, Cwd: cwd, Home: home}
}

// removalRepo has one committed file with new work in it, one file Git does not
// know, and ignored files.
func removalRepo(t *testing.T) (work, home string) {
	t.Helper()
	work, home = repo(t)
	work, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	write(t, work, ".gitignore", "ignored.log\nlocal/\nnode_modules/\n.env\n")
	git(t, work, "commit", "-qam", "ignore")
	write(t, work, "a.txt", "alpha, edited\n")
	write(t, work, "notes/new.md", "never added\n")
	write(t, work, "local/results.csv", "1,2,3\n")
	write(t, work, "node_modules/x/index.js", "x\n")
	write(t, work, ".env", "TOKEN=synthetic\n")
	return work, home
}

func TestRemovalBringsBackTheFiles(t *testing.T) {
	for _, tc := range []struct {
		command string
		back    map[string]string
	}{
		{"rm a.txt", map[string]string{"a.txt": "alpha, edited\n"}},
		{"rm dir/b.txt", map[string]string{"dir/b.txt": "bravo\n"}},
		{"rm -rf notes", map[string]string{"notes/new.md": "never added\n"}},
		{"cd notes && rm *.md", map[string]string{"notes/new.md": "never added\n"}},
		{"rm -rf local", map[string]string{"local/results.csv": "1,2,3\n"}},
		{"find notes local -name '*.*' -delete", map[string]string{"notes/new.md": "never added\n", "local/results.csv": "1,2,3\n"}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			work, home := removalRepo(t)
			removals := Removals(shellInput(t, work, home, tc.command))
			if len(removals) != 1 {
				t.Fatalf("removals = %+v", removals)
			}
			o := opts(home)
			s, err := TakeRemoval(context.Background(), o, removals[0])
			if err != nil {
				t.Fatal(err)
			}
			for p := range tc.back {
				if err := os.Remove(filepath.Join(work, filepath.FromSlash(p))); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := PlanRestore(context.Background(), home, s)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Apply(context.Background(), Options{Home: home}, plan, false); err != nil {
				t.Fatal(err)
			}
			for p, want := range tc.back {
				if got := read(t, work, p); got != want {
					t.Errorf("%s = %q, want %q", p, got, want)
				}
			}
		})
	}
}

// A backup never keeps a copy of an ignored secret, and does not store what a
// tool makes again.
func TestRemovalSavesNothing(t *testing.T) {
	work, home := removalRepo(t)
	for _, command := range []string{"rm .env", "rm -rf node_modules", "rm -rf notes/nothing"} {
		for _, r := range Removals(shellInput(t, work, home, command)) {
			if s, err := TakeRemoval(context.Background(), opts(home), r); !errors.Is(err, ErrNothingToSave) {
				t.Errorf("%s: %+v, %v", command, s, err)
			}
		}
	}
	outside := t.TempDir()
	write(t, outside, "x", "x")
	for _, command := range []string{"rm -rf " + outside, "rm -rf .git", `rm -rf "$DIR"`, "echo rm a.txt", "find . -name x", "rm -rf " + work} {
		if r := Removals(shellInput(t, work, home, command)); len(r) != 0 {
			t.Errorf("%s: %+v", command, r)
		}
	}
}
