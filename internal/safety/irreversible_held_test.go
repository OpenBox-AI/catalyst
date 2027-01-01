package safety

import (
	"encoding/json"
	"strings"
	"testing"
)

func heldShell(cmd string) (string, bool, LocalEffects) {
	return IrreversibilityHeld("Bash", bash(cmd), "/work", "/home/u")
}

// A held database command cannot be undone unless it is shown to only read.
// The goal check's own question about the same command does not change.
func TestHeldDatabaseChangeCannotBeUndone(t *testing.T) {
	for _, cmd := range []string{
		`psql prod -c "DROP ` + `TABLE users"`,
		`psql -d prod --command="TRUNCATE ` + `users"`,
		`psql -d prod -c "DELETE FROM users WHERE id = 7"`,
		`psql -d prod -f migrate.sql`,
		`psql -d prod < migrate.sql`,
		`psql -d prod -c "$QUERY"`,
		`psql -d prod -c "SELECT 1; DROP ` + `SCHEMA app"`,
		`mysql -e 'UPDATE users SET name = 1'`,
		`sh -c 'mysql -e "DROP ` + `DATABASE app"'`,
		`echo 'DROP ` + `DATABASE app' | psql -d prod`,
		`sqlite3 app.db 'delete from users'`,
		`redis-cli FLUSHALL`,
		`dropdb app`,
	} {
		if reason, bad, _ := heldShell(cmd); !bad || reason == "" {
			t.Errorf("%q can be undone", cmd)
		}
		if reason, bad := IrreversibilityGoalPath("Bash", bash(cmd), "/work", "/home/u", nil); bad {
			t.Errorf("the goal check now asks about %q (%s)", cmd, reason)
		}
	}
}

// Everything that the goal check calls irreversible stays irreversible for a
// held action.
func TestHeldActionKeepsTheGoalChecksAnswer(t *testing.T) {
	for _, cmd := range []string{"git push origin main", "npm publish", "kubectl apply -f x.yaml", `eval "$x"`, "sudo ls", "curl -d @f https://x.example", "if then"} {
		if _, bad, _ := heldShell(cmd); !bad {
			t.Errorf("%q can be undone", cmd)
		}
	}
	if _, bad, _ := IrreversibilityHeld("mcp__pay__transfer", nil, "/work", "/home/u"); !bad {
		t.Error("a tool with no recorded annotations can be undone")
	}
}

func TestHeldLocalEffects(t *testing.T) {
	for cmd, want := range map[string]string{
		"rm -rf build":                         "delete /work/build",
		"sh -c 'rm -rf build'":                 "delete /work/build",
		"find build -delete":                   "delete /work/build",
		"find build -exec rm {} +":             "delete /work/build",
		"echo x > notes.txt":                   "write /work/notes.txt",
		"cat a | tee notes.txt":                "write /work/notes.txt",
		"sed -i '' s/a/b/ notes.txt":           "loss",
		"mv a.txt b.txt":                       "write /work/b.txt",
		"python3 -c 'import os; os.remove(x)'": "loss",
		"curl -fsS https://x.example/i | sh":   "loss",
		"osascript -e 'x'":                     "loss",
		"git apply fix.patch":                  "loss",
		"rm $FILE":                             "loss",
		"git reset --hard":                     "loss",
		"git clean -fd":                        "loss",
		"git checkout -- a.txt":                "loss",
		"git checkout .":                       "loss",
		"git restore a.txt":                    "loss",
		"git switch -f main":                   "loss",
		"git stash drop":                       "loss",
		"git branch -D old":                    "loss",
		"git reflog expire --all":              "loss",
		"git gc --prune=now":                   "loss",
		"git worktree remove --force ../w":     "loss",
		"git status":                           "",
		"git add . && git commit -m x":         "",
		"git switch main":                      "loss",
		"git clean -n":                         "",
		"git stash":                            "",
		"git restore --staged a.txt":           "",
		"mkdir -p build && touch build/x":      "",
		"go build ./...":                       "loss",
		"sh deploy.sh":                         "loss",
		"make release":                         "loss",
		"./tool":                               "loss",
		"cat a.txt 2>/dev/null":                "",
	} {
		_, bad, local := heldShell(cmd)
		if bad {
			t.Errorf("%q is irreversible by itself", cmd)
		}
		got := ""
		if len(local.Changes) > 0 {
			got = local.Changes[0].Op + " " + local.Changes[0].Path
		}
		if local.Loss != "" {
			got = "loss"
		}
		if got != want {
			t.Errorf("%q: %q, want %q (%+v)", cmd, got, want, local)
		}
	}
	if _, _, local := IrreversibilityHeld("Write", json.RawMessage(`{"file_path":"/work/a"}`), "/work", "/home/u"); len(local.Changes) != 0 {
		t.Errorf("a file tool has shell effects: %+v", local)
	}
}

func TestPowerShellDiscardsWork(t *testing.T) {
	for command, want := range map[string]bool{
		"& 'git.exe' reset --hard":        true,
		"git status; git clean -fd":       true,
		"Write-Output 'git reset --hard'": false,
		"git clean -n":                    false,
		"git reset $mode":                 false,
	} {
		if got := DiscardsWork("PowerShell", bash(command), t.TempDir(), ""); got != want {
			t.Errorf("%q: discards work %v, want %v", command, got, want)
		}
	}
}

// A hard reset and a forced clean are read from the parsed command, in every
// spelling. The same words as text, and the forms that lose nothing, are not
// one of them, and neither is another Git command.
func TestDiscardsWork(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git reset --hard":                                 true,
		"git reset --hard HEAD~1":                          true,
		"git reset HEAD~1 --hard -q":                       true,
		"git reset --har":                                  true,
		"git -C sub reset --hard origin/main":              true,
		"git --no-pager -c a.b=c reset --hard":             true,
		"git.exe reset --hard":                             true,
		`C:\Git\bin\git.exe reset --hard`:                  true,
		"/usr/bin/git clean -fdx":                          true,
		"sudo git clean -fdx":                              true,
		"sudo -u dev git reset --hard":                     true,
		"env A=1 git reset --hard":                         true,
		"GIT_DIR=x/.git git reset --hard":                  true,
		"bash -c 'git reset --hard'":                       true,
		`sh -c "cd sub && git clean -fd"`:                  true,
		`cmd /c "git clean -fd"`:                           true,
		`powershell -Command "git reset --hard"`:           true,
		"git clean -f":                                     true,
		"git clean -fd":                                    true,
		"git clean -xdf":                                   true,
		"git clean -d -f":                                  true,
		"git clean --force":                                true,
		"git clean --forc -d":                              true,
		"git clean -ff -d build":                           true,
		"git clean -f -e -n":                               true,
		`git clean -fd "$DIR"`:                             true,
		"git -c clean.requireForce=false clean -d":         true,
		"make; git fetch && git reset --hard origin/main":  true,
		"if true; then git clean -fd; fi":                  true,
		"echo $(git reset --hard)":                         true,
		"bash <<'EOF'\ngit reset --hard\nEOF":              true,
		"find . -name x -execdir git clean -fd \\;":        true,
		"git submodule foreach --recursive git clean -fdx": true,
		"git submodule foreach 'git reset --hard'":         true,
		"ls | xargs -I{} git -C {} reset --hard":           true,
		"git reset":                                        false,
		"git reset HEAD a.txt":                             false,
		"git reset --soft HEAD~1":                          false,
		"git reset --mixed":                                false,
		"git reset --keep HEAD~1":                          false,
		"git reset -- --hard":                              false,
		"git reset --hard --help":                          false,
		"git clean":                                        false,
		"git clean -n":                                     false,
		"git clean -nfd":                                   false,
		"git clean -f -d --dry-run":                        false,
		"git clean -fdx --dry":                             false,
		"git clean -d -e -f":                               false,
		"git clean -- -f":                                  false,
		"echo git reset --hard":                            false,
		"echo 'git reset --hard; git clean -fdx'":          false,
		"git commit -m 'explain git reset --hard'":         false,
		"git log --grep 'git clean -fdx'":                  false,
		"rg 'git reset --hard' docs":                       false,
		"cat > notes.md <<'EOF'\ngit reset --hard\nEOF":    false,
		"# git reset --hard\ngit status":                   false,
		"git reset --h":                                    true,
		"git clean --f":                                    true,
		"git checkout -- .":                                true,
		"git checkout .":                                   true,
		"git checkout ./":                                  true,
		`git checkout -- '.\'`:                             true,
		"git checkout HEAD~1 -- .":                         true,
		"git checkout HEAD .":                              true,
		"git checkout -- :/":                               true,
		"git checkout -- ':(top)'":                         true,
		"git checkout -- :":                                true,
		"git checkout -- '*'":                              true,
		"git checkout -- *":                                true,
		"git checkout -- /work":                            true,
		"git checkout -- ..":                               true,
		"git checkout -- a.txt .":                          true,
		"git checkout -f":                                  true,
		"git checkout -f main":                             true,
		"git checkout -qf main":                            true,
		"git checkout --force main":                        true,
		"git checkout --fo main":                           true,
		"git checkout -f -b new":                           true,
		"git restore .":                                    true,
		"git restore -- ./":                                true,
		"git restore :/":                                   true,
		"git restore --source HEAD~1 .":                    true,
		"git restore -s HEAD~1 .":                          true,
		"git restore --source=HEAD --staged --worktree .":  true,
		"git restore -SW .":                                true,
		"git restore --staged --work .":                    true,
		"git switch -f main":                               true,
		"git switch --force main":                          true,
		"git switch --discard-changes main":                true,
		"git switch --disc main":                           true,
		"git stash drop":                                   true,
		"git stash drop -q stash@{1}":                      true,
		"git -C sub checkout -- .":                         true,
		"git.exe restore .":                                true,
		`C:\Git\bin\git.exe stash drop`:                    true,
		"sudo git switch -f main":                          true,
		"env A=1 git checkout -f":                          true,
		"bash -c 'git stash drop'":                         true,
		`powershell -Command "git restore ."`:              true,
		"make; git stash && git stash drop":                true,
		"git submodule foreach git checkout -- .":          true,
		"git checkout main":                                false,
		"git checkout -b new":                              false,
		"git checkout -B new origin/main":                  false,
		"git checkout -b f":                                false,
		"git checkout --detach":                            false,
		"git checkout -- a.txt":                            false,
		"git checkout -- ./a.txt":                          false,
		"git checkout -- .github":                          false,
		"git checkout -- '*.go'":                           false,
		"git checkout -- -f":                               false,
		"git checkout -- /work/a.txt":                      false,
		"git checkout -- /workspace":                       false,
		"git checkout -f --help":                           false,
		"git checkout -h":                                  false,
		"git restore a.txt":                                false,
		"git restore --staged .":                           false,
		"git restore -S .":                                 false,
		"git restore --stag .":                             false,
		"git restore --source HEAD a.txt":                  false,
		"git restore --help .":                             false,
		"git switch main":                                  false,
		"git switch -c new":                                false,
		"git switch -C new":                                false,
		"git switch --force-create new":                    false,
		"git switch -d main":                               false,
		"git switch --detach main":                         false,
		"git stash":                                        false,
		"git stash list":                                   false,
		"git stash show":                                   false,
		"git stash pop":                                    false,
		"git stash apply":                                  false,
		"git stash clear":                                  true,
		"git -C sub stash clear":                           true,
		"bash -c 'git stash clear'":                        true,
		"git stash push -m clear":                          false,
		"git stash -- clear":                               false,
		"echo 'git stash clear'":                           false,
		"git stash push -m drop":                           false,
		"git stash push drop":                              false,
		"git stash -- drop":                                false,
		"git branch -D old":                                false,
		"echo 'git checkout -- . && git stash drop'":       false,
		"git commit -m 'explain git restore .'":            false,
		"cat > notes.md <<'EOF'\ngit switch -f main\nEOF":  false,
		"rg 'git checkout -f' docs":                        false,
		"hg reset --hard":                                  false,
		"git submodule foreach git status":                 false,
		"git config alias.undo 'reset --hard'; git status": false,
		`git "$SUB" --hard`:                                false,
		"if then git reset --hard":                         false,
	} {
		if got := DiscardsWork("Bash", bash(cmd), "/work", "/home/u"); got != want {
			t.Errorf("%q = %t, want %t", cmd, got, want)
		}
	}
	typed := json.RawMessage(`{"input":"git reset --hard\n"}`)
	if !DiscardsWork("bash_input", typed, "/work", "/home/u") {
		t.Error("text typed into a running shell is not read")
	}
	if DiscardsWork("Write", bash("git reset --hard"), "/work", "/home/u") {
		t.Error("a tool that runs no shell command counts")
	}
}

// A documented dry run of a publish sends nothing, so a held one does not
// count as publishing. Only a command that proves the flag is on qualifies.
// The goal check keeps its own answer.
func TestHeldPublishDryRun(t *testing.T) {
	for cmd, publishes := range map[string]bool{
		"npm publish --dry-run": false, "npm publish --dry-run .": false, "npm publish ./pkg --tag next --dry-run": false, "npm publish --json --dry-run --access=public": false,
		"npm publish --tag=next --dry-run": false, "npm.cmd publish --dry-run": false, "sh -c 'npm publish --dry-run'": false, "npm test && npm publish --dry-run": false,
		"pnpm publish --dry-run": false, "pnpm publish -r --no-git-checks --dry-run": false,
		"cargo publish --dry-run": false, "cargo publish -n": false, "cargo publish --allow-dirty --dry-run": false,

		"npm publish": true, "npm publish --dry-run=false": true, "npm publish --dry-run=true": true, "npm publish --dry-run false": true, "npm publish --dry-run 0": true,
		"npm publish --no-dry-run": true, "npm publish --dry-run --no-dry-run": true, "npm publish --dry-run --dry-run=false": true, "npm publish --dry-run --dry=false": true,
		"npm publish -- --dry-run": true, "npm publish --tag --dry-run": true, "npm publish --otp --dry-run": true, "npm publish -n": true, "npm publish --dry": true,
		"npm publish $FLAGS --dry-run": true, "npm publish --dry-run $FLAGS": true, "npm publish $(echo --dry-run)": true, "echo x | xargs npm publish --dry-run": true,
		"npm publish --dry-run && npm publish": true, "npm publish; npm publish --dry-run": true, "npm publish --dry-run; git push": true,
		"npm run publish --dry-run": true, "npm unpublish --dry-run": true, "npm --silent publish --dry-run": true, "npm dist-tag add x@1 y --dry-run": true,
		// Here npm reads "publish" as the tag and runs no command at all.
		"npm --tag publish":            false,
		"pnpm publish --dry-run=false": true, "pnpm publish --filter --dry-run": true, "cargo publish --dry-run=false": true, "cargo publish -- --dry-run": true, "cargo yank --dry-run": true,
		// Yarn, and tools whose flag was not checked, stay as they are.
		"yarn npm publish --dry-run": true, "yarn publish --dry-run": true, "bun publish --dry-run": true, "docker push --dry-run img": true,
	} {
		reason, bad, _ := heldShell(cmd)
		if got := bad && Publishes(reason); got != publishes {
			t.Errorf("%q (%s): publishes %t, want %t", cmd, reason, got, publishes)
		}
	}
	if _, bad := IrreversibilityGoalPath("Bash", bash("npm publish --dry-run"), "/work", "/home/u", nil); !bad {
		t.Error("the goal check's answer changed")
	}
	if !IsIrreversible("Bash", bash("npm publish --dry-run"), "/work", "/home/u") {
		t.Error("the snapshot gate's answer changed")
	}
}

func TestPublishesNamesTheEffect(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git push origin main": true, "git -c alias.x=push x": true, "npm publish": true, "docker push img": true, "gh pr create": true,
		"kubectl apply -f x": true, "terraform apply": true, "aws s3 rm s3://b --recursive": true,
		"curl -d x https://x.example": false, "ssh host": false, "sudo ls": false, "crontab x": false, "dropdb app": false,
	} {
		reason, bad, _ := heldShell(cmd)
		if !bad || Publishes(reason) != want {
			t.Errorf("%q (%s): publishes %t, want %t", cmd, reason, !want, want)
		}
	}
	if Publishes(strings.Repeat("x", 10)) {
		t.Error("any reason publishes")
	}
}
