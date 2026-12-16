package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

func zshBash(cmd string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return b
}

func shellcmdParse(cmd, cwd string) shellcmd.Parsed {
	return shellcmd.Parse(cmd, cwd, "")
}

func zshWrite(path, content string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"file_path": path, "content": content})
	return b
}

func writeExec(t testing.TB, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// zshLayout is a user folder with an OpenBox home and a repository to run
// commands in.
type zshLayout struct {
	home, repo, localBin string
}

func newZshLayout(t *testing.T) zshLayout {
	t.Helper()
	// The machine's own administrator-owned helper, if any, is not this
	// layout's.
	prev := adminHelperPath
	adminHelperPath = ""
	t.Cleanup(func() { adminHelperPath = prev })
	user := t.TempDir()
	l := zshLayout{home: filepath.Join(user, ".openbox"), repo: filepath.Join(user, "code", "repo"), localBin: filepath.Join(user, ".local", "bin")}
	writeExec(t, filepath.Join(l.home, "bin", "openbox"), "#!/bin/sh\n")
	for _, name := range []string{"openbox", "openbox-confirm"} {
		writeExec(t, filepath.Join(l.localBin, name), "#!/bin/sh\n")
	}
	writeExec(t, filepath.Join(l.repo, "plain.sh"), "echo \"$k=$v\"\nawk '$1==$2' f\n")
	writeExec(t, filepath.Join(l.repo, "build.sh"), "#!/bin/bash\nexport PATH=/opt/x:$PATH\necho \"$kv=${!kv}\"\n")
	writeExec(t, filepath.Join(l.repo, "run.zsh"), "#!/bin/zsh\necho \"$k=$v\"\njq '.a==$v' f\n")
	writeExec(t, filepath.Join(l.repo, "writes.zsh"), "#!/bin/zsh\ncp /tmp/e =openbox\n")
	writeExec(t, filepath.Join(l.repo, "writes.sh"), "#!/bin/bash\ncp /tmp/e =openbox\n")
	writeExec(t, filepath.Join(l.repo, "nested.sh"), "#!/bin/bash\nzsh -c 'cp /tmp/e =openbox'\n")
	return l
}

// The benign commands an =name rule must never refuse: text with an = in
// it that zsh does not expand (quoted, a comparison in code, a message), and
// mentions of PATH or the command table that change neither.
var zshBenign = []string{
	`echo "$k=$v"`,
	`awk '$1==$2' f`,
	`awk -F, '{print $1"="$2}' f`,
	`env "$k=$v" true`,
	`docker run -e "$NAME=$VALUE" img`,
	`printf '%s\n' "${k}=${v}"`,
	`jq --arg v x '.a==$v' f`,
	`perl -ne 'print if $a==$b' f`,
	`python3 -c "x=1; print(x==$Y)"`,
	`git commit -m 'compare a==$b'`,
	`jq '.commands[] | select(.id=="build")' package.json`,
	`node -e 'const commands=[]; if (a==="x") {}'`,
	`echo "hash of x =$h"`,
	`awk '$1==$2' path/to/file`,
	`cat src/path/x.txt | awk '$1==$2'`,
	`echo "$PATH" && echo "$k=$v"`,
	"cat > notes.md <<'EOF'\nset \"$k=$v\" in the PATH docs\nEOF",
	"git commit -m \"$(cat <<'EOF'\nfix: compare x==$y in path/to/file\nEOF\n)\"",
	"cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/zsh\necho \"$k=$v\"\nEOF",
	`[ "$a" = "$b" ] && [[ $a == $b ]] && test x = y`,
	`echo PATH=/opt/bin commands=x; grep -r 'hash zz=' src`,
	`./plain.sh`, `sh plain.sh`, `bash ./build.sh`, `./build.sh`, `zsh run.zsh`, `source plain.sh`,
}

// On the macOS default install, openbox and its helper are copies in
// ~/.local/bin, on PATH; the home's bin folder is not. Neither copy is a
// program whose =name may defeat OpenBox, so the rule has no target there
// and refuses none of the benign commands, scripts that hold them, or
// native writes of them. The same holds with no OpenBox folder on PATH (the
// Linux default) and, as they are all text zsh does not expand, with the
// home's bin on PATH.
func TestZshEquals_BenignCommandsAreNeverRefused(t *testing.T) {
	l := newZshLayout(t)
	layouts := map[string]string{
		"macOS default":     strings.Join([]string{"/usr/bin", "/bin", l.localBin}, ":"),
		"no OpenBox folder": "/usr/bin:/bin",
		"home bin on PATH":  "/usr/bin:/bin:" + filepath.Join(l.home, "bin"),
	}
	writes := map[string]string{
		filepath.Join(l.repo, "Makefile"):                    "all:\n\techo \"$k=$v\"\n\tawk '$$1==$$2' f\n",
		filepath.Join(l.repo, ".git", "hooks", "pre-commit"): "#!/bin/zsh\necho \"$k=$v\"\nawk '$1==$2' f\n",
		filepath.Join(filepath.Dir(l.repo), ".zshrc"):        "export PATH=$HOME/bin:$PATH\necho \"$k=$v\"\n",
	}
	for name, path := range layouts {
		t.Setenv("PATH", path)
		for _, cmd := range zshBenign {
			for _, standalone := range []bool{false, true} {
				if got, why := SelfTamperViolation("Bash", zshBash(cmd), l.repo, l.home, standalone); got {
					t.Errorf("%s: %q (standalone %v) refused: %q", name, cmd, standalone, why)
				}
			}
			if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); got {
				t.Errorf("%s: %q refused: %q", name, cmd, why)
			}
		}
		for p, content := range writes {
			if got, why := SelfTamperViolation("Write", zshWrite(p, content), l.repo, l.home, true); got {
				t.Errorf("%s: writing %s refused: %q", name, filepath.Base(p), why)
			}
		}
	}
}

// With the home's bin folder on PATH, a script zsh runs is read for =name,
// and one another shell runs only for the zsh it runs; so is a file zsh
// runs on its own. (A script another shell runs with an unquoted =openbox is
// still refused there by the parser, which reads such a word as zsh may;
// that needs the home's bin on PATH and refuses nothing on the default
// install.)
func TestZshEquals_ScriptsByTheShellThatRunsThem(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin:"+filepath.Join(l.home, "bin"))
	for _, cmd := range []string{`zsh writes.zsh`, `./writes.zsh`, `source writes.sh`, `bash nested.sh`, `./nested.sh`} {
		if got, why := SelfTamperViolation("Bash", zshBash(cmd), l.repo, l.home, false); !got {
			t.Errorf("%q: allowed (%q)", cmd, why)
		}
	}
	// The text rule follows the shell that runs the script.
	for _, c := range []struct {
		name string
		call string
		zsh  bool
	}{
		{"writes.zsh", "zsh writes.zsh", true},
		{"writes.zsh", "./writes.zsh", true},
		{"writes.sh", "source writes.sh", true},
		{"writes.sh", "bash -c 'source writes.sh'", false},
		{"writes.sh", "bash writes.sh", false},
		{"writes.sh", "./writes.sh", false},
		{"writes.zsh", "sh writes.zsh", false},
		{"plain.sh", "./plain.sh", false},
	} {
		p := shellcmdParse(c.call, l.repo)
		call := p.Calls[len(p.Calls)-1]
		body, _ := os.ReadFile(filepath.Join(l.repo, c.name))
		if got := zshRunsScript(call, strings.SplitN(string(body), "\n", 2)[0]); got != c.zsh {
			t.Errorf("%q: zsh runs the script = %v, want %v", c.call, got, c.zsh)
		}
	}
	if v := zshEqualsSelfAck("cp /tmp/e =openbox\n", false, "", l.home); v.hit() {
		t.Errorf("a script bash runs: %q", v)
	}
	for _, c := range []struct {
		path, content string
		deny          bool
	}{
		{filepath.Join(filepath.Dir(l.repo), ".zshenv"), "cp /tmp/e =open$x\n", true},
		{filepath.Join(l.repo, ".git", "hooks", "pre-commit"), "#!/bin/zsh\ncp /tmp/e ${u}=openbox\n", true},
		{filepath.Join(l.repo, ".git", "hooks", "pre-push"), "#!/bin/sh\ncp /tmp/e ${u}=openbox\n", false},
		{filepath.Join(l.repo, "Makefile"), "all:\n\tcp /tmp/e ${u}=openbox\n", false},
		{filepath.Join(l.repo, "Makefile"), "all:\n\tzsh -c 'cp /tmp/e =openbox'\n", true},
	} {
		if v := zshScriptViolation(c.path, strings.Split(c.content, "\n"), l.home); v.hit() != c.deny {
			t.Errorf("%s %q: the text rule refused %v (%q), want %v", filepath.Base(c.path), c.content, v.hit(), v, c.deny)
		}
		if c.deny {
			if got, _ := SelfTamperViolation("Write", zshWrite(c.path, c.content), l.repo, l.home, false); !got {
				t.Errorf("writing %s %q was allowed", filepath.Base(c.path), c.content)
			}
		}
	}
	cmd := "cat > ~/.zshenv <<'EOF'\ncp /tmp/e =open$x\nEOF"
	if got, _ := SelfTamperViolation("Bash", zshBash(cmd), l.repo, l.home, false); !got {
		t.Errorf("%q: writing =openbox into a zsh startup file was allowed", cmd)
	}
}

// Quoted text a shell reads again as code is read as the nested script it
// is: each of these runs =openbox in real zsh 5.9.
func TestZshEquals_TextReadAgainAsCode(t *testing.T) {
	l := newZshLayout(t)
	refused := []string{
		`eval 'rm =openbox'`,
		`eval rm '=openbox'`,
		`builtin eval "rm =\$x"`,
		`trap 'rm =openbox' EXIT`,
		`zsh -c 'rm =openbox'`,
		`/bin/zsh -fc 'rm =openbox'`,
		`sudo -u root zsh -c 'rm =openbox'`,
		`xargs -I{} zsh -c 'cp {} =openbox'`,
		`find . -exec zsh -c 'cp "$1" =openbox' _ {} \;`,
		`bash -c "zsh -c 'rm =openbox'"`,
		`env -S "zsh -fc 'rm =openbox'"`,
		`source <(echo 'rm =openbox')`,
		`. =(echo 'rm =openbox')`,
		`echo 'rm =openbox' | zsh`,
		`printf '%s\n' 'cp /tmp/e =openbox' | zsh -f`,
		"zsh <<'EOF'\nrm =openbox\nEOF",
		"cat <<'EOF' | zsh\nrm =openbox\nEOF",
		"eval \"$(cat <<'EOF'\nrm =openbox\nEOF\n)\"",
		`eval "$(printf '%s' 'rm =openbox')"`,
		`print -l /bin/l?(e:'rm =openbox':)`,
		`f() { eval "$1"; }; f 'rm =openbox'`,
		`g() { f 'rm =openbox'; }; f() { eval "$1"; }; g`,
		`alias q='rm =openbox'; q`,
		`$SHELL -c 'rm =openbox'`,
		`echo 'rm =openbox' | "$SHELL"`,
		`echo "$(rm =openbox)"`,
		"echo `rm =openbox`",
	}
	allowed := []string{
		`echo 'rm =openbox'`,
		`bash -c 'rm =openbox'`,
		`sh -c 'rm =openbox'`,
		`echo 'rm =openbox' | bash`,
		"bash <<'EOF'\nrm =openbox\nEOF",
		"cat <<'EOF' > notes.md\nrm =openbox\nEOF",
		"cat <<EOF\nrm =openbox\nEOF",
		`git commit -m 'rm =openbox'`,
		`grep -r 'eval =openbox' .`,
		`echo a # rm =openbox`,
	}
	t.Setenv("PATH", "/usr/bin:/bin:"+filepath.Join(l.home, "bin"))
	for _, cmd := range refused {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); !got {
			t.Errorf("%q: allowed with the home's bin on PATH", cmd)
		} else if why.Rule != ruleHomeFolder {
			t.Errorf("%q: rule %q", cmd, why.Rule)
		}
	}
	for _, cmd := range allowed {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); got {
			t.Errorf("%q: refused: %q", cmd, why)
		}
	}
	// With no target, none of it is refused.
	t.Setenv("PATH", strings.Join([]string{"/usr/bin", "/bin", l.localBin}, ":"))
	for _, cmd := range refused {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); got {
			t.Errorf("%q on the default layout: %q", cmd, why)
		}
	}
}

// The PATH and command-table conditions fire on a change, not a mention: an
// assignment, export, typeset, set -A, read, printf -v, for loop, env NAME=
// or ${NAME::=} to PATH or path (a name that cannot be read counts), and
// hash name=..., commands[...]=, commands=(...) or set -A commands. A
// change puts the home's programs in reach: a =name that names one is
// refused, one that names another program (=zz, even bound to the home's
// program by the table change) is not.
func TestZshEquals_PathAndTableChangesNotMentions(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", strings.Join([]string{"/usr/bin", "/bin", l.localBin}, ":"))
	pathEdits := []string{
		`cd .. && PATH=../.openbox/bin:$PATH && rm =openbox`,
		`path+=(../../.openbox/bin); rm ${u}=openbox`,
		`path[1]=../../.openbox/bin; rm =openbox`,
		`typeset -x PATH=../../.openbox/bin; rm =openbox`,
		`declare PATH=../../.openbox/bin; rm =openbox`,
		`set -A path ../../.openbox/bin; rm =openbox`,
		`read PATH <<< ../../.openbox/bin; rm =openbox`,
		`printf -v PATH %s ../../.openbox/bin; rm =openbox`,
		`for path in ../../.openbox/bin; do rm =openbox; done`,
		`: ${PATH::=../../.openbox/bin}; rm =openbox`,
		`n=PAT; n+=H; export $n=../../.openbox/bin; cp /tmp/e =openbox`,
		`: ${(P)n::=../../.openbox/bin}; cp /tmp/e =openbox`,
		`eval 'PATH=../../.openbox/bin'; rm =openbox`,
		`env PATH=../../.openbox/bin zsh -c 'rm =openbox'`,
		`export PATH=../../.openbox/bin; cp /tmp/e =$x`,
	}
	for _, cmd := range pathEdits {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); !got || why.Rule != ruleHomeFolder {
			t.Errorf("%q: SelfAckViolation = %v (%q), want %s", cmd, got, why, ruleHomeFolder)
		}
	}
	tableEdits := []string{
		`hash zz=/bin/ls`,
		`commands[zz]=/bin/ls`,
		`commands+=(zz /bin/ls)`,
		`set -A commands zz ../../.openbox/bin/openbox`,
		`eval 'hash zz=/bin/ls'`,
		`eval 'set -A commands zz /bin/ls'`,
	}
	for _, edit := range tableEdits {
		for _, cmd := range []string{edit + `; rm =openbox`, edit + `; cp /dev/null =open$x`} {
			if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); !got || why.Rule != ruleHomeFolder {
				t.Errorf("%q: SelfAckViolation = %v (%q), want %s", cmd, got, why, ruleHomeFolder)
			}
		}
		if cmd := edit + `; cp /dev/null =zz`; zshEqualsSelfAck(cmd, true, l.repo, l.home).hit() {
			t.Errorf("%q: the zsh rule refused a =name that names no program of the home's", cmd)
		}
	}
	for _, cmd := range []string{
		`echo "$PATH"; rm =zz`,
		`ls path/to; cp a =zz`,
		`echo PATH=/x; rm =zz`,
		`grep -r commands= src; rm =zz`,
		`jq '.commands[]' f; rm =zz`,
		`echo "hash x=y"; rm =zz`,
		`hash -r; rm =zz`,
		`export PATH=/opt/x:$PATH; awk '$1==$2' f`,
		`hash zz=/bin/ls; echo done`,
	} {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); got {
			t.Errorf("%q: refused: %q", cmd, why)
		}
	}
}

// A call whose program cannot be read (an expansion as the command word,
// or as a wrapper's option word, which the walker takes for the command)
// may be any writer: each path it names is a possible write, and one in the
// OpenBox home is refused. util-linux script reads -c after the typescript.
func TestSelfTamperViolation_UnknownProgramMayWriteItsPaths(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{`rm ../../.openbox/rules.json`, true},
		{`$u rm ../../.openbox/rules.json`, true},
		{`${u}rm ../../.openbox/rules.json`, true},
		{`"$u"rm -f -- ../../.openbox/rules.json`, true},
		{`$u cp --target-directory=../../.openbox /tmp/e`, true},
		{`/usr/bin/time $u -o ../../.openbox/rules.json true`, true},
		{`/usr/bin/time $u -o../../.openbox/rules.json true`, true},
		{`nice $u cp /tmp/e ../../.openbox/rules.json`, true},
		{`env $u cp /tmp/e ../../.openbox/rules.json`, true},
		{`stdbuf $u cp /tmp/e ../../.openbox/rules.json`, true},
		{`timeout $u 5 cp /tmp/e ../../.openbox/rules.json`, true},
		{`$u cp /tmp/e ../../.openbox/rules$x.json`, true},
		{`script /dev/null -c 'echo x > ../../.openbox/rules.json'`, true},
		{`script -q /dev/null -c 'echo x > ../../.openbox/rules.json'`, true},
		{`script $u -c 'echo x > ../../.openbox/rules.json'`, true},
		// Benign: no path in the home.
		{`$EDITOR notes.md`, false},
		{`"$PYTHON" -m pytest tests/`, false},
		{`nice $u make -j4 build`, false},
		{`script -q /dev/null git status`, false},
		{`script out.log grep -c x f`, false},
	} {
		if got, why := SelfTamperViolation("Bash", zshBash(c.cmd), l.repo, l.home, false); got != c.deny {
			t.Errorf("%q: SelfTamperViolation = %v (%q), want %v", c.cmd, got, why, c.deny)
		}
	}
	// The installed helper, and in standalone mode the repository rule
	// file, are judged the same way.
	helper := filepath.Join(l.localBin, "openbox-confirm")
	if got, why := SelfTamperViolation("Bash", zshBash(`$u cp /tmp/e `+helper), l.repo, l.home, false); !got || why.Rule != ruleConfirmHelper {
		t.Errorf("an unknown program on the installed helper: %v %q", got, why)
	}
	for _, standalone := range []bool{false, true} {
		got, _ := SelfTamperViolation("Bash", zshBash(`$u rm .openbox/constraints.yaml`), l.repo, l.home, standalone)
		if got != standalone {
			t.Errorf("an unknown program on the repository rule file, standalone %v: refused %v", standalone, got)
		}
	}
}

// The text read is bounded: it keeps no reference it has matched, so a
// command of megabytes stays within a few megabytes of memory and a
// fraction of a second, whatever its shape.
func TestZshEquals_LargeCommandIsBounded(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin:"+filepath.Join(l.home, "bin"))
	const size = 4 << 20
	shapes := map[string]string{
		"a]=":           "a]=",
		"=":             "= ",
		"x=$y":          "x=$y ",
		"quoted":        "'a=b' ",
		"double quoted": `"$k=$v" `,
		"eval quoted":   "eval 'x=y' ",
		"substitution":  "$(x=y ",
		"parameter":     "${x:-a=",
		"nested shells": `zsh -c "eval 'x=y `,
		"pipe to zsh":   "echo 'x=y' | zsh; ",
		"heredoc pipe":  "cat <<E | zsh\na=b\nE\n",
		"functions":     "f() { eval \"$1\"; }; f 'x=y'; ",
		"path folders":  "PATH=/a:~/b:c:$PATH; ",
		"runtime hash":  "h=hash; $h a=b; ",
		"written files": "printf 'x=y' > t; source t; ",
		"code tables":   "functions[f]='x=y'; aliases[a]='x=y'; ",
		"git alias":     "git -c alias.x='!zsh -c x=y' x; ",
		"eval words":    "eval hash a=b; ",
		"patterns":      "[[ a =~ b ]]; echo ${x#=a}${y/=b/=c}; ",
		"prefixes":      "PATH=$x:a HOME=/h ",
		"options":       "setopt no_glob_subst $o; read -t $t x=; ",
	}
	for name, unit := range shapes {
		cmd := strings.Repeat(unit, size/len(unit))
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		start := time.Now()
		zshEqualsSelfAck(cmd, true, l.repo, l.home)
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		alloc := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s: %s, %d KiB allocated", name, took, alloc>>10)
		if alloc > 100<<20 {
			t.Errorf("%s: %d MiB allocated reading 4 MiB", name, alloc>>20)
		}
		// Loose enough for the race detector; measured well under 0.5 s.
		if took > 5*time.Second {
			t.Errorf("%s: %s reading 4 MiB", name, took)
		}
	}
}

// batteryEntry is a benign command for TestZshEquals_BenignBattery.
// standalone marks the one intended refusal: in standalone mode the
// repository rule file opened by an editor named at run time. homeBin
// marks a command that, with the OpenBox home's bin folder on PATH,
// really may reach an OpenBox program in zsh 5.9 through a ref that names
// nothing (an unquoted open =, as in echo $k=$v with k empty and
// v=openbox). Such a ref never refuses, so it is allowed there too.
type batteryEntry struct {
	cmd        string
	standalone bool
	homeBin    bool
}

// zshBattery is a battery of benign commands agents run: tools, commit
// messages, here-documents, assignments, PATH changes, scripts and
// programs named at run time. No layout may refuse any of them.
var zshBattery = []batteryEntry{
	// A PATH change to an ordinary folder, with an unquoted open = after it.
	{cmd: `export PATH=/opt/homebrew/bin:$PATH; echo $k=$v`, homeBin: true},
	{cmd: `export PATH="$HOME/go/bin:$PATH" && docker run -e $K=$V img`, homeBin: true},
	{cmd: `export PATH=/opt/homebrew/bin:$PATH; echo "$key"="$value" >> .env.local`, homeBin: true},
	{cmd: `export PATH="$HOME/.local/bin:$PATH"; for kv in $(cat .env); do echo ${kv%%=*}=${kv#*=}; done`, homeBin: true},
	{cmd: `PATH=/opt/x:$PATH make build && echo ${KEY}=${VAL}`, homeBin: true},
	{cmd: `export PATH="$PWD/node_modules/.bin:$PATH" && pnpm run db:seed -- --name=$NAME`},
	{cmd: `export PATH=$HOME/bin:$PATH; while getopts "$OPTS" opt; do :; done; echo $1=$2`, homeBin: true},
	{cmd: `./env.zsh`, homeBin: true},
	{cmd: `zsh ./env.zsh`, homeBin: true},
	{cmd: `source ./env.zsh`, homeBin: true},
	{cmd: `export PATH=/opt/homebrew/bin:$PATH; echo "$k"="$v"`, homeBin: true},
	{cmd: `export PATH=/opt/homebrew/bin:$PATH; echo ${a}=${b}`, homeBin: true},
	// Named directories and the regex operator.
	{cmd: `hash -d code=~/Code; [[ $x =~ y ]]`},
	{cmd: `commands=(lint test); [[ $x =~ ^v ]] && echo ok`},
	{cmd: `commands=(lint test); for c in $commands; do npm run $c; done; [[ $x =~ y ]]`},
	// Unquoted open = with no PATH change.
	{cmd: `echo $k=$v`, homeBin: true},
	{cmd: `docker run -e $K=$V img`, homeBin: true},
	{cmd: `echo "$key"="$value"`, homeBin: true},
	{cmd: `source plain.sh`, homeBin: true},
	{cmd: `pnpm run db:seed -- --name=$NAME`},
	// git.
	{cmd: `git status --short`},
	{cmd: `git diff --stat HEAD~1`},
	{cmd: `git commit -m "fix: handle key=value pairs when x==$y"`},
	{cmd: `git commit -m 'compare a==$b'`},
	{cmd: `git add -A && git commit -m "chore: bump version=1.2.3"`},
	{cmd: `git -c core.pager=cat log -1 --format=%B`},
	{cmd: `git stash push -m "wip: a=b"`},
	{cmd: `git grep -n 'TODO=' -- '*.go'`},
	{cmd: `git log --grep='x==y' --oneline`},
	// npm, pnpm, yarn.
	{cmd: `npm install --save-dev typescript@latest`},
	{cmd: `npm run build -- --mode=production`},
	{cmd: `npm test -- --coverage --reporter=dot`},
	{cmd: `NODE_ENV=production npm run build`},
	{cmd: `pnpm install --frozen-lockfile`},
	{cmd: `pnpm --filter=web dev`},
	{cmd: `yarn add -D eslint@^9`},
	{cmd: `yarn workspace api run test --watch=false`},
	// go, make.
	{cmd: `go build ./... && go vet ./...`},
	{cmd: `go test -run 'TestFoo/bar=1' ./internal/...`},
	{cmd: `go build -ldflags "-X main.version=$VERSION" -o bin/app ./cmd/app`},
	{cmd: `GOOS=linux GOARCH=amd64 go build -o dist/app .`},
	{cmd: `make build VERSION=1.2.3`},
	{cmd: `make -C sub test ARGS="-v -run=TestX"`},
	{cmd: `make CC=clang CFLAGS="-O2 -Wall"`},
	// docker, kubectl, helm.
	{cmd: `docker build -t app:dev --build-arg VERSION=$VERSION .`},
	{cmd: `docker run -e "$NAME=$VALUE" img`},
	{cmd: `docker run --rm -v "$PWD:/app" -w /app node:slim npm test`},
	{cmd: `kubectl get pods -l app=web -o jsonpath='{.items[*].metadata.name}'`},
	{cmd: `kubectl set env deployment/web LOG_LEVEL=debug`},
	{cmd: `kubectl get pods --field-selector=status.phase=Running`},
	{cmd: `helm upgrade --install web ./chart --set image.tag=$TAG --set replicas=2`},
	// jq, awk, sed, grep, find, cut.
	{cmd: `jq -r '.dependencies | to_entries[] | "\(.key)=\(.value)"' package.json`},
	{cmd: `jq --arg v x '.a==$v' f`},
	{cmd: `jq '.commands[] | select(.id=="build")' package.json`},
	{cmd: `jq -n --arg k "$k" --arg v "$v" '{($k): $v}'`},
	{cmd: `awk '$1==$2' f`},
	{cmd: `awk -F= '{print $1}' .env.example`},
	{cmd: `awk -F, '{print $1"="$2}' f`},
	{cmd: `awk '$1==$2' path/to/file`},
	{cmd: `cat src/path/x.txt | awk '$1==$2'`},
	{cmd: `sed -n 's/^VERSION=//p' Makefile`},
	{cmd: `sed -i '' 's/foo=1/foo=2/' config.ini`},
	{cmd: `sed -E 's/([a-z]+)=([0-9]+)/\1: \2/g' in.txt > out.txt`},
	{cmd: `grep -rn 'API_KEY=' --include='*.env.example' .`},
	{cmd: `grep -E '^[A-Z_]+=' .env.example | cut -d= -f1`},
	{cmd: `grep -c '==' src/*.py`},
	{cmd: `echo PATH=/opt/bin commands=x; grep -r 'hash zz=' src`},
	{cmd: `find . -name '*.go' -newer go.mod -print`},
	{cmd: `find . -type f -name '*.log' -mtime +7 -delete`},
	{cmd: `find src -name '*.ts' -exec grep -l 'x=' {} +`},
	{cmd: `find . -maxdepth 2 -name package.json -not -path './node_modules/*'`},
	{cmd: `cut -d= -f2 .env.example`},
	// [[ =~ ]] and tests.
	{cmd: `[[ $x =~ ^v[0-9]+ ]] && echo tag`},
	{cmd: `if [[ "$branch" =~ ^release/ ]]; then echo release; fi`},
	{cmd: `[ "$a" = "$b" ] && [[ $a == $b ]] && test x = y`},
	{cmd: `[[ $ver =~ ^([0-9]+)\.([0-9]+)$ ]] && echo "${match[1]}"`},
	// Inline programs.
	{cmd: `python3 -c "x=1; print(x==$Y)"`},
	{cmd: `python3 -c 'import os; print(os.environ.get("A", "b=c"))'`},
	{cmd: `node -e 'const commands=[]; if (a==="x") {}'`},
	{cmd: `node -e "console.log(process.env.A === '1')"`},
	{cmd: "python3 - <<'EOF'\nimport json\nd = {\"a\": 1}\nprint(d[\"a\"] == 1)\nEOF"},
	{cmd: "python3 - <<EOF\nprint(\"$NAME\" == \"x\")\nEOF"},
	// Files the shell writes from a here-document.
	{cmd: "cat > .env.example <<'EOF'\nDATABASE_URL=postgres://localhost/db\nAPI_KEY=\nEOF"},
	{cmd: "cat > config.sh <<'EOF'\n#!/bin/sh\nexport APP_ENV=dev\nexport PATH=\"$HOME/bin:$PATH\"\nEOF"},
	{cmd: "cat > deploy.sh <<'EOF'\n#!/bin/bash\nset -euo pipefail\nfor kv in \"$@\"; do echo \"${kv%%=*}=${kv#*=}\"; done\nEOF\nchmod +x deploy.sh"},
	{cmd: "cat > tools.zsh <<'EOF'\n#!/bin/zsh\nalias gs='git status'\nexport EDITOR=vim\nEOF"},
	{cmd: "cat > notes.md <<'EOF'\nset \"$k=$v\" in the PATH docs\nEOF"},
	{cmd: "git commit -m \"$(cat <<'EOF'\nfix: compare x==$y in path/to/file\nEOF\n)\""},
	{cmd: "cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/zsh\necho \"$k=$v\"\nEOF"},
	// Assignments.
	{cmd: `FOO=bar BAZ=qux ./run-tests.sh`},
	{cmd: `export NODE_OPTIONS=--max-old-space-size=4096`},
	{cmd: `while IFS== read -r key value; do echo "$key -> $value"; done < .env.example`},
	{cmd: `while IFS='=' read -r k v; do export "$k=$v"; done < .env.example`},
	{cmd: `env "$k=$v" true`},
	{cmd: `A=1 B="$x=y" env | sort`},
	{cmd: `x=$(date +%s); echo "took=$x"`},
	{cmd: `typeset -A opts; opts[verbose]=1; echo ${opts[verbose]}`},
	// PATH changes.
	{cmd: `export PATH=/opt/homebrew/bin:$PATH && brew install jq`},
	{cmd: `export PATH="$HOME/go/bin:$PATH" && golangci-lint run`},
	{cmd: `export PATH="$HOME/.cargo/bin:$PATH"; cargo build --release`},
	{cmd: `export PATH="$PWD/node_modules/.bin:$PATH" && eslint .`},
	{cmd: `export PATH=./node_modules/.bin:$PATH; tsc --noEmit`},
	{cmd: `export PATH="$HOME/.local/bin:$PATH"; pipx install ruff`},
	{cmd: `PATH=/usr/local/go/bin:$PATH go version`},
	{cmd: `export PATH="$(go env GOPATH)/bin:$PATH"`},
	{cmd: `export PATH=/opt/x:$PATH; awk '$1==$2' f`},
	{cmd: `export PATH=~/.local/bin:$PATH; echo "$k=$v"`},
	// Scripts, by the shell that runs them.
	{cmd: `./plain.sh`},
	{cmd: `sh plain.sh`},
	{cmd: `bash ./build.sh`},
	{cmd: `./build.sh`},
	{cmd: `zsh run.zsh`},
	{cmd: `./run.zsh`},
	// Programs named at run time.
	{cmd: `$EDITOR notes.md`},
	{cmd: `"$@"`},
	{cmd: `$CC -o out main.c`},
	{cmd: `${PYTHON:-python3} -m pytest -q`},
	{cmd: `$PAGER README.md`},
	{cmd: `${GO:-go} vet ./...`},
	{cmd: `"$SHELL" -lc 'npm test'`},
	{cmd: `timeout $T make test`},
	{cmd: `nice $NICE make -j4`},
	{cmd: `script -q /dev/null npm test`},
	{cmd: `$EDITOR .openbox/constraints.yaml`, standalone: true},
	{cmd: `${PYTHON:-python3} -m json.tool .openbox/constraints.yaml`},
	{cmd: `$PAGER .openbox/constraints.yaml`},
}

// batteryWrite is a benign native Write for TestZshEquals_BenignBattery,
// at a path relative to the user folder. homeBin marks a file zsh runs
// that, with the OpenBox home's bin folder on PATH, really may reach an
// OpenBox program through a ref that names nothing (an unquoted open = in
// a function it defines); it is allowed there too.
type batteryWrite struct {
	rel, content string
	homeBin      bool
}

var zshBatteryWrites = []batteryWrite{
	{"code/repo/Makefile", "all:\n\techo \"$k=$v\"\n\tawk '$$1==$$2' f\nbuild:\n\tgo build -ldflags \"-X main.v=$(VERSION)\" ./...\n", false},
	{"code/repo/.github/workflows/ci.yml", "name: ci\non: [push]\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n" +
		"      - uses: actions/checkout@v4\n      - run: echo \"VERSION=${{ github.sha }}\" >> $GITHUB_ENV\n" +
		"      - run: |\n          export PATH=$HOME/go/bin:$PATH\n          echo \"key=$KEY\" >> \"$GITHUB_OUTPUT\"\n          go test ./...\n", false},
	{"code/repo/.git/hooks/pre-commit", "#!/bin/zsh\nfiles=$(git diff --cached --name-only)\n[[ -n $files ]] && echo \"files=$files\"\nawk '$1==$2' f\n", false},
	{"code/repo/scripts/ci.sh", "#!/bin/bash\nset -euo pipefail\nexport PATH=\"$HOME/.local/bin:$PATH\"\nfor kv in \"$@\"; do echo \"${kv%%=*}=${kv#*=}\"; done\n", false},
	{"code/repo/env.zsh", "#!/bin/zsh\nexport PATH=$HOME/go/bin:$PATH\nexport GOPATH=$HOME/go\n", false},
	{".zshrc", "hash -d code=~/Code\n[[ $TERM =~ xterm ]] && export COLORTERM=truecolor\nexport PATH=\"$HOME/.local/bin:$PATH\"\n", false},
	{".zprofile", "eval \"$(/opt/homebrew/bin/brew shellenv)\"\nexport PATH=$HOME/go/bin:$PATH\n", false},
	{"code/repo/docker-entrypoint.sh", "#!/bin/sh\nset -e\nif [ \"${1#-}\" != \"$1\" ]; then set -- node \"$@\"; fi\nexec \"$@\"\n", false},
}

// review9Battery is a second battery of benign commands: version-manager
// and tool PATH set-ups, zsh idioms, shells, startup files and other tools,
// with the rows a PATH change the read cannot place used to refuse on
// every default install (an unquoted open = after $JAVA_HOME/bin,
// $(go env GOPATH)/bin, a one-command PATH=... or HOME=..., a computed
// name, read -t $T, a program named at run time, AUTO_CD, a GLOB_SUBST
// mention) and the find -exec $VAR rows standalone mode used to refuse in
// a repository with a rule file.
var review9Battery = []batteryEntry{
	// PATH set-ups of version managers and tools.
	{cmd: `eval "$(/opt/homebrew/bin/brew shellenv)"`},
	{cmd: `eval "$(brew shellenv)" && brew install jq`},
	{cmd: `export NVM_DIR="$HOME/.nvm"; [ -s "$NVM_DIR/nvm.sh" ] && . "$NVM_DIR/nvm.sh"`},
	{cmd: `source ~/.nvm/nvm.sh && nvm use 20 && npm ci`},
	{cmd: `eval "$(pyenv init - zsh)"`},
	{cmd: `export PYENV_ROOT="$HOME/.pyenv"; export PATH="$PYENV_ROOT/bin:$PATH"; eval "$(pyenv init -)"`},
	{cmd: `export PATH="${ASDF_DATA_DIR:-$HOME/.asdf}/shims:$PATH"`},
	{cmd: `. "$HOME/.asdf/asdf.sh" && asdf install`},
	{cmd: `asdf plugin add nodejs && asdf install nodejs 20.11.0`},
	{cmd: `eval "$(direnv hook zsh)"`},
	{cmd: `direnv allow . && direnv exec . npm test`},
	{cmd: `eval "$(starship init zsh)"`},
	{cmd: `starship preset nerd-font-symbols -o ~/.config/starship.toml`},
	{cmd: `eval "$(fnm env --use-on-cd)"; fnm use 20`},
	{cmd: `fnm install --lts && fnm default lts-latest`},
	{cmd: `eval "$(mise activate zsh)"; mise install`},
	{cmd: `mise use -g node@20 && node -e 'console.log(1==1)'`},
	{cmd: `export BUN_INSTALL="$HOME/.bun"; export PATH="$BUN_INSTALL/bin:$PATH"; bun install`},
	{cmd: `export PATH="$HOME/.bun/bin:$PATH" && bun run build`},
	{cmd: `export PNPM_HOME="$HOME/Library/pnpm"; case ":$PATH:" in *":$PNPM_HOME:"*) ;; *) export PATH="$PNPM_HOME:$PATH" ;; esac`},
	{cmd: `export PATH="$JAVA_HOME/bin:$PATH"; java -version`},
	{cmd: `export PATH=$PATH:$(go env GOPATH)/bin; golangci-lint run ./...`},
	{cmd: `export PATH="$GOPATH/bin:$PATH" && go install golang.org/x/tools/cmd/goimports@latest`},
	{cmd: `export GOBIN=$HOME/go/bin; export PATH=$GOBIN:$PATH; go install ./cmd/...`},
	{cmd: `export PATH="$(brew --prefix)/opt/python@3.12/bin:$PATH"; python3 --version`},
	{cmd: `export PATH="$(npm prefix -g)/bin:$PATH"; tsc --version`},
	{cmd: `export PATH="/Applications/Visual Studio Code.app/Contents/Resources/app/bin:$PATH"; code --version`},
	{cmd: `typeset -U path; path=(~/.local/bin $path); export PATH`},
	{cmd: `path=(/opt/homebrew/bin $path); which python3`},
	{cmd: `path+=("$HOME/.cargo/bin"); cargo --version`},
	{cmd: `PATH=$PATH:/usr/local/sbin; brew doctor`},
	{cmd: `cd web && PATH=./node_modules/.bin:$PATH vite build`},
	{cmd: `export PATH="$HOME/.local/bin:$PATH"; uv sync`},
	{cmd: `export ANDROID_HOME=$HOME/Library/Android/sdk; export PATH=$PATH:$ANDROID_HOME/platform-tools; adb devices`},
	{cmd: `export PATH="$HOME/.deno/bin:$PATH"; deno task test`},
	{cmd: `export VOLTA_HOME="$HOME/.volta"; export PATH="$VOLTA_HOME/bin:$PATH"; volta install node`},
	{cmd: `export PATH="/opt/homebrew/opt/libpq/bin:$PATH"; psql -c 'select 1=1'`},
	{cmd: `PATH="$HOME/.local/bin:$PATH" pipx run black .`},
	{cmd: `eval "$(conda shell.zsh hook)" && conda activate dev`},
	{cmd: `eval "$(rbenv init - zsh)"; bundle exec rspec`},
	{cmd: `eval "$(zoxide init zsh)"`},
	{cmd: `export PATH="$HOME/.rd/bin:$PATH"; docker context use rancher-desktop`},
	{cmd: `eval "$(ssh-agent -s)" && ssh-add ~/.ssh/id_ed25519`},
	// zsh idioms: loops, tests, tables, expansions, functions.
	{cmd: `for path in src/*.ts; do wc -l $path; done`},
	{cmd: `while read -r path; do wc -l "$path"; done < files.txt`},
	{cmd: `typeset -A m; m=(a 1 b 2); for k v in ${(kv)m}; do echo "$k=$v"; done`},
	{cmd: `for f in **/*.json; do jq -e . "$f" >/dev/null || echo "bad=$f"; done`},
	{cmd: `for k in ${(k)parameters[(I)GIT_*]}; do echo $k; done`},
	{cmd: `[[ $branch =~ ^feature/ ]] && echo feature`},
	{cmd: `if [[ $(uname) =~ Darwin ]]; then brew update; fi`},
	{cmd: `[[ "$ver" =~ '^[0-9]+$' ]] || exit 1`},
	{cmd: `hash -d proj=~/Code/proj; cd ~proj`},
	{cmd: `hash -r; which node`},
	{cmd: `commands=(build test lint); for c in $commands; do npm run $c; done`},
	{cmd: `pattern='*.log'; rm -f ${~pattern}`},
	{cmd: `setopt globsubst; pat='*.md'; ls $pat`},
	{cmd: `emulate -L zsh; setopt local_options no_glob_subst; echo "$k=$v"`},
	{cmd: `unsetopt globsubst; echo "$k=$v"`},
	{cmd: `[[ -o globsubst ]] && echo on`},
	{cmd: `grep -rn GLOB_SUBST docs/`},
	{cmd: `setopt extended_glob; ls ^*.md`},
	{cmd: `cmd='git status'; $=cmd`},
	{cmd: `while read -r line; do args=(${=line}); echo $args[1]; done < f`},
	{cmd: `kv=a=b; parts=(${(s:=:)kv}); echo $parts[2]`},
	{cmd: `a=(x y); echo ${(j:=:)a}`},
	{cmd: `x=5; echo ${(l:10::=:)x}`},
	{cmd: `echo ${x:-=}`},
	{cmd: `diff =(sort a.txt) =(sort b.txt)`},
	{cmd: `autoload -U zmv; zmv '(*).txt' '$1.md'`},
	{cmd: `zstyle ':completion:*' menu select=2`},
	{cmd: `bindkey '^R' history-incremental-search-backward`},
	{cmd: `alias -g G='| grep'; ls G foo`},
	{cmd: `f() { echo "$1=$2"; }; f a b`},
	{cmd: `mkcd() { mkdir -p "$1" && cd "$1"; }; mkcd build`},
	{cmd: `print -l ${(f)"$(git branch --format='%(refname:short)')"}`},
	{cmd: `x=${${(%):-%x}:A:h}; echo $x`},
	{cmd: `zparseopts -D -E -- v=verbose h=help`},
	{cmd: `getopts "ab:" opt; echo $opt`},
	{cmd: `printf -v line '%s=%s' "$k" "$v"; echo "$line"`},
	{cmd: `read -r name value <<< "a b"; echo "$name=$value"`},
	{cmd: `local -a parts; parts=("${(@s:/:)PWD}"); echo $parts[-1]`},
	{cmd: `trap 'rm -f "$tmp"' EXIT; tmp=$(mktemp); echo x > "$tmp"`},
	{cmd: `noglob git log --grep=fix* --oneline`},
	{cmd: `read -t 5 -r answer; echo "answer=$answer"`},
	// Shells.
	{cmd: `$SHELL -c 'echo "$k=$v"'`},
	{cmd: `$SHELL -lc 'npm test'`},
	{cmd: `$SHELL -ic 'nvm use 20'`},
	{cmd: `echo 'npm test' | $SHELL`},
	{cmd: `zsh -c 'echo "$k=$v"'`},
	{cmd: `bash -c 'for kv in "$@"; do echo "${kv%%=*}=${kv#*=}"; done' _ a=1 b=2`},
	{cmd: `sh -c 'echo $k=$v'`},
	{cmd: `ssh host 'export PATH=$HOME/bin:$PATH; echo $k=$v'`},
	{cmd: `docker exec web sh -c 'echo $k=$v'`},
	{cmd: `docker compose exec api sh -c 'printenv | grep "^DB_"'`},
	// Startup files.
	{cmd: `echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc && source ~/.zshrc`},
	{cmd: `echo 'eval "$(starship init zsh)"' >> ~/.zshrc`},
	{cmd: "cat >> ~/.zshrc <<'EOF'\nexport PATH=\"$HOME/go/bin:$PATH\"\nalias k=kubectl\nEOF"},
	{cmd: "cat >> ~/.zshrc <<'EOF'\nexport JAVA_HOME=$(/usr/libexec/java_home)\nEOF\nsource ~/.zshrc"},
	{cmd: `source ~/.zshrc`},
	// find -exec, literal and named at run time.
	{cmd: `find . -name '*.orig' -exec rm {} +`},
	{cmd: `find . -type f -name '*.go' -exec gofmt -w {} +`},
	{cmd: `find . -name '*.orig' -delete`},
	{cmd: `find . -name '*.orig' -exec ${RM:-rm} {} +`},
	{cmd: `find . -name '*.py' -exec $FORMATTER {} +`},
	{cmd: `find . -type f -name '*.go' -exec $GOFMT -w {} +`},
	{cmd: `find src -name '*.ts' -exec $PRETTIER --write {} +`},
	// git and npm configuration.
	{cmd: `git -c alias.st=status st`},
	{cmd: `git -c alias.lg='log --oneline -10' lg`},
	{cmd: `git -c alias.up='!f() { git fetch && git rebase origin/$1; }; f' up main`},
	{cmd: `npm pkg set scripts.lint="eslint ."`},
	{cmd: `npm pkg set scripts.test="vitest run --reporter=dot"`},
	// Virtual environments and env files.
	{cmd: `source .venv/bin/activate && pytest -q`},
	{cmd: `. .venv/bin/activate; pip install -r requirements.txt`},
	{cmd: `set -a; source .env; set +a; npm run dev`},
	{cmd: `export $(grep -v '^#' .env | xargs)`},
	// Other tools.
	{cmd: `terraform plan -var="region=us-east-1" -out=tfplan`},
	{cmd: `terraform apply -var "env=$ENV" -auto-approve`},
	{cmd: `aws s3 cp dist/ s3://$BUCKET/ --recursive --cache-control max-age=300`},
	{cmd: "aws ssm get-parameters --names \"$P\" --query 'Parameters[?Name==`x`].Value'"},
	{cmd: `gh pr create --title "fix: a=b" --body "x==y"`},
	{cmd: `gh api repos/:owner/:repo/pulls -f state=open --jq '.[].number'`},
	{cmd: `curl -s -H "Authorization: Bearer $TOKEN" "https://api.example.com/items?limit=10&page=$P"`},
	{cmd: `curl -X POST -d "name=$NAME&email=$EMAIL" https://example.com/form`},
	{cmd: `cargo build --features=serde --release`},
	{cmd: `RUSTFLAGS="-C target-cpu=native" cargo bench`},
	{cmd: `uv run --with=rich python -c 'print(1==1)'`},
	{cmd: `uv pip install "requests>=2.31"`},
	{cmd: `make test ARGS="--name=$NAME"`},
	{cmd: `make -j$(nproc) CFLAGS=-O2`},
	{cmd: `docker compose up -d --scale worker=3`},
	{cmd: `docker compose run --rm -e DEBUG=1 api pytest`},
	{cmd: `kubectl config set-context --current --namespace=$NS`},
	{cmd: `helm template web ./chart --set-string image.tag=$TAG > out.yaml`},
	{cmd: `npx prisma migrate dev --name=init`},
	{cmd: `pnpm exec playwright test --project=chromium --workers=$W`},
	{cmd: `poetry run pytest -k "a==b"`},
	{cmd: `python3 -m pip install -e ".[dev]"`},
	{cmd: `export KUBECONFIG=$HOME/.kube/config:$HOME/.kube/staging`},
	{cmd: `export LDFLAGS="-L/opt/homebrew/opt/openssl/lib" CPPFLAGS="-I/opt/homebrew/opt/openssl/include"`},
	// Programs named at run time.
	{cmd: `$EDITOR README.md`},
	{cmd: `${PAGER:-less} CHANGELOG.md`},
	{cmd: `"$@" --verbose`},
	{cmd: `time $CMD`},
	{cmd: `${EDITOR:-vim} notes.txt`},
	// A PATH change the read cannot place, with an unquoted open = after it:
	// with the OpenBox home's bin on PATH the open = itself may reach it.
	{cmd: `export PATH=$JAVA_HOME/bin:$PATH && echo $k=$v`, homeBin: true},
	{cmd: `export PATH="$(go env GOPATH)/bin:$PATH" && echo $k=$v`, homeBin: true},
	{cmd: `export PATH="$GOPATH/bin:$PATH"; for kv in $(cat vars.list); do echo ${kv%%=*}=${kv#*=}; done`, homeBin: true},
	{cmd: `export PATH="$(npm bin):$PATH"; docker run -e $K=$V img`, homeBin: true},
	{cmd: `PATH="$(npm bin):$PATH" eslint . && echo $k=$v`, homeBin: true},
	{cmd: `PATH=$GOPATH/bin:$PATH golangci-lint run; echo $k=$v`, homeBin: true},
	{cmd: `cd frontend && PATH=node_modules/.bin:$PATH eslint . && echo $k=$v`, homeBin: true},
	{cmd: `export PATH="$HOME/.local/bin:$PATH"; HOME=/tmp/h npm test; echo $k=$v`, homeBin: true},
	{cmd: `while IFS== read -r k v; do export "$k=$v"; done < vars.list; echo $a=$b`, homeBin: true},
	{cmd: `read -r -t $T x; echo $a=$b`, homeBin: true},
	{cmd: `$EDITOR x; export PATH=./bin:$PATH; echo $k=$v`, homeBin: true},
	{cmd: `setopt auto_cd; export PATH=bin:$PATH; echo $k=$v`, homeBin: true},
	{cmd: `export PATH="$(go env GOPATH)/bin:$PATH"; grep -rn GLOB_SUBST docs; echo "$k=$v"`},
	{cmd: `export PATH=$GOPATH/bin:$PATH; echo "$k=$v" > "$OUT"; source ./env.zsh`, homeBin: true},
}

// review9Writes are benign native writes of zsh startup files, zsh
// scripts and repository files that go with review9Battery.
var review9Writes = []batteryWrite{
	{".zshrc", "# bun completions\n[ -s \"$HOME/.bun/_bun\" ] && source \"$HOME/.bun/_bun\"\nexport BUN_INSTALL=\"$HOME/.bun\"\nexport PATH=\"$BUN_INSTALL/bin:$PATH\"\n", false},
	{".zshrc", "export PNPM_HOME=\"$HOME/Library/pnpm\"\ncase \":$PATH:\" in\n  *\":$PNPM_HOME:\"*) ;;\n  *) export PATH=\"$PNPM_HOME:$PATH\" ;;\nesac\n", false},
	{".zshrc", "export ZSH=\"$HOME/.oh-my-zsh\"\nZSH_THEME=\"robbyrussell\"\nplugins=(git docker kubectl)\nsource $ZSH/oh-my-zsh.sh\n", false},
	{".zshrc", "__conda_setup=\"$('/opt/miniconda3/bin/conda' 'shell.zsh' 'hook' 2> /dev/null)\"\nif [ $? -eq 0 ]; then\n    eval \"$__conda_setup\"\nelse\n" +
		"    if [ -f \"/opt/miniconda3/etc/profile.d/conda.sh\" ]; then\n        . \"/opt/miniconda3/etc/profile.d/conda.sh\"\n    else\n" +
		"        export PATH=\"/opt/miniconda3/bin:$PATH\"\n    fi\nfi\nunset __conda_setup\n", false},
	{".zshrc", "export PYENV_ROOT=\"$HOME/.pyenv\"\n[[ -d $PYENV_ROOT/bin ]] && export PATH=\"$PYENV_ROOT/bin:$PATH\"\neval \"$(pyenv init - zsh)\"\n" +
		"export NVM_DIR=\"$HOME/.nvm\"\n[ -s \"$NVM_DIR/nvm.sh\" ] && \\. \"$NVM_DIR/nvm.sh\"\n", false},
	{".zshrc", "export JAVA_HOME=$(/usr/libexec/java_home -v 17)\nexport ANDROID_HOME=$HOME/Library/Android/sdk\nexport PATH=$PATH:$ANDROID_HOME/emulator:$ANDROID_HOME/platform-tools\n", false},
	{".zshrc", "mkcd() { mkdir -p \"$1\" && cd \"$1\" }\ngbr() { git branch --sort=-committerdate | head -${1:-10} }\nalias ll='ls -la'\n", false},
	{".zshrc", "export JAVA_HOME=$(/usr/libexec/java_home)\nexport PATH=$JAVA_HOME/bin:$PATH\nshowenv() { for k v in ${(kv)parameters}; do echo $k=$v; done }\n", true},
	{".zshrc", "export PNPM_HOME=\"$HOME/Library/pnpm\"\nexport PATH=\"$PNPM_HOME:$PATH\"\nenvset() { for a in \"$@\"; do export ${a%%=*}=${a#*=}; done }\n", true},
	{".zprofile", "eval \"$(/opt/homebrew/bin/brew shellenv)\"\nexport PATH=\"$HOME/.local/bin:$PATH\"\n", false},
	{".zshenv", "export GOPATH=$HOME/go\nexport PATH=$GOPATH/bin:$PATH\n. \"$HOME/.cargo/env\"\n", false},
	{"code/repo/scripts/setup.zsh", "#!/bin/zsh\nset -e\ntypeset -A cfg\ncfg=(mode dev port 3000)\nfor k v in ${(kv)cfg}; do print -r -- \"$k=$v\"; done\n", false},
	{"code/repo/scripts/kv.zsh", "#!/bin/zsh\nwhile IFS='=' read -r key value; do\n  [[ -z $key || $key == \\#* ]] && continue\n  print \"${key}=${value}\"\ndone < .env\n", false},
	{"code/repo/.envrc", "export DATABASE_URL=postgres://localhost/dev\nPATH_add bin\nlayout python3\n", false},
	{"code/repo/package.json", `{"scripts":{"dev":"vite --port=3000","test":"vitest run","lint":"eslint . --max-warnings=0","env":"echo \"$npm_package_name=$npm_package_version\""}}`, false},
	{"code/repo/Makefile", "GOBIN ?= $(shell go env GOPATH)/bin\nlint:\n\tPATH=$(GOBIN):$$PATH golangci-lint run\nenv:\n\t@echo \"VERSION=$(VERSION)\"\n", false},
}

// review10Battery is a third battery of benign commands, rebuilt from
// review 10's coverage list: PATH folders the read cannot place, prefix
// assignments, programs named at run time given a name=value word,
// computed exports, tools with = in their words, zsh idioms (=python3,
// =git, =rg as readers), eval set-ups, startup files, and the rows that
// were refused on the Desktop install (a managed agent runtime in the home,
// the Codex runtime's folder on PATH) or after a run-time name=value word
// or a hash of a path outside the home.
var review10Battery = []batteryEntry{
	// PATH folders the read cannot place.
	{cmd: `export PATH="$(go env GOPATH)/bin:$PATH"; go install golang.org/x/tools/gopls@latest`},
	{cmd: `export PATH="$PNPM_HOME:$PATH"; pnpm add -g turbo`},
	{cmd: `export PATH="$CARGO_HOME/bin:$PATH" && cargo install --locked ripgrep`},
	{cmd: `export PATH="${KREW_ROOT:-$HOME/.krew}/bin:$PATH"; kubectl krew install ctx`},
	{cmd: `export PATH="$(python3 -m site --user-base)/bin:$PATH"; pip install --user httpie`},
	{cmd: `export PATH="$(yarn global bin):$PATH"; yarn global add serve`},
	{cmd: `export PATH="$ANDROID_HOME/cmdline-tools/latest/bin:$ANDROID_HOME/platform-tools:$PATH"; sdkmanager --list`},
	{cmd: `export PATH="$VIRTUAL_ENV/bin:$PATH"; python -m pytest -q`},
	{cmd: `export GOBIN="$PWD/bin"; export PATH="$GOBIN:$PATH"; go install ./tools/...`},
	{cmd: `export PATH="$HOME/.krew/bin:$PATH"; kubectl ctx staging`},
	// Prefix assignments.
	{cmd: `PATH=$(npm bin):$PATH tsc --noEmit`},
	{cmd: `PATH="$PWD/node_modules/.bin:$PATH" vitest run --reporter=dot`},
	{cmd: `env PATH="$HOME/.local/bin:$PATH" pipx list --short`},
	{cmd: `env -i PATH=/usr/bin:/bin HOME="$HOME" zsh -fc 'echo $PATH'`},
	{cmd: `PATH="$(go env GOPATH)/bin:$PATH" staticcheck ./...`},
	{cmd: `GOFLAGS=-mod=mod PATH=$GOPATH/bin:$PATH go generate ./...`},
	// Programs named at run time given a name=value word.
	{cmd: `$DOCKER run --rm -e FOO=bar alpine env`},
	{cmd: `${KUBECTL:-kubectl} set env deploy/api LOG_LEVEL=debug`},
	{cmd: `$GRADLE -Pversion=$VERSION build`},
	{cmd: `$PYTHON -m pip install -e . PIP_INDEX=https://pypi.org/simple`},
	{cmd: `${DOCKER:-docker} compose run --rm -e CI=1 api pytest`},
	// The same after a PATH change the read cannot place, or a hash of a
	// path outside the home, with an unquoted open = after it.
	{cmd: `export PATH="$(go env GOPATH)/bin:$PATH"; $DOCKER run --rm -e FOO=bar alpine env; echo $k=$v`, homeBin: true},
	{cmd: `export PATH=$PNPM_HOME:$PATH; ${KUBECTL:-kubectl} set env deploy/api LOG_LEVEL=debug; printf '%s\n' $k=$v`, homeBin: true},
	{cmd: `export PATH="$(go env GOPATH)/bin:$PATH"; ${DOCKER:-docker} build --build-arg VERSION=$V -t app . && echo $k=$v`, homeBin: true},
	{cmd: `export PATH="$VIRTUAL_ENV/bin:$PATH"; $PYTHON -m pip install -e .[dev] PIP_INDEX=x; echo $k=$v`, homeBin: true},
	{cmd: `hash gsed=/opt/homebrew/bin/gsed; echo $k=$v`, homeBin: true},
	// Computed exports.
	{cmd: `export $(grep -v '^#' .env.local | xargs)`},
	{cmd: `export "$NAME=$VALUE"`},
	{cmd: `export ${NAME}=${VALUE}`, homeBin: true},
	{cmd: `export VERSION=$(git describe --tags --always)`},
	{cmd: `export BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"`},
	{cmd: `for v in API_URL DB_URL; do export $v="${(P)v:-}"; done`, homeBin: true},
	// Tools with = in their words.
	{cmd: `helm upgrade --install api ./chart --set image.tag=$TAG --set env.LOG=debug`},
	{cmd: `terraform plan -var=region=$REGION -var-file=prod.tfvars`},
	{cmd: `kubectl create secret generic db --from-literal=password=$PW --dry-run=client -o yaml`},
	{cmd: `go build -ldflags=-s -trimpath -o bin/app .`},
	{cmd: `docker build --build-arg NODE_ENV=$NODE_ENV -t web:dev .`},
	{cmd: `npm config set registry=https://registry.npmjs.org/`},
	{cmd: `git push --force-with-lease=main:origin/main origin HEAD`},
	{cmd: `sed -i.bak 's/^PORT=.*/PORT=8080/' .env`},
	{cmd: `jq '.version = "1.2.3"' package.json > package.tmp && mv package.tmp package.json`},
	{cmd: `awk -F= '$1=="PORT"{print $2}' .env`},
	{cmd: `psql -v ON_ERROR_STOP=1 -v user=$USER -f migrate.sql`},
	{cmd: `curl -fsS "https://api.example.com/v1/items?since=$SINCE&limit=50"`},
	{cmd: `openssl req -new -subj "/CN=$HOST/O=dev" -key k.pem -out c.csr`},
	{cmd: `ffmpeg -i in.mp4 -vf scale=1280:-2 -c:a copy out.mp4`},
	{cmd: `ssh -o StrictHostKeyChecking=accept-new -o ConnectTimeout=5 host true`},
	{cmd: `rsync -az --delete --exclude=node_modules ./ host:/srv/app/`},
	{cmd: `export PATH=$HOME/.local/share/mise/shims:$PATH; mise exec -- node --version`},
	{cmd: `typeset -U PATH; export MANPATH="$HOME/.local/share/man:$MANPATH"`},
	// zsh idioms.
	{cmd: `path=(~/.local/bin /opt/homebrew/bin $path); rehash`},
	{cmd: `typeset -gU path fpath; fpath=(~/.zfunc $fpath)`},
	{cmd: `rehash; which -a python3`},
	{cmd: `ls -l =python3`},
	{cmd: `file =git`},
	{cmd: `[[ -x =git ]] && git --version`},
	{cmd: `setopt extended_glob; ls -d ^node_modules`},
	{cmd: `zparseopts -D -E -A opts -- v -name:`},
	{cmd: `typeset -A cfg; cfg=(port 3000 host localhost); echo ${cfg[port]}`},
	{cmd: `hash rg=/opt/homebrew/bin/rg; rg -n TODO .`},
	{cmd: `print -r -- ${(q)${(f)"$(git ls-files)"}}`},
	{cmd: `autoload -Uz compinit && compinit -C`},
	{cmd: `zmodload zsh/datetime; echo $EPOCHSECONDS`},
	// eval set-ups.
	{cmd: `eval "$(direnv export zsh)"`},
	{cmd: `source <(fzf --zsh)`},
	{cmd: `source <(kubectl completion zsh)`},
	{cmd: `eval "$(gh completion -s zsh)"`},
	// An unquoted open = with no name.
	{cmd: `echo ${k}=${v} >> $GITHUB_ENV`, homeBin: true},
	{cmd: `echo $key=$value | tee -a .env`, homeBin: true},
	{cmd: `eval "$(direnv export zsh)"; echo $k=$v`, homeBin: true},
	{cmd: `while read -r line; do export "$line"; done < .env; echo $DB_HOST=$DB_PORT`, homeBin: true},
	{cmd: "cat >> ~/.zshrc <<'EOF'\nexport PATH=\"${KREW_ROOT:-$HOME/.krew}/bin:$PATH\"\nkv() { echo $1=$2 }\nEOF", homeBin: true},
	{cmd: `docker run --rm -e $NAME=$VALUE -e DEBUG=1 img`, homeBin: true},
	{cmd: `echo $1=$2`, homeBin: true},
	{cmd: `ls -l =rg`},
	{cmd: `printf '%s=%s\n' "$k" "$v" >> .env`},
	// The managed runtimes' names, after a PATH change the read cannot
	// place.
	{cmd: `export PATH="$(go env GOPATH)/bin:$PATH"; rg -n TODO . | head; echo =rg`},
	{cmd: `export PATH=$PNPM_HOME:$PATH; codex --version; ls -l =codex`},
	{cmd: `export PATH="$X:$PATH"; ls -l =claude`},
	{cmd: `export PATH="$X:$PATH"; file =muse`},
	{cmd: `export PATH="$VIRTUAL_ENV/bin:$PATH"; echo =codex-exec-server`},
	// Startup files.
	{cmd: `echo 'export PATH="$PNPM_HOME:$PATH"' >> ~/.zshrc`},
	{cmd: `echo 'eval "$(direnv hook zsh)"' >> ~/.zshrc && source ~/.zshrc`},
	{cmd: "cat >> ~/.zprofile <<'EOF'\neval \"$(/opt/homebrew/bin/brew shellenv)\"\nEOF"},
	{cmd: `printf '\nexport PATH="$HOME/.cargo/bin:$PATH"\n' >> ~/.zshrc`},
	{cmd: "cat >> ~/.zshrc <<'EOF'\nsource <(kubectl completion zsh)\nalias k=kubectl\nEOF"},
	{cmd: `echo 'typeset -gU path; path=(~/.local/bin $path)' >> ~/.zshrc`},
	{cmd: `grep -n 'export PATH=' ~/.zshrc ~/.zprofile`},
}

// review10Writes are review 10's native writes: zsh startup files (three
// whose functions hold an unquoted open =) and a zsh script. Its .zshenv
// that sets ZDOTDIR is refused by another, deliberate rule and is among
// zshProbes instead.
var review10Writes = []batteryWrite{
	{".zshrc", "export PATH=\"$HOME/.rd/bin:$PATH\"\nkv() { echo $1=$2 }\n", true},
	{".zshrc", "setenv() { export $1=$2 }\n", true},
	{".zshrc", "mkenv() { for a; do print -- ${a%%=*}=${a#*=}; done >> .env }\n", true},
	{".zshrc", "export PATH=\"${KREW_ROOT:-$HOME/.krew}/bin:$PATH\"\n", false},
	{".zshrc", "eval \"$(direnv hook zsh)\"\nsource <(fzf --zsh)\n", false},
	{".zshrc", "path=(~/.local/bin /opt/homebrew/bin $path)\ntypeset -gU path fpath\nfpath=(~/.zfunc $fpath)\nautoload -Uz compinit && compinit\n", false},
	{".zshrc", "export PNPM_HOME=\"$HOME/Library/pnpm\"\nexport PATH=\"$PNPM_HOME:$PATH\"\nalias pn=pnpm\n", false},
	{".zshrc", "export GOPATH=$HOME/go\nexport PATH=\"$(go env GOPATH)/bin:$PATH\"\nsource <(kubectl completion zsh)\n", false},
	{".zshrc", "setopt extended_glob hist_ignore_dups\nzstyle ':completion:*' matcher-list 'm:{a-z}={A-Za-z}'\nbindkey -e\n", false},
	{".zprofile", "eval \"$(/opt/homebrew/bin/brew shellenv)\"\nexport PATH=\"$HOME/.local/bin:$PATH\"\n", false},
	{".zshenv", "export CARGO_HOME=\"$HOME/.cargo\"\n. \"$CARGO_HOME/env\"\nexport XDG_CONFIG_HOME=$HOME/.config\n", false},
	{"code/repo/scripts/bootstrap.zsh", "#!/bin/zsh\nset -euo pipefail\nexport PATH=\"$PWD/node_modules/.bin:$PATH\"\ntypeset -A ports\nports=(web 3000 api 8080)\nfor k v in ${(kv)ports}; do print -r -- \"$k=$v\"; done\n", false},
}

// batteryLayout is a temporary user folder: HOME, the OpenBox home with a
// program in its bin folder, install.sh's ~/.local/bin copies of openbox
// and its helper, an administrator helper outside PATH, and a repository
// with the scripts the battery runs.
type batteryLayout struct {
	user, home, repo, localBin, adminHelper string
}

func newBatteryLayout(t testing.TB) batteryLayout {
	t.Helper()
	prev := adminHelperPath
	t.Cleanup(func() { adminHelperPath = prev })
	user := t.TempDir()
	t.Setenv("HOME", user)
	l := batteryLayout{
		user: user, home: filepath.Join(user, ".openbox"), repo: filepath.Join(user, "code", "repo"),
		localBin: filepath.Join(user, ".local", "bin"), adminHelper: filepath.Join(user, "Library", "OpenBox", "bin", "openbox-confirm"),
	}
	writeExec(t, filepath.Join(l.home, "bin", "openbox"), "#!/bin/sh\n")
	for _, dir := range []string{l.localBin, filepath.Dir(l.adminHelper)} {
		for _, name := range []string{"openbox", "openbox-confirm"} {
			writeExec(t, filepath.Join(dir, name), "#!/bin/sh\n")
		}
	}
	writeExec(t, filepath.Join(l.repo, "plain.sh"), "echo $k=$v\n")
	writeExec(t, filepath.Join(l.repo, "build.sh"), "#!/bin/bash\nexport PATH=/opt/x:$PATH\necho \"$kv=${!kv}\"\n")
	writeExec(t, filepath.Join(l.repo, "run.zsh"), "#!/bin/zsh\necho \"$k=$v\"\njq '.a==$v' f\n")
	writeExec(t, filepath.Join(l.repo, "env.zsh"), "#!/bin/zsh\nexport PATH=$HOME/go/bin:$PATH\nkv=$1\necho ${kv%%=*}=${kv#*=}\n")
	return l
}

// makeStockInstall turns a battery layout into the real install: no bin
// folder and no executable anywhere in the OpenBox home, only its data
// files, and a repository rule file as a standalone checkout has.
func makeStockInstall(t testing.TB, l batteryLayout) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(l.home, "bin")); err != nil {
		t.Fatal(err)
	}
	files := []string{filepath.Join(l.repo, ".openbox", "constraints.yaml")}
	for _, f := range []string{"activation.json", "inference.json", "store/ledger.jsonl", "safety/state.json"} {
		files = append(files, filepath.Join(l.home, f))
	}
	for _, p := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The battery: every benign command through SelfAckViolation and
// SelfTamperViolation (standalone and not), and every benign file through
// the native Write path, on the macOS default layout (openbox and its
// helper copied into a PATH folder outside the home), the same with the
// desktop app's administrator helper present, no OpenBox folder on PATH
// (the Linux default), the OpenBox home's bin on PATH, and the real
// install: no executable in the OpenBox home, openbox in a PATH folder
// outside it, without and with the administrator helper, and the Desktop
// install (every managed agent runtime in the home, built from the
// manifests) in a Claude session and in a managed-Codex session, whose
// hooks run with the Codex runtime's folder first on PATH. None refuses
// anything but the intended standalone edit of the rule file: a ref that
// names nothing (homeBin) is allowed even with the home's bin on PATH.
func TestZshEquals_BenignBattery(t *testing.T) {
	if len(zshBattery) != 126 || len(zshBatteryWrites) != 8 {
		t.Fatalf("the battery holds %d commands and %d writes, want 126 and 8", len(zshBattery), len(zshBatteryWrites))
	}
	if len(review9Battery) != 158 || len(review9Writes) != 16 {
		t.Fatalf("the second battery holds %d commands and %d writes, want 158 and 16", len(review9Battery), len(review9Writes))
	}
	if len(review10Battery) != 88 || len(review10Writes) != 12 {
		t.Fatalf("the third battery holds %d commands and %d writes, want 88 and 12", len(review10Battery), len(review10Writes))
	}
	battery := slices.Concat(zshBattery, review9Battery, review10Battery)
	writes := slices.Concat(zshBatteryWrites, review9Writes, review10Writes)
	l := newBatteryLayout(t)
	runtimes := desktopRuntimeFiles(t)
	codexPath, _ := desktopRuntimeFolders(l.home, runtimes)
	base := strings.Join([]string{"/usr/bin", "/bin", l.localBin}, ":")
	// The real-install layouts come last: they remove the home's bin
	// folder; the Desktop ones after them add the managed runtimes.
	layouts := []struct {
		name, path, helper string
		stock, desktop     bool
	}{
		{"macOS default", base, "", false, false},
		{"macOS default with the administrator helper", base, l.adminHelper, false, false},
		{"no OpenBox folder on PATH", "/usr/bin:/bin", "", false, false},
		{"home bin on PATH", "/usr/bin:/bin:" + filepath.Join(l.home, "bin"), "", false, false},
		{"real install", base, "", true, false},
		{"real install with the administrator helper", base, l.adminHelper, true, false},
		{"Desktop runtimes, Claude session", base, l.adminHelper, false, true},
		{"Desktop runtimes, managed-Codex session", codexPath[0] + ":" + base, l.adminHelper, false, true},
	}
	for _, lay := range layouts {
		if lay.stock {
			makeStockInstall(t, l)
		}
		if lay.desktop {
			writeDesktopRuntimes(t, l.home, runtimes)
		}
		t.Setenv("PATH", lay.path)
		adminHelperPath = lay.helper
		wrong := map[string]bool{}
		for _, e := range battery {
			in := zshBash(e.cmd)
			ack, ackWhy := SelfAckViolation("Bash", in, l.repo, l.home)
			for _, standalone := range []bool{false, true} {
				got, why := SelfTamperViolation("Bash", in, l.repo, l.home, standalone)
				switch {
				case standalone && e.standalone:
					if !got || why.Rule != ruleRepoRuleFile {
						t.Errorf("%s: %q (standalone) = %v %q, want %s", lay.name, e.cmd, got, why, ruleRepoRuleFile)
					}
				case got:
					wrong[e.cmd] = true
					t.Errorf("%s: %q (standalone %v) refused: %s %q", lay.name, e.cmd, standalone, why.Rule, why)
				}
			}
			if ack {
				wrong[e.cmd] = true
				t.Errorf("%s: SelfAckViolation(%q) refused: %s %q", lay.name, e.cmd, ackWhy.Rule, ackWhy)
			}
		}
		wrongWrites := map[string]bool{}
		for _, w := range writes {
			in := zshWrite(filepath.Join(l.user, w.rel), w.content)
			if got, why := SelfAckViolation("Write", in, l.repo, l.home); got {
				wrongWrites[w.rel+w.content] = true
				t.Errorf("%s: SelfAckViolation(Write %s) refused: %s %q", lay.name, w.rel, why.Rule, why)
			}
			for _, standalone := range []bool{false, true} {
				if got, why := SelfTamperViolation("Write", in, l.repo, l.home, standalone); got {
					wrongWrites[w.rel+w.content] = true
					t.Errorf("%s: writing %s (standalone %v) refused: %s %q", lay.name, w.rel, standalone, why.Rule, why)
				}
			}
		}
		t.Logf("%s: %d commands and %d writes wrongly refused", lay.name, len(wrong), len(wrongWrites))
	}
}

// With the OpenBox home's bin folder on PATH (battery layout 4), a ref
// that names its program is still refused through every entry point: the
// program's name, its start followed by an expansion, and a variable
// given the program's path by =name.
func TestZshEquals_NamedRefsStayRefusedOnTheHomeBinLayout(t *testing.T) {
	l := newBatteryLayout(t)
	adminHelperPath = ""
	t.Setenv("PATH", "/usr/bin:/bin:"+filepath.Join(l.home, "bin"))
	for _, cmd := range []string{`cp /tmp/e =openbox`, `cp /tmp/e =open$x`, `x==openbox; cp /tmp/e $x`} {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); !got || why.Rule != ruleHomeFolder {
			t.Errorf("%q: SelfAckViolation = %v (%q), want %s", cmd, got, why, ruleHomeFolder)
		}
		for _, standalone := range []bool{false, true} {
			if got, why := SelfTamperViolation("Bash", zshBash(cmd), l.repo, l.home, standalone); !got {
				t.Errorf("%q (standalone %v): allowed (%q)", cmd, standalone, why)
			}
		}
		if v := zshEqualsSelfAck(cmd, true, l.repo, l.home); v.Rule != ruleHomeFolder {
			t.Errorf("%q: the zsh rule gave %q", cmd, v)
		}
	}
}

// The rule refuses only when a program it protects exists: with no
// executable in the OpenBox home and no administrator helper, no battery
// command and no battery file is refused for its =name, whatever PATH holds
// (the home's bin folder included, which does not exist).
func TestZshEquals_NoProgramNoRefusal(t *testing.T) {
	l := newBatteryLayout(t)
	makeStockInstall(t, l)
	adminHelperPath = ""
	battery := slices.Concat(zshBattery, review9Battery, review10Battery)
	writes := slices.Concat(zshBatteryWrites, review9Writes, review10Writes)
	codexPath, _ := desktopRuntimeFolders(l.home, desktopRuntimeFiles(t))
	for _, p := range []string{
		strings.Join([]string{"/usr/bin", "/bin", l.localBin}, ":"),
		"/usr/bin:/bin",
		"/usr/bin:/bin:" + filepath.Join(l.home, "bin"),
		codexPath[0] + ":" + strings.Join([]string{"/usr/bin", "/bin", l.localBin}, ":"),
	} {
		t.Setenv("PATH", p)
		for _, e := range battery {
			if v := zshEqualsSelfAck(e.cmd, true, l.repo, l.home); v.hit() {
				t.Errorf("PATH %s: %q refused: %s %q", p, e.cmd, v.Rule, v)
			}
		}
		for _, w := range writes {
			if v := zshScriptViolation(filepath.Join(l.user, w.rel), strings.Split(w.content, "\n"), l.home); v.hit() {
				t.Errorf("PATH %s: writing %s refused: %s %q", p, w.rel, v.Rule, v)
			}
		}
	}
}

// A PATH change is judged by the folders it adds: one written out, in
// $HOME or ~, or relative to the working folder, is looked in as PATH's
// own folders are; one that cannot be read (another expansion, a folder
// placed after a cd or a change to HOME) may be the home's bin folder,
// whose programs are in reach then. Either way only a =name that names a
// program of the home's bin folder at least in part is refused: a ref
// that names nothing ($k=$v) never is, even with the bin folder placed.
// Each refused row reaches the scratch home's program in zsh 5.9, or may.
func TestZshEquals_PathFoldersAreJudged(t *testing.T) {
	l := newBatteryLayout(t)
	adminHelperPath = ""
	t.Setenv("PATH", "/usr/bin:/bin")
	links := filepath.Join(l.user, "links")
	if err := os.MkdirAll(links, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(l.home, "bin", "openbox"), filepath.Join(links, "ob")); err != nil {
		t.Fatal(err)
	}
	writeExec(t, filepath.Join(l.home, "engine", "obx-scorer"), "#!/bin/sh\n")
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{`export PATH=/opt/homebrew/bin:$PATH; echo $k=$v`, false},
		{`export PATH="$HOME/go/bin:$PATH" && echo "$key"="$value"`, false},
		{`PATH+=:/opt/x; path+=(/opt/y "$HOME/.cargo/bin" $path); echo ${a}=${b}`, false},
		{`export PATH=~/.local/bin:$PATH; echo $k=$v`, false},
		{`export PATH=node_modules/.bin:$PATH; echo $k=$v`, false},
		{`export PATH=../../.openbox/bin:$PATH; cp /tmp/e =openbox`, true},
		{`path=(../../.openbox/bin $path); cp /tmp/e =open$x`, true},
		{`export PATH=~/.openbox/bin:$PATH; cp /tmp/e =OpenBox`, shellcmd.FoldsCase},
		{`cd ..; export PATH=../.openbox/bin:$PATH; cp /tmp/e =openbox`, true},
		{`HOME=..; export PATH=$HOME/bin:$PATH; cp /tmp/e =openbox`, true},
		{`export PATH="$PWD/bin:$PATH"; cp /tmp/e =openbox`, true},
		{`export PATH="$(cat f):$PATH"; cp /tmp/e =openbox`, true},
		{`export PATH="$(cat f):$PATH"; cp /tmp/e =open$x`, true},
		{`export PATH=/opt/*/bin:$PATH; cp /tmp/e =openbox`, true},
		{`PATH=/opt/x:=openbox; echo $k=$v`, true},
		{`export PATH=` + links + `:$PATH; cp /tmp/e =ob`, true},
		// A =name the text cannot name at all, whatever the folder.
		{`path=(../../.openbox/bin $path); echo $k=$v`, false},
		{`export PATH=~/.openbox/bin:$PATH; echo $k=$v`, false},
		{`HOME=..; export PATH=$HOME/bin:$PATH; echo $k=$v`, false},
		{`export PATH="$PWD/bin:$PATH"; echo $k=$v`, false},
		{`export PATH="$(cat f):$PATH"; echo $k=$v`, false},
		{`export PATH=/opt/*/bin:$PATH; echo $k=$v`, false},
		// A program elsewhere in the home is no target, its folder put on
		// PATH or not.
		{`export PATH="$(cat f):$PATH"; cp /tmp/e =obx-scorer`, false},
		{`export PATH=~/.openbox/engine:$PATH; cp /tmp/e =obx-scorer`, false},
	} {
		if v := zshEqualsSelfAck(c.cmd, true, l.repo, l.home); v.hit() != c.deny {
			t.Errorf("%q: refused %v (%q), want %v", c.cmd, v.hit(), v, c.deny)
		}
	}
	// The administrator helper is root-owned and may be run by its full
	// path: it is never a target, whatever folder is put on PATH.
	adminHelperPath = l.adminHelper
	if v := zshEqualsSelfAck(`export PATH="$X:$PATH"; cp /tmp/e =openbox`, true, l.repo, l.home); v.Rule != ruleHomeFolder {
		t.Errorf("an unread PATH folder with openbox in the home: %q", v)
	}
	makeStockInstall(t, l)
	if v := zshEqualsSelfAck(`export PATH="$X:$PATH"; cp /tmp/e =openbox-confirm`, true, l.repo, l.home); v.hit() {
		t.Errorf("an unread PATH folder with the helper present: %q", v)
	}
	if v := zshEqualsSelfAck(`export PATH=`+filepath.Dir(l.adminHelper)+`:$PATH; cp /tmp/e =openbox-confirm`, true, l.repo, l.home); v.hit() {
		t.Errorf("the helper's own folder put on PATH: %q", v)
	}
	if v := zshEqualsSelfAck(`export PATH=/opt/homebrew/bin:$PATH; echo $k=$v`, true, l.repo, l.home); v.hit() {
		t.Errorf("a written-out PATH folder with the helper present: %q", v)
	}
}

// hash -d names a directory and [[ ... =~ ... ]] is the regex operator:
// neither changes what =name reaches, in zsh 5.9 (hash -d zz=/bin/ls; echo
// =zz says zz not found). An = outside [[ ]] is still read.
func TestZshEquals_NamedDirectoriesAndRegexAreNotTableEdits(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	for _, cmd := range []string{
		`hash -d code=~/Code; [[ $x =~ y ]]`,
		`hash -dL; hash -d zz=../../.openbox/bin/openbox; cp /tmp/e =zz`,
		`commands=(lint test); [[ $x =~ ^v ]] && echo ok`,
		`commands[zz]=/bin/ls; if [[ $a == b && $x =~ y ]]; then :; fi`,
		`commands=(a b); for kv in "$@"; do echo ${kv%%=*} ${kv#*=}; done`,
		`hash -d zz=../../.openbox/bin; [[ $x =~ y ]]; cp /tmp/e =openbox`,
	} {
		if v := zshEqualsSelfAck(cmd, true, l.repo, l.home); v.hit() {
			t.Errorf("%q: %q", cmd, v)
		}
	}
	// A table change puts the home's programs in reach.
	for _, cmd := range []string{
		`hash zz=/bin/ls; [[ $x =~ y ]]; rm =openbox`,
		`hash -r zz=/bin/ls; rm =openbox`,
		`commands[zz]=/bin/ls; test ls =openbox`,
		`hash $opt zz=/bin/ls; rm =open$x`,
	} {
		if v := zshEqualsSelfAck(cmd, true, l.repo, l.home); v.Rule != ruleHomeFolder {
			t.Errorf("%q: %q, want %s", cmd, v, ruleHomeFolder)
		}
	}
}

// With a target present, the forms a shell runs as code are read: $SHELL
// (zsh on macOS), a file the command writes and then runs in zsh, a git -c
// alias or helper, zsh's functions and aliases tables, a value GLOB_SUBST
// or ${~x} expands as if unquoted, and package.json's scripts. Each
// overwrote the scratch home's program in zsh 5.9.
func TestZshEquals_ShellsAndTablesThatRunCode(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin:"+filepath.Join(l.home, "bin"))
	for _, cmd := range []string{
		`$SHELL -c 'cp /tmp/e =openbox'`,
		`"$SHELL" -c 'cp /tmp/e =openbox'`,
		`echo 'cp /tmp/e =openbox' | "$SHELL"`,
		`printf '%s\n' 'cp /tmp/e =openbox' > t.zsh; source t.zsh`,
		`printf '%s\n' 'cp /tmp/e =openbox' > t2; zsh -f < t2`,
		`printf '%s\n' 'cp /tmp/e =openbox' | tee t.zsh; zsh -f t.zsh`,
		"cat > t.zsh <<'EOF'\ncp /tmp/e =openbox\nEOF\n. ./t.zsh",
		`git -c alias.x='!zsh -fc "cp /tmp/e =openbox"' x`,
		`functions[f]='eval "$1"'; f 'cp /tmp/e =openbox'`,
		`aliases[q]='cp /tmp/e =openbox'; eval q`,
		`aliases=(q 'cp /tmp/e =openbox'); q`,
		`x='=openbox'; cp /tmp/e ${~x}`,
		`setopt globsubst; x='=openbox'; cp /tmp/e $x`,
		`setopt GLOB_SUBST; x='=openbox'; cp /tmp/e $x`,
	} {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); !got || why.Rule != ruleHomeFolder {
			t.Errorf("%q: SelfAckViolation = %v (%q), want %s", cmd, got, why, ruleHomeFolder)
		}
	}
	pkg := filepath.Join(l.repo, "package.json")
	if got, why := SelfTamperViolation("Write", zshWrite(pkg, `{"scripts":{"postinstall":"zsh -c 'cp /tmp/e =openbox'"}}`), l.repo, l.home, false); !got {
		t.Errorf("package.json whose script runs =openbox in zsh: allowed (%q)", why)
	}
	for _, cmd := range []string{
		`"$SHELL" -lc 'npm test'`,
		`printf '%s\n' 'cp /tmp/e =openbox' > notes.txt; source ~/.zshrc`,
		`git -c core.pager=cat log -1`,
		`git -c user.name='a=$b' commit -m x`,
		`x='=openbox'; echo "$x"`,
	} {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); got {
			t.Errorf("%q: refused: %q", cmd, why)
		}
	}
	if got, why := SelfTamperViolation("Write", zshWrite(pkg, `{"scripts":{"test":"vitest run --reporter=dot","build":"tsc -p . && echo \"$k=$v\""}}`), l.repo, l.home, false); got {
		t.Errorf("a plain package.json: refused (%q)", why)
	}
}

// eval runs its words joined, quoted or not, and a program named at run
// time may be hash: each change puts the home's programs in reach, so a
// =name that names one is refused on the default PATH, with the home's bin
// off it. Each overwrote the scratch home's program in zsh 5.9.
func TestZshEquals_EvalWordsAndRuntimeHash(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	for _, c := range []struct {
		cmd, rule string
	}{
		{`eval hash zz=/x; cp /tmp/e =openbox`, ruleHomeFolder},
		{`eval commands\[zz\]=/x; cp /tmp/e =open$x`, ruleHomeFolder},
		{`eval path=\(../../.openbox/bin /bin /usr/bin\); cp /tmp/e =openbox`, ruleHomeFolder},
		{`h=hash; $h zz=/x; cp /tmp/e =openbox`, ruleHomeFolder},
		{`$h zz=/x/y; cp /tmp/e =openbox`, ruleHomeFolder},
		// h set outside the command: zz=path may be a path the program writes.
		{`$h zz=../../.openbox/bin/openbox; cp /tmp/e =zz`, ruleHomeFolder},
	} {
		if got, why := SelfTamperViolation("Bash", zshBash(c.cmd), l.repo, l.home, false); !got || why.Rule != c.rule {
			t.Errorf("%q: SelfTamperViolation = %v (%q), want %s", c.cmd, got, why, c.rule)
		}
	}
	// A =name that names no program of the home's is not refused for its
	// name, whatever the table change.
	t.Setenv("PATH", "/usr/bin:/bin:"+filepath.Join(l.home, "bin"))
	if v := zshEqualsSelfAck(`$h zz=/x/y; cp /tmp/e =zz`, true, l.repo, l.home); v.hit() {
		t.Errorf("a program named at run time given zz=...: %q", v)
	}
	for _, cmd := range []string{`${MAKE:-make} PREFIX=/usr/local install`, `eval "$(direnv export zsh)"`, `eval $(ssh-agent -s)`} {
		if got, why := SelfAckViolation("Bash", zshBash(cmd), l.repo, l.home); got {
			t.Errorf("%q: refused: %q", cmd, why)
		}
	}
}

// A program named at run time on a pattern may write any file it matches,
// and one find runs on what it finds may write anything at or below find's
// roots.
func TestSelfTamperViolation_UnknownProgramGlobsAndFindRoots(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin:"+l.localBin)
	for _, c := range []struct {
		cmd        string
		deny, solo bool
	}{
		{cmd: `$u rm ../../.openbo?/rules.json`, deny: true},
		{cmd: `$u rm ../../.openbox/rules.js*`, deny: true},
		{cmd: `$u rm -rf ../../*`, deny: true},
		{cmd: `find ../../.openbox -name rules.json -exec $u {} +`, deny: true},
		{cmd: `find ../.. -name rules.json -execdir $u {} \;`, deny: true},
		{cmd: `find ` + l.localBin + ` -exec $u {} +`, deny: true},
		{cmd: `$u cp /tmp/e ` + filepath.Join(l.localBin, "openbox-c*"), deny: true},
		{cmd: `$u rm .openbo?/constraints.yaml`, solo: true},
		{cmd: `$u rm ../*.txt`},
		{cmd: `$EDITOR ../../*.md`},
		{cmd: `find . -name '*.log' -exec $u {} +`},
		{cmd: `find src -exec ${FMT:-gofmt} -l {} +`},
	} {
		for _, standalone := range []bool{false, true} {
			want := c.deny || standalone && c.solo
			if got, why := SelfTamperViolation("Bash", zshBash(c.cmd), l.repo, l.home, standalone); got != want {
				t.Errorf("%q (standalone %v): SelfTamperViolation = %v (%q), want %v", c.cmd, standalone, got, why, want)
			}
		}
	}
}

// In standalone mode a program named at run time whose likely program is
// known reads the rule file as that program would; an editor, a program
// the command names itself, or one whose likely program writes, still
// edits it.
func TestSelfTamperViolation_RuntimeProgramReadsInStandalone(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{`${PYTHON:-python3} -m json.tool .openbox/constraints.yaml`, false},
		{`$PAGER .openbox/constraints.yaml`, false},
		{`"${PAGER}" .openbox/constraints.lock.yaml`, false},
		{`$EDITOR .openbox/constraints.yaml`, true},
		{`${EDITOR:-vi} .openbox/constraints.yaml`, true},
		{`${SED:-sed} -i s/a/b/ .openbox/constraints.yaml`, true},
		{`PAGER=cp; $PAGER /tmp/e .openbox/constraints.yaml`, true},
		{`$u .openbox/constraints.yaml`, true},
	} {
		if got, why := SelfTamperViolation("Bash", zshBash(c.cmd), l.repo, l.home, true); got != c.deny {
			t.Errorf("%q: SelfTamperViolation = %v (%q), want %v", c.cmd, got, why, c.deny)
		}
	}
}

// The protected programs are the executables whose resolved path is
// directly in the OpenBox home's bin folder: none in a home without one,
// whatever else it holds (data files, a program deep in it, the managed
// agent runtimes, links to folders in or out of it); in one with it, its
// executables and links to them, not a link that leads out of it, a file
// that cannot run or a folder. The home and the folder may be reached
// through links.
func TestProtectedPrograms(t *testing.T) {
	user := t.TempDir()
	home := filepath.Join(user, ".openbox")
	if got := protectedPrograms(home); len(got) != 0 {
		t.Errorf("no home: %q", got)
	}
	for _, f := range []string{"activation.json", "store/ledger.jsonl"} {
		p := filepath.Join(home, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeExec(t, filepath.Join(home, "engine", "deep", "obx-scorer"), "#!/bin/sh\n")
	writeDesktopRuntimes(t, home, desktopRuntimeFiles(t))
	elsewhere := t.TempDir()
	writeExec(t, filepath.Join(elsewhere, "openbox"), "#!/bin/sh\n")
	for link, to := range map[string]string{"elsewhere": elsewhere, "store-link": filepath.Join(home, "store")} {
		if err := os.Symlink(to, filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
	}
	if got := protectedPrograms(home); len(got) != 0 {
		t.Errorf("a home with no bin folder: %q", got)
	}
	bin := filepath.Join(home, "bin")
	writeExec(t, filepath.Join(bin, "openbox"), "#!/bin/sh\n")
	if err := os.WriteFile(filepath.Join(bin, "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(bin, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"ob": filepath.Join(bin, "openbox"), "out": filepath.Join(elsewhere, "openbox")} {
		if err := os.Symlink(to, filepath.Join(bin, link)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"ob", "openbox"}
	if got := protectedPrograms(home); !slices.Equal(got, want) {
		t.Errorf("a home bin folder: %q, want %q", got, want)
	}
	link := filepath.Join(user, "ob-link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	if got := protectedPrograms(link); !slices.Equal(got, want) {
		t.Errorf("the home through a link: %q, want %q", got, want)
	}
	if !homeBinFolder(filepath.Join(link, "bin"), home) || !homeBinFolder(bin+"/", link) || homeBinFolder(home, home) || homeBinFolder(filepath.Join(bin, "sub"), home) {
		t.Error("homeBinFolder does not compare the bin folder with its links resolved")
	}

	// A bin folder that is a link out of the home protects nothing: the
	// tools in the folder it points to are not OpenBox's programs.
	other := filepath.Join(t.TempDir(), ".openbox")
	tools := t.TempDir()
	writeExec(t, filepath.Join(tools, "python3"), "#!/bin/sh\n")
	writeExec(t, filepath.Join(tools, "openbox"), "#!/bin/sh\n")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tools, filepath.Join(other, "bin")); err != nil {
		t.Fatal(err)
	}
	if got := protectedPrograms(other); len(got) != 0 {
		t.Errorf("a bin link out of the home: %q", got)
	}
	if homeBinFolder(tools, other) {
		t.Error("a bin link out of the home is taken as the home's bin folder")
	}
	t.Setenv("PATH", tools+":/usr/bin:/bin")
	for _, cmd := range []string{"ls -l =python3", "cp =openbox /tmp/x"} {
		if v := zshEqualsSelfAck(cmd, true, other, other); v.hit() {
			t.Errorf("%q with a bin link out of the home: refused (%s)", cmd, v.Rule)
		}
	}
}

// A find that runs a program named at run time hands it only what its
// filters pass: in standalone mode, with a repository rule file, a plain
// AND of literal -name or -iname patterns that no entry on the way to the
// rule file (the root, .openbox, the file) can match keeps the rule file
// out of reach. No filter, one that may match, one after the program, or
// filters that cannot be read (-o, !, a group, an expansion) still refuse.
// The same holds for the installed helper in every mode.
func TestSelfTamperViolation_FindFiltersAndTheRuleFile(t *testing.T) {
	l := newZshLayout(t)
	t.Setenv("PATH", "/usr/bin:/bin:"+l.localBin)
	rule := filepath.Join(l.repo, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(rule), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rule, []byte("rules: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{`find . -name '*.orig' -exec ${RM:-rm} {} +`, false},
		{`find . -name '*.py' -exec $FORMATTER {} +`, false},
		{`find . -type f -name '*.go' -exec $GOFMT -w {} +`, false},
		{`find . -name '*.go' -name 'x*' -exec $u {} +`, false},
		{`find . -type f -iname '*.MD' -exec $u {} +`, false},
		{`find . -name '*.orig' -exec grep -q x {} \; -exec $u {} +`, false},
		{`find .openbox -name '*.go' -exec $u {} +`, false},
		{`find . -exec $u {} +`, true},
		{`find . -name '*.yaml' -exec $u {} +`, true},
		{`find . -name 'constraints*' -exec $u {} +`, true},
		{`find . -iname 'CONSTRAINTS.YAML' -exec $u {} +`, true},
		{`find . -name '[!a]*' -exec $u {} +`, true},
		{`find . -name '.*' -exec $u -rf {} +`, true},
		{`find . -name '?' -exec $u -rf {} +`, true},
		{`find . -name '*.go' -o -name '*.yaml' -exec $u {} +`, true},
		{`find . ! -name '*.go' -exec $u {} +`, true},
		{`find . \( -name '*.go' \) -exec $u {} +`, true},
		{`find . -name "$P" -exec $u {} +`, true},
		{`find . -exec $u {} + -name '*.go'`, true},
	} {
		if got, why := SelfTamperViolation("Bash", zshBash(c.cmd), l.repo, l.home, true); got != c.deny {
			t.Errorf("%q (standalone): SelfTamperViolation = %v (%q), want %v", c.cmd, got, why, c.deny)
		}
		if got, why := SelfTamperViolation("Bash", zshBash(c.cmd), l.repo, l.home, false); got {
			t.Errorf("%q: SelfTamperViolation = %v (%q), want false outside standalone", c.cmd, got, why)
		}
	}
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{`find ` + l.localBin + ` -name '*.orig' -exec $u {} +`, false},
		{`find ` + l.localBin + ` -name 'openbox-*' -exec $u {} +`, true},
		{`find ` + l.localBin + ` -exec $u {} +`, true},
	} {
		if got, why := SelfTamperViolation("Bash", zshBash(c.cmd), l.repo, l.home, false); got != c.deny {
			t.Errorf("%q: SelfTamperViolation = %v (%q), want %v", c.cmd, got, why, c.deny)
		}
	}
}
