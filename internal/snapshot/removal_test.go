package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// takeDiscards saves what a command discards, as the hook does.
func takeDiscards(t *testing.T, work, home, command string) Snapshot {
	t.Helper()
	found := FindDiscards(shellInput(t, work, home, command))
	if len(found.Targets) != 1 || found.Targets[0].Ignored == nil {
		t.Fatalf("%s: %+v", command, found)
	}
	o := opts(home)
	o.Ignored = []IgnoredFiles{*found.Targets[0].Ignored}
	s, err := Take(context.Background(), o, work)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A clean of ignored files saves what a removal of them does.
func TestCleanSavesTheIgnoredFilesItReaches(t *testing.T) {
	for command, want := range map[string]string{
		"git clean -fdx":                                                 "ignored.log local/results.csv notes/new.md",
		"git clean -fdx -e '*.log'":                                      "local/results.csv notes/new.md",
		"git clean -fdx -e {ignored.log,x}":                              "notes/new.md", // the shell makes x a path
		"git clean -fdx -e '*.*' -e '!*.csv'":                            "local/results.csv notes/new.md",
		"echo results.csv | xargs -I{} git clean -fdx -e '*.*' -e '!{}'": "ignored.log local/results.csv notes/new.md",
		"git clean -fdx -e *.log":                                        "ignored.log local/results.csv notes/new.md",
		"git clean -fdx --exclude=local":                                 "ignored.log notes/new.md",
		"git clean -fdxe local":                                          "ignored.log notes/new.md",
		"git clean -fdx -e \"$KEEP\"":                                    "ignored.log local/results.csv notes/new.md",
		"git clean -fx":                                                  "ignored.log notes/new.md",
		"git clean -fdX local":                                           "local/results.csv notes/new.md",
		"git clean -fx '*.log'":                                          "ignored.log notes/new.md",
		`git clean -fdx "$DIR"`:                                          "ignored.log local/results.csv notes/new.md",
		"git clean -fdx /srv/somewhere-else":                             "ignored.log local/results.csv notes/new.md",
		"git -C local clean -fx":                                         "local/results.csv notes/new.md",
		"cd local && git clean -fx -- *.csv":                             "local/results.csv notes/new.md",
		"npm ci && git clean -ffdx && npm ci":                            "ignored.log local/results.csv notes/new.md",
	} {
		work, home := removalRepo(t)
		write(t, work, "ignored.log", "log\n")
		write(t, work, "local/node_modules/y", "y\n")
		s := takeDiscards(t, work, home, command)
		tracked := " .gitignore a.txt dir/b.txt old-name.txt "
		var got []string
		for _, p := range strings.Fields(git(t, privateDir(home, work), "ls-tree", "-r", "--name-only", s.Tree)) {
			if !strings.Contains(tracked, " "+p+" ") {
				got = append(got, p)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: saved %q, want %q", command, got, want)
		}
	}
}

func TestCleanOverTheLimitStillSavesUntrackedFiles(t *testing.T) {
	work, home := removalRepo(t)
	if err := os.Truncate(filepath.Join(work, "local", "results.csv"), maxRemovalBytes+1); err != nil {
		t.Fatal(err)
	}
	s := takeDiscards(t, work, home, "git clean -fdx")
	if files := git(t, privateDir(home, work), "ls-tree", "-r", "--name-only", s.Tree); !strings.Contains(files, "notes/new.md") || strings.Contains(files, "results.csv") {
		t.Errorf("saved %q", files)
	}
}

// Git fails to list folders two levels inside an ignored one.
func TestCleanDeepInsideAnIgnoredFolder(t *testing.T) {
	for command, want := range map[string]string{"-fdx": "local/sub/deep/z.csv local/sub/y.csv", "-fx": "local/sub/y.csv"} {
		work, home := removalRepo(t)
		write(t, work, "local/sub/y.csv", "1\n")
		write(t, work, "local/sub/deep/z.csv", "1\n")
		s := takeDiscards(t, work, home, "cd local/sub && git clean "+command)
		if got := strings.Fields(git(t, privateDir(home, work), "ls-tree", "-r", "--name-only", s.Tree, "local/")); strings.Join(got, " ") != want || s.Missed != "" {
			t.Errorf("%s: saved %q, missed %q", command, got, s.Missed)
		}
	}
}

// A large folder costs the developer neither the small files beside it nor the
// files that a removal on the same line names, and the snapshot says that some
// are missing. Files that hold secrets stay out.
func TestCleanSavesWhatFitsBesideALargeFolder(t *testing.T) {
	work, home := removalRepo(t)
	write(t, work, ".gitignore", "ignored.log\nlocal/\ndist/\nsecrets/\n*-secrets/\n.credentials/\n.envrc\n*.env\n*.tfvars\nkubeconfig\n")
	git(t, work, "commit", "-qm", "ignore more", ".gitignore")
	write(t, work, "dist/app.js", "x")
	if err := os.Truncate(filepath.Join(work, "dist", "app.js"), maxRemovalBytes-2); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"secrets/prod.yaml", ".envrc", "prod.env", "terraform.tfvars", "kubeconfig", "app-secrets/prod.yaml", ".credentials/token.json"} {
		write(t, work, f, "synthetic\n")
	}
	// The same in a folder of its own, as in a repository of several packages.
	write(t, work, "web/index.js", "x")
	git(t, work, "add", "web/index.js")
	git(t, work, "commit", "-qm", "web", "web/index.js")
	write(t, work, "web/local/results.csv", "1\n")
	write(t, work, "web/dist/app.js", "x")
	if err := os.Truncate(filepath.Join(work, "web", "dist", "app.js"), maxRemovalBytes+1); err != nil {
		t.Fatal(err)
	}
	local := IgnoredFiles{Dir: work, Paths: []string{"local"}, Literal: true}
	both := IgnoredFiles{Dir: work, Paths: []string{"web/dist", "local"}, Literal: true}
	all := IgnoredFiles{Dir: work}
	for name, sets := range map[string][]IgnoredFiles{"clean": {all}, "clean and removal": {all, local}, "clean and large removal": {all, both}} {
		o := opts(home)
		o.Ignored = sets
		s, err := Take(context.Background(), o, work)
		if err != nil {
			t.Fatal(err)
		}
		files := "\n" + git(t, privateDir(home, work), "ls-tree", "-r", "--name-only", s.Tree)
		if s.Missed != "ignored_too_large" || !strings.Contains(files, "\nlocal/results.csv") || !strings.Contains(files, "\nweb/local/results.csv") {
			t.Errorf("%s: missed %q, saved %q", name, s.Missed, files)
		}
		for _, f := range []string{"dist/", "secrets/", "credentials", "env", "tfvars", "kubeconfig"} {
			if strings.Contains(files, f) {
				t.Errorf("%s: saved %s", name, f)
			}
		}
	}
	for _, command := range []string{"git clean -fx", "git clean -fdx -e dist"} {
		if s := takeDiscards(t, work, home, command); s.Missed != "" {
			t.Errorf("%s: missed %q, but it deletes no large folder", command, s.Missed)
		}
	}
}

// A file that a later command of the same line wrote is shown before a restore
// replaces it.
func TestRestoreShowsWhatALaterCommandWrote(t *testing.T) {
	work, home := removalRepo(t)
	o := opts(home)
	o.Discards = [][]string{{"git", "reset", "--hard"}, {"git", "clean", "-fd"}}
	if found := FindDiscards(shellInput(t, work, home, "git reset --hard && git clean -fd && npm run build")); !found.Exact || len(found.Targets) != 2 {
		t.Fatalf("found = %+v", found)
	}
	s, err := Take(context.Background(), o, work)
	if err != nil {
		t.Fatal(err)
	}
	git(t, work, "reset", "-q", "--hard")
	git(t, work, "clean", "-qfd")
	write(t, work, "a.txt", "written by the build\n")
	write(t, work, "notes/new.md", "written by the build\n")
	plan, err := PlanRestore(context.Background(), home, s)
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Conflicts(); len(got) != 2 {
		t.Errorf("conflicts = %+v, want both files", got)
	}
}

// What a discard leaves is known only when nothing ahead of it can change it.
func TestFindDiscardsKnowsTheResultOnlyAfterInertCommands(t *testing.T) {
	for command, want := range map[string]bool{
		"git reset --hard":                          true,
		"git reset --hard && npm test":              true,
		"git status; git checkout . && npm ci":      true,
		"npm ci && git reset --hard":                false,
		"git fetch && git reset --hard origin/main": false,
		"export X=1; git reset --hard":              false,
		"if true; then git reset --hard; fi":        false,
	} {
		found := FindDiscards(discardTestInput(command))
		if len(found.Targets) == 0 || found.Exact != want {
			t.Errorf("%s: %+v, want exact %t", command, found, want)
		}
	}
}
