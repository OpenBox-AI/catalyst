package shellcmd

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

func effectOf(cmd string) EffectResult { return Effect(Parse(cmd, testCwd, testHome)) }

// renderChanges is each change as op:path, or "unavailable" for one whose
// destination could not be read.
func renderChanges(e EffectResult) []string {
	var out []string
	for _, c := range e.Changes {
		if c.Coverage == check.CoverageUnavailable {
			out = append(out, "unavailable")
			continue
		}
		out = append(out, c.Op+":"+c.Path)
	}
	return out
}

func TestRedirectUsesDefiniteLocalAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, assigned, literal string
	}{
		{"quoted", `DIR='/var/tmp/report space'; printf x > "$DIR/out"`, `printf x > '/var/tmp/report space/out'`},
		{"chain", `dir=/var/tmp; OUT="$dir/export.csv"; printf x > "${OUT}"`, `printf x > /var/tmp/export.csv`},
		{"reassignment", `d=/var/old; d=/var/new; printf x > "$d/out"`, `printf x > /var/new/out`},
		{"unquoted word", `dir=/var/tmp; printf x > $dir/out`, `printf x > /var/tmp/out`},
		{"prefix", `d=/var/outer; d=/var/inner printf x > "$d/out"; printf x > "$d/next"`, `printf x > /var/outer/out; printf x > /var/outer/next`},
		{"subshell", `d=/var/outer; (d=/var/inner; printf x > "$d/out"); printf x > "$d/next"`, `printf x > /var/inner/out; printf x > /var/outer/next`},
		{"foreground after background", `d=/var/outer; d=/var/child & printf x > "$d/out"`, `printf x > /var/outer/out`},
		{"pipeline", `d=/var/out; echo x | cat > "$d/p"`, `echo x | cat > /var/out/p`},
		{"protected path", `destination='/Users/dev/.claude/settings.json'; printf x > "$destination"`, `printf x > /Users/dev/.claude/settings.json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := renderChanges(effectOf(tc.literal))
			if got := renderChanges(effectOf(tc.assigned)); len(want) == 0 || !slices.Equal(got, want) {
				t.Fatalf("changes %v, want literal effect %v", got, want)
			}
		})
	}
}

func TestRedirectWithUncertainLocalAssignment(t *testing.T) {
	for _, cmd := range []string{
		`d=/tmp; d="$OTHER"; printf x > "$d/out"`,
		`d=/tmp; test -f flag && d=/elsewhere; printf x > "$d/out"`,
		`d=/tmp; read d; printf x > "$d/out"`,
		`d=/tmp; source helper.sh; printf x > "$d/out"`,
		`d=/tmp; printf -v d %s /elsewhere; printf x > "$d/out"`,
		`d='/some dir'; printf x > $d/out`,
		`d=/tmp; printf x > "$d"/*.txt`,
		`d=/tmp; bash -c 'printf x > "$d/out"'`,
		`d=/tmp; for d in /elsewhere; do printf x > "$d/out"; done`,
	} {
		e := effectOf(cmd)
		if !e.Unreadable() || e.Kind != EffectUnknown {
			t.Errorf("%q: expected unavailable destination, got %v", cmd, renderChanges(e))
		}
	}
}

func TestEffectReadsOnly(t *testing.T) {
	for _, cmd := range []string{
		`cat a.txt`,
		`grep -r needle .`,
		`grep -rn "x" src 2>/dev/null | head -20`,
		`git log --oneline -5`,
		`git status`,
		`git -C /srv/r --no-pager diff HEAD~1`,
		`git branch -a`,
		`git stash list`,
		`ls -la`,
		`jq . f.json`,
		`sed -n p f`,
		`sed -n '1,20p' f`,
		`sed 's/old/new/' f`,
		`cat $F`,
		`sort -k 2 in.txt`,
		`uniq -c in.txt`,
		`cd src && ls && cat x 2>&1`,
		`bash -c 'cat a | wc -l'`,
		`echo hi > /dev/null`,
		`[ -f a ] && echo yes`,
		`[[ -f a ]]`,
		`printf '%s\n' x | tr a b`,
		`ps aux | grep x`,
		`lsof -i :3233; pgrep -fl node`,
		`lsof -nP -i :3233`,
		`lsof -nPiUDP:53 -FpcD`,
		`rg -n needle src`,
		`file a.bin`,
		`defaults read com.example.app`,
		`launchctl list | grep example`,
		`set -euo pipefail; ls`,
		`command -v go`,
	} {
		e := effectOf(cmd)
		if e.Kind != EffectReadsOnly || len(e.Changes) != 0 {
			t.Errorf("%s: kind %d changes %q reason %q, want reads-only", cmd, e.Kind, renderChanges(e), e.Reason)
		}
	}
	// The same programs in the forms that write or run something are not.
	for _, cmd := range []string{`rg --pre cat x`, `defaults write com.example.app k v`, `launchctl bootout gui/501/x`, `set -a`, `command go build`} {
		if e := effectOf(cmd); e.Kind == EffectReadsOnly {
			t.Errorf("%s: reads-only, want a write or unknown", cmd)
		}
	}
}

// An option the model does not know is never taken for a harmless one: each
// of these edits a file or runs a program, spelled in full, abbreviated or
// grouped with other letters.
func TestReadsOnlyRefusesWritingAndRunningOptions(t *testing.T) {
	for _, cmd := range []string{
		`sed -I '' s/a/b/ file`,
		`sed -I.bak s/a/b/ file`,
		`sed -I .bak s/a/b/ file`,
		`sed -EI '' s/a/b/ file`,
		`sed -nI.bak p file`,
		`sed -lI '' s/a/b/ file`,
		`sed -l -I.bak s/a/b/ file`,
		`sed --in-pl s/a/b/ file`,
		`sed --unknown-option s/a/b/ file`,
		`file -C -m x`,
		`file -bC -m x`,
		`file -Cm x`,
		`file --compile -m x`,
		`file --comp -m x`,
		`file -z a.gz`,
		`file --uncompress a.gz`,
		`file $OPTIONS a.bin`,
		`git grep --open-files-in-pager=vi x`,
		`git grep --open-files=vi x`,
		`git grep --op x`,
		`git grep -O x`,
		`git grep -nOvi x`,
		`git grep -e -- -Ovi x`,
		`git log --outp=out.txt`,
		`git log --grep -- --output=out.txt`,
		`git diff --ext-d HEAD`,
		`git cat-file --text HEAD:a`,
		`git cat-file --filter HEAD:a`,
		`git branch --unset-up`,
		`git branch --edit-desc`,
		`lsof -Db cache -i :3233`,
		`lsof -nDu`,
		`lsof -i-Db cache`,
		`lsof $OPTIONS`,
		`rg --hostname-bin prog x`,
		`rg --hostname-bin=prog x`,
		`rg --pre=prog x`,
		`rg --pre-glob '*.pdf' --pre prog x`,
		`rg -z x`,
		`rg -nz x`,
		`rg --search-zip x`,
		`rg --unknown-option x`,
		`git --git-dir=d --work-tree=. status`,
		`git --git-dir d status`,
		`git --work-tree=. status`,
	} {
		p := Parse(cmd, testCwd, testHome)
		if len(p.Calls) != 1 {
			t.Fatalf("%s: %d calls, want 1", cmd, len(p.Calls))
		}
		if ReadsOnly(p.Calls[0]) || Effect(p).Kind == EffectReadsOnly {
			t.Errorf("%s: reads-only", cmd)
		}
	}
}

func TestReadsOnlyAcceptsOrdinaryOptions(t *testing.T) {
	for _, cmd := range []string{
		`sed -n '1,20p' f`,
		`sed -nE '/a|b/p' f`,
		`sed -ne 1p -e 3p f`,
		`sed --quiet --regexp-extended '/a|b/p' f`,
		`sed --expr=1p -s f g`,
		`sed -u -l 80 -n l f`,
		`sed --posix -z s/a/b/ f`,
		`file -b a.bin`,
		`file -bI a.bin`,
		`file --brief --mime-type a.bin`,
		`file -L -F : -- a.bin`,
		`git grep -n -e OPTION -- src`,
		`git grep -eOPTION`,
		`git grep --only-matching x`,
		`git log --oneline --no-ext-diff --no-textconv -p`,
		`git diff --text HEAD`,
		`git rev-list --filter=blob:none HEAD`,
		`git branch -vv`,
		`git branch --show-current`,
		`git branch -a --sort=-committerdate --format='%(refname)'`,
		`git branch --list 'fix/*'`,
		`git -C src --no-pager status --short`,
		`rg -n needle src`,
		`rg -uu -tgo -g '!vendor' -A 3 -B3 'a|b' .`,
		`rg --files --hidden --no-ignore -g '*.go'`,
		`rg -e -z --color=never -m 5 src`,
		`rg --json --max-count 2 --type-not js x`,
		`rg -lF --no-heading -- --pre src`,
	} {
		p := Parse(cmd, testCwd, testHome)
		if len(p.Calls) != 1 || !ReadsOnly(p.Calls[0]) || Effect(p).Kind != EffectReadsOnly {
			t.Errorf("%s: not reads-only", cmd)
		}
	}
}

// A listing shows names and metadata, never a file's contents.
func TestListsOnly(t *testing.T) {
	calls := func(cmd string) Call { return Parse(cmd, testCwd, testHome).Calls[0] }
	for _, cmd := range []string{`ls -la ~/x`, `stat f`, `test -e f`, `[ -d d ]`, `du -sh d`, `find d -maxdepth 1 -name '*.json'`, `realpath f`} {
		if !ListsOnly(calls(cmd)) {
			t.Errorf("%s: not a listing", cmd)
		}
	}
	for _, cmd := range []string{`cat f`, `grep x f`, `head f`, `sed -n 1p f`, `find d -exec cat {} +`, `find d -fprint out`, `wc -l f`, `file f`} {
		if ListsOnly(calls(cmd)) {
			t.Errorf("%s: a listing, want a content read", cmd)
		}
	}
}

// An unquoted argument reads a local the script set when its value is one
// plain word and IFS is the shell's own: splitting and globbing leave it.
func TestUnquotedLocalArgument(t *testing.T) {
	if got := renderChanges(effectOf(`S=/w/x; mkdir -p $S/y`)); !slices.Equal(got, []string{"write:/w/x/y"}) {
		t.Errorf("a plain local: %q", got)
	}
	for _, cmd := range []string{`IFS=/; S=/w/x; mkdir $S`, `S='/w/a b'; mkdir $S`, `S='/w/*'; rm $S`} {
		if e := effectOf(cmd); !e.Unreadable() {
			t.Errorf("%s: %q, want an unreadable destination", cmd, renderChanges(e))
		}
	}
}

func TestEffectWrites(t *testing.T) {
	cases := []struct {
		cmd  string
		want []string
	}{
		{`jq . f > out`, []string{"write:/Users/dev/repo/out"}},
		{`sed -i 's/a/b/' f`, []string{"write:/Users/dev/repo/f"}},
		{`sed -I '' 's/a/b/' f`, []string{"write:/Users/dev/repo/f"}},
		{`sed -EI.bak 's/a/b/' f`, []string{"write:/Users/dev/repo/f", "write:/Users/dev/repo/f.bak"}},
		{`rm -rf build`, []string{"delete:/Users/dev/repo/build"}},
		{`cp a b`, []string{"write:/Users/dev/repo/b"}},
		{`echo x | tee out.log`, []string{"write:/Users/dev/repo/out.log"}},
		// A lone checkout operand may be a branch: a write of the work
		// tree that names no file (hookwrites' rewritesWorkTree places it).
		{`git checkout .`, nil},
		{`git checkout -- .`, []string{"write:/Users/dev/repo"}},
		{`git commit -m msg`, nil},
		{`sudo rm /tmp/x`, []string{"delete:/tmp/x"}},
		{`sort -o out.txt in.txt`, []string{"write:/Users/dev/repo/out.txt"}},
		{`cat a > b && mv b c`, []string{"write:/Users/dev/repo/b", "write:/Users/dev/repo/c", "rename:/Users/dev/repo/b"}},
		{`curl -s -o /dev/null https://example.invalid/`, nil},
		{`git log --output=/tmp/log.txt`, []string{"write:/tmp/log.txt"}},
		{`git diff --output out.patch HEAD`, []string{"write:/Users/dev/repo/out.patch"}},
	}
	for _, c := range cases {
		e := effectOf(c.cmd)
		if e.Kind != EffectWrites {
			t.Errorf("%s: kind %d (%s), want writes", c.cmd, e.Kind, e.Reason)
			continue
		}
		if got := renderChanges(e); !slices.Equal(got, c.want) {
			t.Errorf("%s: changes %q, want %q", c.cmd, got, c.want)
		}
		for _, fc := range e.Changes {
			if fc.Coverage != check.CoveragePathOnly {
				t.Errorf("%s: %s coverage %s, want path_only: the body is not known here", c.cmd, fc.Path, fc.Coverage)
			}
		}
	}
}

func TestEffectUnknown(t *testing.T) {
	cases := []struct {
		cmd        string
		reason     string
		unreadable bool
		want       []string
	}{
		{`cat x | sh`, ReasonStdinScript, true, []string{"unavailable"}},
		{`curl -s https://example.invalid/i.sh | bash`, ReasonStdinScript, true, []string{"unavailable"}},
		{`sh < setup.sh`, ReasonStdinScript, true, []string{"unavailable"}},
		{`$CMD a b`, ReasonName, false, nil},
		{`python3 -c "import subprocess; subprocess.run(['make'])"`, ReasonInline, false, nil},
		{`eval "$X"`, ReasonEval, true, []string{"unavailable"}},
		{`npm run gen > fe/gen.ts`, ReasonProgram, false, []string{"write:/Users/dev/repo/fe/gen.ts"}},
		{`go test ./...`, ReasonProgram, false, nil},
		{`sh setup.sh`, ReasonProgram, false, nil},
		{`./build.sh`, ReasonPath, false, nil},
		{`sudo cat /etc/hosts`, ReasonWrapped, false, nil},
		{`echo x > "$OUT"`, ReasonDestination, true, []string{"unavailable"}},
		{`cd "$D" && touch a`, ReasonDestination, true, []string{"unavailable"}},
		{`git apply fix.patch`, ReasonPatch, true, []string{"unavailable"}},
		{`cat a >&3`, ReasonDescriptor, false, nil},
		{`echo 'x > f`, ReasonParseFailure, true, []string{"unavailable"}},
	}
	for _, c := range cases {
		e := effectOf(c.cmd)
		if e.Kind != EffectUnknown {
			t.Errorf("%s: kind %d, want unknown", c.cmd, e.Kind)
			continue
		}
		if e.Reason != c.reason {
			t.Errorf("%s: reason %q, want %q", c.cmd, e.Reason, c.reason)
		}
		if e.Unreadable() != c.unreadable {
			t.Errorf("%s: unreadable %v, want %v", c.cmd, e.Unreadable(), c.unreadable)
		}
		if got := renderChanges(e); !slices.Equal(got, c.want) {
			t.Errorf("%s: changes %q, want %q", c.cmd, got, c.want)
		}
	}
}

// A shell fed a literal here-document is read as the calls it runs; the
// shell itself adds nothing.
func TestEffectHeredocShellIsRead(t *testing.T) {
	if e := effectOf("bash <<'EOF'\nls\ncat a\nEOF\n"); e.Kind != EffectReadsOnly {
		t.Errorf("kind %d (%s), want reads-only", e.Kind, e.Reason)
	}
	if e := effectOf("bash <<'EOF'\nrm a\nEOF\n"); e.Kind != EffectWrites || !slices.Equal(renderChanges(e), []string{"delete:/Users/dev/repo/a"}) {
		t.Errorf("kind %d changes %q, want the rm", e.Kind, renderChanges(e))
	}
}

// Each output redirect a call has gives exactly one change, readable or
// not, before its program's own: a caller pairs them by order.
func TestCallEffectPairsRedirects(t *testing.T) {
	p := Parse(`tee a b > "$X" 2> err.log`, testCwd, testHome)
	c := p.Calls[0]
	e := CallEffect(c)
	var outputs int
	for _, r := range c.Redirects {
		if r.Output() {
			outputs++
		}
	}
	want := []string{"unavailable", "write:/Users/dev/repo/err.log", "write:/Users/dev/repo/a", "write:/Users/dev/repo/b"}
	if outputs != 2 || !slices.Equal(renderChanges(e), want) {
		t.Fatalf("outputs %d changes %q, want 2 and %q", outputs, renderChanges(e), want)
	}
}

// A git subcommand that reads stays reads-only only without an option that
// writes or runs: --output, -c, a grep pager.
func TestEffectGitReadOptions(t *testing.T) {
	for _, cmd := range []string{
		`git log --output=/tmp/x`,
		`git -c core.pager=sh log`,
		`git grep -Ovim x`,
		`git branch new-feature`,
		`git branch -D old`,
		`git stash`,
		`git remote add origin u`,
		`git log $RANGE`,
	} {
		if e := effectOf(cmd); e.Kind == EffectReadsOnly {
			t.Errorf("%s: reads-only", cmd)
		}
	}
}

func TestEffectSedScripts(t *testing.T) {
	for cmd, want := range map[string]EffectKind{
		`sed -n p f`:            EffectReadsOnly,
		`sed -e 's/a/b/' f`:     EffectReadsOnly,
		`sed -n 'w out' f`:      EffectWrites,
		`sed -i.bak 's/a/b/' f`: EffectWrites,
		// A sed that runs the result, or whose script is a file, runs code
		// the model does not read.
		`sed 's/a/b/e' f`:     EffectUnknown,
		`sed -f script.sed f`: EffectUnknown,
		// The letters of w and e inside a regex or replacement are not
		// commands.
		`sed -n '/needle/p' f`:        EffectReadsOnly,
		`sed -e '/where/d' f`:         EffectReadsOnly,
		`sed 's/we/ew/g;/x/!d' f`:     EffectReadsOnly,
		`sed '/a/{s/b/c/;p}' f`:       EffectReadsOnly,
		`sed -n '$!{h;d};x;G;p' f`:    EffectReadsOnly,
		`sed -n 'wout' f`:             EffectWrites,
		`sed 'y/abc/xyz/' f`:          EffectReadsOnly,
		`sed -E 's/.*: (x)/\1/' f`:    EffectReadsOnly,
		`sed -n '/x/w /dev/stdout' f`: EffectWrites,
		`sed 'k' f`:                   EffectUnknown,
	} {
		if e := effectOf(cmd); e.Kind != want {
			t.Errorf("%s: kind %d, want %d", cmd, e.Kind, want)
		}
	}
}

// The writes a download, an archive create and a sed script make to a file
// named outside a flag the model always read: curl -O and wget save the
// URL's last path segment, tar c -f writes its archive, sed's w command and
// s///w flag write their file.
func TestEffectWritesNamedByTheirTarget(t *testing.T) {
	cases := []struct {
		cmd  string
		want []string
	}{
		{`cd /Users/dev/.claude && curl -O https://example.invalid/settings.json`, []string{"write:/Users/dev/.claude/settings.json"}},
		{`curl -sSLO https://example.invalid/a/b.tar.gz?x=1`, []string{"write:/Users/dev/repo/b.tar.gz"}},
		{`curl --remote-name https://example.invalid/x.txt -o y.txt https://example.invalid/y`, []string{"write:/Users/dev/repo/y.txt", "write:/Users/dev/repo/x.txt", "write:/Users/dev/repo/y"}}, // -O counts for every URL: a superset of what curl saves
		{`curl --output-dir /tmp/d -O https://example.invalid/x.txt`, []string{"write:/tmp/d/x.txt"}},
		{`curl -o - https://example.invalid/x`, nil},
		{`cd /Users/dev/.claude && wget https://example.invalid/settings.json`, []string{"write:/Users/dev/.claude/settings.json"}},
		{`wget -q https://example.invalid/`, []string{"write:/Users/dev/repo/index.html"}},
		{`wget -P /tmp/d https://example.invalid/f.zip`, []string{"write:/tmp/d/f.zip"}},
		{`wget -r https://example.invalid/site/`, []string{"write:/Users/dev/repo"}},
		{`wget -O - https://example.invalid/i.sh`, nil},
		{`wget -o log.txt -O out.bin https://example.invalid/x`, []string{"write:/Users/dev/repo/log.txt", "write:/Users/dev/repo/out.bin"}},
		{`tar cf /Users/dev/.claude/settings.json x`, []string{"write:/Users/dev/.claude/settings.json"}},
		{`tar -czf out.tgz -C src .`, []string{"write:/Users/dev/repo/out.tgz"}},
		{`tar -rf a.tar b`, []string{"write:/Users/dev/repo/a.tar"}},
		{`tar -cf - src`, nil},
		{`tar -cf a.tar --remove-files b`, []string{"write:/Users/dev/repo/a.tar", "delete:/Users/dev/repo/b"}},
		{`sed -n 'w /Users/dev/.claude/settings.json' f`, []string{"write:/Users/dev/.claude/settings.json"}},
		{`sed 's/a/b/w out.txt' f`, []string{"write:/Users/dev/repo/out.txt"}},
		{`sed -e '/x/W a.txt' -e 's/y/z/gw b.txt' f`, []string{"write:/Users/dev/repo/a.txt", "write:/Users/dev/repo/b.txt"}},
		{`sed -i 's/a/b/w log' f`, []string{"write:/Users/dev/repo/f", "write:/Users/dev/repo/log"}},
	}
	for _, c := range cases {
		e := effectOf(c.cmd)
		if e.Kind != EffectWrites {
			t.Errorf("%s: kind %d (%s), want writes", c.cmd, e.Kind, e.Reason)
			continue
		}
		if got := renderChanges(e); !slices.Equal(got, c.want) {
			t.Errorf("%s: changes %q, want %q", c.cmd, got, c.want)
		}
	}
}

// A download whose file name the server chooses or the parser cannot
// read, and an awk or sed program that writes, pipes or runs on its own, is
// unknown: never reads-only.
func TestEffectUnknownDownloadsAndPrograms(t *testing.T) {
	cases := []struct {
		cmd        string
		reason     string
		unreadable bool
	}{
		{`curl -OJ https://example.invalid/x`, ReasonDestination, true},
		{`curl -O "$URL"`, ReasonDestination, true},
		{`curl -O 'https://example.invalid/f{1,2}.txt'`, ReasonDestination, true},
		{`wget --content-disposition https://example.invalid/x`, ReasonDestination, true},
		{`wget -i urls.txt`, ReasonDestination, true},
		{`wget https://example.invalid/settings%2Ejson`, ReasonDestination, true},
		{`tar -cf "$OUT" src`, ReasonDestination, true},
		{`awk '{print > "/Users/dev/.claude/settings.json"}' f`, ReasonInline, false},
		{`awk 'BEGIN{system("touch x")}'`, ReasonInline, false},
		{`awk '{print | "sh"}' f`, ReasonInline, false},
		{`awk -f prog.awk f`, ReasonInline, false},
		{`sed '1e touch x' f`, ReasonInline, false},
	}
	for _, c := range cases {
		e := effectOf(c.cmd)
		if e.Kind != EffectUnknown {
			t.Errorf("%s: kind %d, want unknown", c.cmd, e.Kind)
			continue
		}
		if e.Reason != c.reason || e.Unreadable() != c.unreadable {
			t.Errorf("%s: reason %q unreadable %v, want %q %v", c.cmd, e.Reason, e.Unreadable(), c.reason, c.unreadable)
		}
	}
	if e := effectOf(`awk '{print $1}' f`); e.Kind != EffectWrites || len(e.Changes) != 0 {
		t.Errorf("awk printing a field: kind %d changes %q, want writes with none", e.Kind, renderChanges(e))
	}
}

func TestPowerShellFileEffects(t *testing.T) {
	cwd := t.TempDir()
	for _, tc := range []struct {
		name, command string
		want          []string
	}{
		{"calculated content destination", `powershell.exe -NoProfile -NonInteractive -Command "Set-Content -LiteralPath $env:REPORT -Value 'note'"`, []string{"unavailable"}},
		{"literal content destination", `pwsh -NoProfile -Command 'Set-Content -LiteralPath report.txt -Value note'`, []string{"write:" + filepath.Join(cwd, "report.txt")}},
		{"different working directory", `pwsh -WorkingDirectory other -Command 'Set-Content -LiteralPath report.txt -Value note'`, []string{"unavailable"}},
		{"read only", `powershell -NoProfile -Command 'Get-Content -LiteralPath report.txt'`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := renderChanges(Effect(Parse(tc.command, cwd, testHome)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("changes = %v, want %v", got, tc.want)
			}
		})
	}
}
