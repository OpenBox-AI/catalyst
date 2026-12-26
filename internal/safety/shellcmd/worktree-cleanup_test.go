package shellcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResolveWorktreeCleanup(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "linked checkout")
	main := filepath.Join(root, "main")
	script := fmt.Sprintf(`export PATH="$HOME/bin:$PATH" S="%s"; export GOMAXPROCS=2 CARGO_BUILD_JOBS=2 VITEST_MAX_WORKERS=2; set -e
worktree="$PWD"
main="%s"
test "$worktree" = "%s"
test "$(git rev-parse HEAD)" = abc
test -z "$(git status --porcelain)"
git merge-base --is-ancestor HEAD origin/develop
journal=docs/fixture.md
cp "$journal" "$S/backup.txt"
cmp "$journal" "$S/backup.txt"
cd "$main"
git worktree remove "$worktree"
git branch -d fix/example
test ! -e "$worktree"
if git worktree list --porcelain | grep -Fx "worktree $worktree"; then exit 1; fi
git log -1 --oneline origin/develop
echo 'verified'`, filepath.ToSlash(root), filepath.ToSlash(main), filepath.ToSlash(cwd))
	p := Parse(script, cwd, root)
	got, ok := ResolveWorktreeCleanup(script, cwd, p)
	want := WorktreeCleanup{Start: cwd, Target: cwd, Directory: main, Branch: "fix/example", Destination: filepath.Join(root, "backup.txt")}
	if !ok || got != want {
		t.Fatalf("cleanup = %+v, %v, want %+v; reason %s", got, ok, want, p.Reason)
	}
	if !reflect.DeepEqual(p, Parse(script, cwd, root)) {
		t.Fatal("changed the input parse")
	}
	literal := fmt.Sprintf(`set -e; cd "%s"; git worktree remove "%s"`, filepath.ToSlash(main), filepath.ToSlash(cwd))
	if got, ok := ResolveWorktreeCleanup(literal, cwd, Parse(literal, cwd, "")); !ok || got != (WorktreeCleanup{Start: cwd, Target: cwd, Directory: main}) {
		t.Fatalf("literal cleanup = %+v, %v", got, ok)
	}
	for _, tc := range []struct{ old, replacement string }{
		{`"$HOME/bin:$PATH"`, `"/other/bin:$PATH"`},
		{`"$HOME/bin:$PATH"`, `"$HOME/bin:$OTHER:$PATH"`},
		{"set -e", "set +e"},
		{"set -e", "true"},
		{"set -e", "set -e; PWD=/other"},
		{"set -e", "set -e; export GIT_DIR=/other"},
		{"set -e", "set -e; export IFS=/"},
		{"set -e", `set -e; IFS="$PWD"`},
		{"set -e", "set -e; export LD_PRELOAD=/other"},
		{"set -e", "set -e; export GOMAXPROCS=/other"},
		{"git log", "git branch --list"},
		{`"$worktree"
git branch`, `"$HOME"
git branch`},
		{"set -e", "set -e; declare -n worktree=main"},
		{`"$PWD"`, `"$(pwd)"`},
		{`"$PWD"`, `"${PWD:-/other}"`},
		{`"$S/backup.txt"`, `"$UNKNOWN/backup.txt"`},
		{`"$S/backup.txt"`, `$S/backup.txt`},
		{"cp ", "cp x /tmp/file; cp "},
		{"cmp ", "main=/elsewhere; cmp "},
		{"cmp ", "printf -v main /other; cmp "},
		{"cmp ", "echo ${main:=/other}; cmp "},
		{"cmp ", "echo $(touch x); cmp "},
		{"cmp ", "echo hello > file; cmp "},
		{"cmp ", "cmp -s x y & cmp "},
		{"cd ", "! cd "},
		{"cd ", "false && cd "},
		{"cd ", "cd /other; cd "},
		{"cd ", "cd -P "},
		{"git worktree remove", "git worktree remove --force"},
		{"git worktree remove", "git -C /other worktree remove"},
		{"git branch -d", "git branch -D"},
		{"exit 1", "rm -f file"},
		{"git status", "git status --output=file"},
		{"git log", "git log --output=file"},
		{"echo 'verified'", "touch file"},
	} {
		bad := strings.Replace(script, tc.old, tc.replacement, 1)
		if got, ok := ResolveWorktreeCleanup(bad, cwd, Parse(bad, cwd, root)); ok || got != (WorktreeCleanup{}) {
			t.Errorf("accepted %q replacing %q: %+v", tc.replacement, tc.old, got)
		}
	}

	if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "git"), nil, 0700); err != nil {
		t.Fatal(err)
	}
	if _, ok := ResolveWorktreeCleanup(script, cwd, p); ok {
		t.Fatal("accepted a different Git executable")
	}
}
