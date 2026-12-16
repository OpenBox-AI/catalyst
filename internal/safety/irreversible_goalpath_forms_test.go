package safety

import "testing"

// A first word with a backslash is read both ways on the goal path: as the
// shell reads it (the backslash escapes the next letter, so g\it is git) and
// as the Windows path of a program. The goal path keeps the stricter answer.
func TestGoalPathReadsABackslashProgramBothWays(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`g\it push`, true, true},
		{`gi\t push origin main --force`, true, true},
		{`s\sh host`, true, true},
		{`n\pm publish`, true, true},
		{`rsyn\c -a --delete a/ /tmp/x`, true, true},
		{`true; g\it push`, true, true},
		{`\git push`, true, true},
		{`git\ push`, false, false},
		{`g\it status`, false, false},
		{`ls && gi\t status`, false, false},

		// The Windows readings stay as they were.
		{`C:\Windows\System32\cmd.exe /c git push`, true, false},
		{`.\git.exe push`, true, false},
		{`C:\Git\git.exe push`, true, false},
		{`..\tools\git.exe push`, true, false},
		{`C:\Git\git.exe status`, false, false},
		{`echo C:\Temp\x`, false, false},
		{`.\build.exe`, false, false},
	})
}

// GNU parallel appends each argument that follows ::: (or --) to the command
// when the command has no {}: parallel git ::: push runs git push.
func TestGoalPathReadsParallelArguments(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`parallel git ::: push`, true, true},
		{`parallel -j1 git ::: push`, true, true},
		{`parallel git -- push`, true, true},
		{`parallel sh -c ::: 'git push'`, true, true},
		{`parallel git ::: status push`, true, true},
		{`parallel git {} ::: push`, true, true},
		{`parallel git {} ::: status push`, true, true},
		{`parallel -j2 git push ::: a b`, true, true},

		// An argument source that is not literal, several groups, a file and
		// standard input are not in the call's text.
		{`parallel git ::: $(echo push)`, true, false},
		{`parallel git ::: a ::: push`, true, false},
		{`parallel git ::::+ args.txt`, true, false},
		{`parallel git :::: args.txt`, true, false},
		{`parallel -a args.txt git`, true, false},
		{`parallel --arg-file args.txt git`, true, false},
		{`echo push | parallel git`, true, false},
		{`parallel git {.} ::: push.txt`, true, false},
		{`parallel git {= s/x// =} ::: push`, true, false},

		{`parallel echo ::: a b c`, false, false},
		{`parallel git status ::: a b`, false, false},
		{`parallel -j4 go test ::: ./a ./b`, false, false},
		{`parallel echo {} ::: a b`, false, false},
		{`echo x | parallel echo`, false, false},
		{`ls | parallel gzip`, false, false},
	})
}

// xargs that feeds a shell the script it runs: the text is in the input, not
// in the call.
func TestGoalPathCountsXargsFeedingAShell(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`printf 'git push' | xargs -0 sh -c`, true, false},
		{`echo 'git push' | xargs -I{} bash -c '{}'`, true, false},
		{`echo 'git push' | xargs -I@ sh -c @`, true, false},
		{`echo 'git push' | xargs -I＠ sh -c ＠`, true, false},
		{`echo 'git push' | xargs -I XX sh -c XX`, true, false},
		{`echo 'git push' | xargs -0I {} sh -c '{}'`, true, false},
		{`echo 'git push' | xargs --replace sh -c '{}'`, true, false},
		{`echo 'git push' | xargs --replace=@ sh -c @`, true, false},
		{`echo push | xargs -i sh -c 'git {}'`, true, true}, // git {} is an unknown subcommand: an alias
		{`echo push | xargs -I@ sh -c 'git @'`, true, true},
		{`xargs sh -c`, true, false},
		{`xargs bash`, true, false},
		{`xargs -I{} env -S {}`, true, false},
		{`xargs env -S 'git'`, true, false},
		{`xargs -I{} cmd /c {}`, true, false},
		{`xargs -I{} pwsh -c {}`, true, false},
		{`xargs -I{} zsh -c "{}"`, true, false},

		// A literal script is judged as it is.
		{`echo | xargs sh -c 'git push'`, true, true},
		{`echo | xargs -I{} sh -c 'git push {}'`, true, true},
		{`echo | xargs -n1 echo`, false, false},
		{`echo | xargs rm`, false, false},
		{`echo | xargs wc -l`, false, false},
		{`echo | xargs sh -c 'echo "$0"'`, false, false},
		{`echo | xargs -I{} echo {}`, false, false},
		{`echo | xargs -I{} sh -c 'echo hi' {}`, false, false},
		{`echo | xargs -n 1 -P 4 sh -c 'echo "$0"'`, false, false},
	})
}

// env -S takes its string attached, in a cluster of options, or with a long
// name and =.
func TestGoalPathReadsEnvSplitStringSpellings(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`env -S"git push"`, true, true},
		{`env -S 'git push'`, true, true},
		{`env --split-string='git push'`, true, true},
		{`env --split-string 'git push'`, true, true},
		{`env -vS 'git push'`, true, true},
		{`env -iS"git push"`, true, true},
		{`env -uX -S 'git push'`, true, true},
		{`env -vS"git push"`, true, true},
		{`env FOO=1 -S 'git push'`, true, true},
		{`env -S 'git push' origin`, true, true},

		{`env -S"$X"`, true, false},
		{`env -S "$X"`, true, false},
		{`env --split-string="$X"`, true, false},
		{`env -S"git status"`, false, false},
		{`env -vS 'git status'`, false, false},
		{`env --split-string='git status'`, false, false},
		{`env -iS"go build ./..."`, false, false},
	})
}

// `--` ends a wrapper's options: the word after it is the command.
func TestGoalPathOpensWrappersAfterDoubleDash(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`nohup -- git push`, true, true},
		{`time -- git push`, true, true},
		{`timeout 5 -- git push`, true, true},
		{`timeout -- 5 git push`, true, true},
		{`nice -- git push`, true, true},
		{`command -- git push`, true, true},
		{`env -- git push`, true, true},
		{`sudo -- git push`, true, true},
		{`exec -- git push`, true, true},
		{`stdbuf -oL -- git push`, true, true},
		{`builtin -- git push`, true, true},
		{`nohup -- git push && echo done`, true, true},

		{`nohup -- git status`, false, false},
		{`time -- git status`, false, false},
		{`timeout 5 -- git status`, false, false},
		{`stdbuf -oL -- git status`, false, false},
	})
}

// An ssh configuration file can carry ProxyCommand or LocalCommand, like an
// included git config.
func TestGoalPathCountsAnSSHConfigFileAsGitTransport(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`git -c core.sshCommand='ssh -F cfg' fetch`, true, false},
		{`GIT_SSH_COMMAND='ssh -F cfg' git fetch`, true, false},
		{`GIT_SSH_COMMAND='ssh -Fcfg' git fetch`, true, false},
		{`GIT_SSH_COMMAND='ssh -vF cfg' git fetch`, true, false},
		{`GIT_SSH_COMMAND='ssh -o Include=cfg' git fetch`, true, false},
		{`export GIT_SSH_COMMAND='ssh -F cfg'; git fetch`, true, false},
		{`git -c core.sshCommand='ssh -oProxyCommand=x' fetch`, true, true},
		{`GIT_SSH_COMMAND='ssh -oProxyCommand=x' git fetch`, true, true},
		{`git -c core.sshCommand='ssh -i key' fetch`, false, false},
		{`GIT_SSH_COMMAND='ssh -o StrictHostKeyChecking=no' git fetch`, false, false},
	})
}

// The ext:: transport runs a command: allowing it, or naming it in a URL, is
// not shown reversible.
func TestGoalPathCountsTheExtTransport(t *testing.T) {
	runNestedCases(t, []nestedCase{
		{`git -c protocol.ext.allow=always fetch origin`, true, false},
		{`git -c protocol.allow=always fetch origin`, true, false},
		{`git -c protocol.ext.allow=user fetch origin`, true, false},
		{`git -c Protocol.EXT.Allow=always fetch origin`, true, false},
		{`GIT_ALLOW_PROTOCOL=ext git fetch origin`, true, false},
		{`GIT_ALLOW_PROTOCOL=ext:file git fetch origin`, true, false},
		{`GIT_ALLOW_PROTOCOL=file:ext:https git fetch origin`, true, false},
		{`GIT_ALLOW_PROTOCOL=$P git fetch origin`, true, false},
		{`env GIT_ALLOW_PROTOCOL=ext git fetch origin`, true, false},
		{`git config protocol.ext.allow always`, true, false},

		{`git clone ext::sh -c x`, true, true},
		{`git clone 'ext::sh -c "touch x"' dest`, true, true},
		{`git fetch 'ext::sh -c x'`, true, true},
		{`git pull 'ext::sh -c x'`, true, true},
		{`git push 'ext::sh -c x' main`, true, true},
		{`git ls-remote 'ext::sh -c x'`, true, true},
		{`git submodule add 'ext::sh -c x' d`, true, true},

		{`git clone https://x/y`, false, false},
		{`GIT_ALLOW_PROTOCOL=https:ssh git fetch origin`, false, false},
		{`git -c protocol.file.allow=never fetch origin`, false, false},
		{`git -c protocol.ext.allow=never fetch origin`, false, false},
		{`git -c protocol.allow=never fetch origin`, false, false},
		{`git clone file:///x`, false, false},
	})
}
