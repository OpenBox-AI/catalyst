package celcheck

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

// A gap in the history never reads as proof that something did not happen.
// What the kept calls prove by themselves is still decided.
func TestHistoryGapIsDecidedOnlyByWhatIsKnown(t *testing.T) {
	const yes, no, gap = "yes", "no", "gap"
	kept := []checkinput.Call{{Tool: "Bash", Kind: "command", Target: "go test"}, {Tool: "Read", Kind: "read", Target: "docs/a.md"}}
	lost := append([]checkinput.Call{checkinput.UnknownCalls()}, kept...)
	hidden := append([]checkinput.Call{checkinput.UnknownTarget("Bash", "command")}, kept...)
	for _, c := range []struct {
		expr               string
		kept, lost, hidden string
	}{
		{`history_has("command", "go test")`, yes, yes, yes},
		{`history_has("command", "npm test")`, no, gap, gap},
		{`!history_has("command", "npm test")`, yes, gap, gap},
		{`history_has("read", "src/**")`, no, gap, no},
		{`session.history.exists(h, h.target.startsWith("go test"))`, yes, yes, yes},
		{`!session.history.exists(h, h.kind == "command" && h.target.contains("npm test"))`, yes, gap, gap},
		{`session.history.all(h, h.kind == "read")`, no, no, no},
		{`session.history.all(h, h.kind != "fetch")`, yes, gap, yes},
		{`session.history.exists_one(h, h.kind == "read")`, yes, gap, yes},
		{`session.history.filter(h, h.kind == "read").size() > 0`, yes, gap, yes},
		{`session.history.exists(h, h.kind == "fetch" && h.target.contains("x"))`, no, gap, no},
		{`session.history.map(h, h.target).size() > 5`, no, gap, gap},
		{`session.history[session.history.size() - 1].kind == "read"`, yes, gap, yes},
		{`session.history[0].target == "go test"`, yes, gap, gap},
		{`session.history == []`, no, gap, gap},
		{`session.history.exists(h, h == session.history[0])`, yes, gap, gap},
		{`session.history[0] in session.history`, yes, gap, gap},
		{`session.history.size() == 0`, no, gap, no},
		{`session.history.size() < 3`, yes, gap, no},
		{`action.kind == "fetch" && session.history.exists(h, h.kind == "fetch")`, no, no, no},
	} {
		chk, err := Compile(c.expr)
		if err != nil {
			t.Fatalf("%s: %v", c.expr, err)
		}
		for name, h := range map[string]struct {
			calls []checkinput.Call
			want  string
		}{"kept": {kept, c.kept}, "lost": {lost, c.lost}, "hidden": {hidden, c.hidden}} {
			got := no
			res := chk.Eval(call(t, t.TempDir(), "Bash", "git commit", nil, checkinput.Session{History: h.calls}))
			if res.Err != nil {
				got = gap
			} else if res.Breaks {
				got = yes
			}
			if got != h.want {
				t.Errorf("%s over %s calls: %s, want %s", c.expr, name, got, h.want)
			}
		}
	}
}

// A call with no result neither satisfies a rule nor proves that nothing ran.
func TestRunningCallIsNeitherProofNorAbsence(t *testing.T) {
	running := []checkinput.Call{{Tool: "Bash", Kind: "command", Target: "go test"}}
	for expr, want := range map[string]error{
		`!history_has("command", "go test")`:    ErrHistoryRunning,
		`history_has("command", "go test")`:     ErrHistoryRunning,
		`history_has("command", "npm test")`:    nil,
		`session.history.size() == 1`:           ErrHistoryRunning,
		`history_has("", "docs/a.md")`:          nil,
		`action.command.startsWith("git push")`: nil,
	} {
		c := call(t, t.TempDir(), "Bash", "git commit", nil, checkinput.Session{History: []checkinput.Call{{Tool: "Read", Kind: "read", Target: "docs/a.md"}}})
		c.Running = running
		if res := eval(t, expr, c); res.Err != want {
			t.Errorf("%s: %+v, want %v", expr, res, want)
		}
	}
}

// A failed call satisfies no rule, and still counts against one.
func TestFailedCallIsNoProofOfSuccess(t *testing.T) {
	failed := checkinput.Call{Tool: "Bash", Kind: "command", Target: "go test"}.AsFailed()
	passed := checkinput.Call{Tool: "Bash", Kind: "command", Target: "go test"}
	unread := checkinput.Call{Tool: "Read", Kind: "read", Target: "docs/a.md"}.AsFailed()
	const needsTest, afterTest, needsRead = `!history_has("command", "go test")`, `history_has("command", "go test")`, `!history_has("read", "docs/a.md")`
	for name, c := range map[string]struct {
		expr, tool, target string
		calls              []checkinput.Call
		breaks, onlyFailed bool
	}{
		"required run failed":             {needsTest, "Bash", "git commit", []checkinput.Call{failed}, true, true},
		"required run passed":             {needsTest, "Bash", "git commit", []checkinput.Call{passed}, false, false},
		"passed after a failure":          {needsTest, "Bash", "git commit", []checkinput.Call{failed, passed}, false, false},
		"never ran":                       {needsTest, "Bash", "git commit", nil, true, false},
		"forbidden after a failed run":    {afterTest, "Bash", "git commit", []checkinput.Call{failed}, true, false},
		"unrelated failure":               {needsTest, "Bash", "git commit", []checkinput.Call{unread, passed}, false, false},
		"edit that repairs failing tests": {needsTest, "Write", "a.go", []checkinput.Call{failed}, false, false},
		"edit after a read that failed":   {needsRead, "Write", "a.go", []checkinput.Call{unread}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			in := call(t, t.TempDir(), c.tool, c.target, nil, checkinput.Session{History: c.calls})
			if c.tool == "Write" {
				in.Input.Action.Kind = checkinput.KindChange
			}
			if res := eval(t, c.expr, in); res.Err != nil || res.Breaks != c.breaks || res.OnlyFailed != c.onlyFailed {
				t.Errorf("%+v, want breaks %t, only failed %t", res, c.breaks, c.onlyFailed)
			}
		})
	}
}

// A failed line proves none of its commands, and a later line that passed does.
func TestFailedLineIsNoProofOfItsCommands(t *testing.T) {
	line := checkinput.Call{Tool: "Bash", Kind: "command", Target: "cd app && go test ./..."}
	for name, c := range map[string]struct {
		calls  []checkinput.Call
		breaks bool
	}{
		"failed":                 {[]checkinput.Call{line.AsFailed()}, true},
		"passed":                 {[]checkinput.Call{line}, false},
		"passed after a failure": {[]checkinput.Call{line.AsFailed(), line}, false},
	} {
		t.Run(name, func(t *testing.T) {
			res := eval(t, tests, call(t, t.TempDir(), "Bash", "cd app && git commit -m x", nil, checkinput.Session{History: c.calls}))
			if res.Err != nil || res.Breaks != c.breaks {
				t.Errorf("%+v, want breaks %t", res, c.breaks)
			}
		})
	}
}

const (
	tests  = `command_matches("^git commit") && !session.history.exists(h, h.kind == "command" && h.target.startsWith("go test"))`
	holds  = `command_matches("^git commit") && !session.history.exists(h, h.target.contains("go test"))`
	maybe  = "tests, for a command that may have run"
	tested = `command_matches("^git commit") && session.history.exists(h, h.kind == "command" && h.target.startsWith("go test"))`
	pushed = `command_matches("^git commit") && session.history.exists(h, h.target.matches("^git push"))`
)

// An earlier command line counts as each command in it, for a check that asks
// whether some call exists, and so do the commands before one in its own line.
func TestHistoryCountsTheCommandsOfALine(t *testing.T) {
	for _, c := range []struct {
		expr, earlier, command string
		breaks                 bool
	}{
		{tests, `cd app && go test ./...`, `git commit -m x`, false},
		{tests, `cd app && go test ./...`, `cd app && git commit -m x`, false},
		{tests, `ls`, `go test ./... && git commit -m x`, false},
		{tests, `ls`, `git commit -m x && go test ./...`, true},
		{tests, `ls`, `cd app && git commit -m x`, true},
		{tests, `echo "go test"`, `git commit -m x`, true},
		{tests, `go test ./...`, `git commit -m x`, false},
		{pushed, `cd app && git -C . push`, `git commit -m x`, true},
		{pushed, `ls`, `git push; git commit -m x`, true},
		{pushed, `ls`, `git commit -m x; git push`, false},
		// A spelling without the options is no call that lacked them.
		{`command_matches("^git commit") && session.history.exists(h, h.target.contains("npm install") && !h.target.contains("--ignore-scripts"))`,
			`npm --ignore-scripts install`, `git commit -m x`, false},
		{`command_matches("^git commit") && session.history.exists(h, h.target.contains("npm install") && h.target.contains("--ignore-scripts") == false)`,
			`npm --ignore-scripts install`, `git commit -m x`, false},
		// A command that may not have run has the benefit of the doubt.
		{maybe, `false && go test ./...`, `git commit -m x`, false},
		{maybe, `false && true && go test ./...`, `git commit -m x`, false},
		{maybe, `exit 0; go test ./...`, `git commit -m x`, false},
		{maybe, `exec ls; go test ./...`, `git commit -m x`, false},
		{maybe, `eval 'exit 0'; go test ./...`, `git commit -m x`, false},
		{maybe, `command exit 0; go test ./...`, `git commit -m x`, false},
		{maybe, `f() { exit 0; }; f; go test ./...`, `git commit -m x`, false},
		{maybe, `f() { return 0; }; f; go test ./...`, `git commit -m x`, false},
		{maybe, `for i in 1 2; do nc -z localhost 1 && break; done; go test ./...`, `git commit -m x`, false},
		{maybe, `{ make gen || exit 1; } 2>&1 | tee log; go test ./...`, `git commit -m x`, false},
		{maybe, `{ sleep 1; exit 0; } & go test ./...`, `git commit -m x`, false},
		{tests, `bash -c 'exit 0'; go test ./...`, `git commit -m x`, false},
		{tests, `ls`, `c() { git commit -m x; }; ls && c`, true},
		{maybe, `xargs env -S 'go test' < /dev/null`, `git commit -m x`, false},
		{maybe, `xargs eval 'go test' < /dev/null`, `git commit -m x`, false},
		{holds, `ls`, `bash -c 'go test ./...'; git commit -m x`, false},
		{maybe, `a() { die; }; die() { exit 1; }; a; go test ./...`, `git commit -m x`, false},
		{maybe, `\exit 0; go test ./...`, `git commit -m x`, false},
		{maybe, `'exit' 0; go test ./...`, `git commit -m x`, false},
		{maybe, `command -- exit; go test ./...`, `git commit -m x`, false},
		{maybe, `/bin/false && go test ./...`, `git commit -m x`, false},
		{maybe, `set -e; make gen; go test ./...`, `git commit -m x`, false},
		{maybe, `bash -nc 'go test ./...'`, `git commit -m x`, false},
		{tests, `export A=1; go test ./... 2>&1 | tail -5`, `git commit -m x`, false},
		{tests, `ls`, "go test ./... && git commit -m \"$(cat <<'EOF'\nx\nEOF\n)\"", false},
		{maybe, `test -f x && go test ./...`, `git commit -m x`, false},
		{maybe, `! ls && go test ./...`, `git commit -m x`, false},
		{tests, `cd app && mkdir -p out && go test ./...; ls`, `git commit -m x`, false},
		{tests, `ls`, `npm ci && go test ./... && git add . && git commit -m x`, false},
		{tests, `ls`, `npm ci && (go test ./... && git commit -m x)`, false},
		{tests, `go test ./... && npm test`, `git commit -m x`, false},
		{maybe, `mkdir out && go test ./...`, `git commit -m x`, false},
		{maybe, `printf x > /no/such && go test ./...`, `git commit -m x`, false},
		{tests, `[[ -n "$CI" ]]; go test ./...`, `git commit -m x`, false},
		{tests, `ls`, `[[ -d app ]] && go test ./... && git commit -m x`, false},
		{tests, `ls`, `((i=1)); go test ./... && git commit -m x`, false},
		{tests, `ls`, `git add . && git commit -m x && go test ./...`, true},
		{pushed, `ls`, `git add . && git commit -m x && git push`, false},
		{maybe, `OUT=$(make gen) && go test ./...`, `git commit -m x`, false},
		{tests, `OUT=1 && go test ./...`, `git commit -m x`, false},
		{maybe, `: ${X:?unset}; go test ./...`, `git commit -m x`, false},
		{maybe, `cd "${X:?unset}" && go test ./...`, `git commit -m x`, false},
		{`command_matches("^git commit") && !session.history.exists(h, h.target.matches("^(make|npm) test"))`, `make -n test`, `git commit -m x`, true},
		{`command_matches("^git commit") && !session.history.exists(h, h.target.matches("^(make|npm) test"))`, `npm --help test`, `git commit -m x`, true},
		{`command_matches("^git commit") && !session.history.exists(h, h.target.matches("^(make|npm) test"))`, `npm -s test`, `git commit -m x`, false},
		{tests, `ls`, `npm ci && go test ./... && (git add . && git commit -m x)`, false},
		{tests, `ls`, `npm ci && go test ./... && { git add . && git commit -m x; }`, false},
		{tests, `ls`, `(npm ci && go test ./...) && git add . && git commit -m x`, false},
		{tests, `ls`, `set -e; git commit -m x; go test ./...`, true},
		{tests, `ls`, `bash -c 'git commit -m x; go test ./...'`, true},
		{pushed, `ls`, `if x; then git commit -m x; fi; git push`, false},
		{maybe, `declare -F nofn && go test ./...`, `git commit -m x`, false},
		{tests, `export A=1 && go test ./...`, `git commit -m x`, false},
		{tests, `go test ./... | tee log`, `git commit -m x`, false},
		{tests, `ls`, `go test ./... | tee log; git commit -m x`, false},
		{`command_matches("^git commit") && !session.history.exists(h, h.target.matches("^(make|npm) test"))`, `npm -v test`, `git commit -m x`, true},
		{`command_matches("^git commit") && !session.history.exists(h, h.target.matches("^(make|npm) test"))`, `npm $X test`, `git commit -m x`, false},
		{`command_matches("^git commit") && !session.history
			.exists(h, h.target.matches("^cat .bash_history|^go test"))`, `cd app && go test ./...`, `git commit -m x`, false},
		{maybe, `[[ -n ${X:?} ]]; go test ./...`, `git commit -m x`, false},
		{maybe, `echo ${X:-${Y:?a}}; go test ./...`, `git commit -m x`, false},
		{tests, `go test ./... && echo ${X:?}`, `git commit -m x`, false},
		{`command_matches("^git commit") && !session.history.exists(h, h.target.matches("^bash -c"))`, `ls none | xargs -r bash -c 'npm test'`, `git commit -m x`, false},
		{maybe, `setopt errexit; make gen; go test ./...`, `git commit -m x`, false},
		{tests, `setopt nonomatch; go test ./...`, `git commit -m x`, false},
		{tests, `setopt localoptions no_rc_quotes; go test ./...`, `git commit -m x`, false},
		{tests, `emulate -L zsh -o extendedglob; go test ./...`, `git commit -m x`, false},
		{maybe, `setopt -o nounset; go test ./...`, `git commit -m x`, false},
		{tests, `emulate -L zsh; go test ./...`, `git commit -m x`, false},
		{maybe, `setopt -eu; go test ./...`, `git commit -m x`, false},
		{maybe, `setopt -m 'e*it'; go test ./...`, `git commit -m x`, false},
		{maybe, `setopt noclobber; go test ./... > log`, `git commit -m x`, false},
		{maybe, `emulate -L zsh -o ERR_EXIT; go test ./...`, `git commit -m x`, false},
		{maybe, `bye; go test ./...`, `git commit -m x`, false},
		{maybe, `true && exit 0; go test ./...`, `git commit -m x`, false},
		{maybe, `{ echo; exit; }; go test ./...`, `git commit -m x`, false},
		{maybe, `find . -name none -exec go test {} ';'`, `git commit -m x`, false},
		{maybe, `ls none | xargs -r go test`, `git commit -m x`, false},
		{maybe, `(exit 0); go test ./...`, `git commit -m x`, false},
		{tests, `false && bash -c "$CMD"`, `git commit -m x`, true},
		{`command_matches("^git commit") && !session.history.exists(h, ["^go test", "^make test"].exists(p, h.target.matches(p)))`, `cd app && go test ./...`, `git commit -m x`, false},
		{`command_matches("^git commit") && !session.history.exists(h, h.kind in ["command"] && h.target.matches("^go test"))`, `cd app && go test ./...`, `git commit -m x`, false},
		{maybe, `for d in $(ls none); do go test $d; done`, `git commit -m x`, false},
		{maybe, `f() { go test ./...; }`, `git commit -m x`, false},
		{maybe, `if false; then go test ./...; fi`, `git commit -m x`, false},
		{tests, `(cd app && go test ./...)`, `git commit -m x`, false},
		{`!action.changes.exists(c, !c.path.startsWith("docs/")) && !session.history.exists(h, h.target.startsWith("go test"))`, `cd app && go test ./...`, `ls`, false},
		{tests, `ls`, `go test ./... || exit 1; git commit -m x`, false},
		{`session.history.size() == 1`, `cd app && go test ./...`, `ls && pwd`, true},
		{`session.history.exists_one(h, h.kind == "command")`, `cd app && go test ./...`, `ls && pwd`, true},
	} {
		history := []checkinput.Call{{Tool: "Bash", Kind: "command", Target: c.earlier}}
		if c.expr == maybe {
			// Neither the rule that asks for it nor the one against it breaks.
			if res := eval(t, tested, call(t, t.TempDir(), "Bash", c.command, nil, checkinput.Session{History: history})); res != (Result{}) {
				t.Errorf("%q counts as run: %+v", c.earlier, res)
			}
			c.expr = tests
		}
		if res := eval(t, c.expr, call(t, t.TempDir(), "Bash", c.command, nil, checkinput.Session{History: history})); res.Err != nil || res.Breaks != c.breaks {
			t.Errorf("%s\n%q then %q: %+v, want breaks %t", c.expr, c.earlier, c.command, res, c.breaks)
		}
	}
}

// A check that sees one entry for a line holds nothing where the commands before
// one in its own line could be what it asks for.
func TestHistoryOfTheSameLineInOtherChecks(t *testing.T) {
	for _, expr := range []string{
		`command_matches("^git commit") && !session.history.exists(h, h.target.matches("^go test") && !h.target.contains("-short"))`,
		`command_matches("^git commit") && session.history.filter(h, h.target.matches("^go test")).size() == 0`,
	} {
		for command, want := range map[string]Result{
			`go test ./... && git commit -m x`: {},
			`cd app && git commit -m x`:        {Breaks: true},
			`cd app && git status`:             {},
			`git commit -m x`:                  {Breaks: true},
		} {
			if res := eval(t, expr, call(t, t.TempDir(), "Bash", command, nil, checkinput.Session{})); res != want {
				t.Errorf("%s\n%q: %+v, want %+v", expr, command, res, want)
			}
		}
	}
	// What runs first is not known, and holds nothing.
	written := `command_matches("^git commit") && session.history.filter(h, h.target.matches("^\\./gradlew test")).size() == 0`
	for command, expr := range map[string]string{
		`go test ./... & git commit -m x`:                                                tests,
		`coproc go test ./...; git commit -m x`:                                          tests,
		`bash -c 'go test ./...; git commit -m x'`:                                       holds,
		`flock l -c 'git commit -m x; go test ./...'`:                                    holds,
		`cd app || exit 1; go test ./...; git commit -m x`:                               tests,
		`for d in a b; do go test ./$d; git commit -m x; done`:                           tests,
		`flock l -c 'false && go test ./...'; flock l -c 'test -f x || git commit -m x'`: tests,
		`true || go test ./...; git commit -m x`:                                         tests,
		`if [ -d app ]; then go test ./... && git commit -m x; fi`:                       tests,
		`if [ -d app ]; then go test ./...; else git commit -m x; fi`:                    tests,
		`test -f x && go test ./...; git commit -m x`:                                    tests,
		`npm ci && (test -f x && go test ./...; git commit -m x)`:                        tests,
		`npm ci && go test ./... || true && git add . && git commit -m x`:                tests,
		`(npm ci && go test ./...; true) && git add . && git commit -m x`:                tests,
		`( ! (test -f x && go test ./...) ) && git commit -m x`:                          tests,
		`go test ./... | git commit -F -`:                                                tests,
		`t() { go test ./...; }; t && git commit -m x`:                                   tests,
		`for i in 1 2; do go test ./... && break; done; git commit -m x`:                 tests,
		`p() { git push; }; p; git commit -m x`:                                          pushed,
		`doCommit() { git commit -m x; }; go test ./... && doCommit`:                     tests,
		`c() { git commit -m x; }; c; go test ./...`:                                     tests,
		`c() { git commit -m x; }; if [ -d app ]; then go test ./... && c; fi`:           tests,
		`./gradlew test && git commit -m x`:                                              written,
	} {
		if res := eval(t, expr, call(t, t.TempDir(), "Bash", command, nil, checkinput.Session{})); res != (Result{}) {
			t.Errorf("%q: %+v", command, res)
		}
	}
	count := `command_matches("^git commit") && session.history.filter(h, h.target.contains("npm")).size() > 1`
	if res := eval(t, count, call(t, t.TempDir(), "Bash", `CI=1 npm --prefix a ci && git commit -m x`, nil, checkinput.Session{})); res != (Result{}) {
		t.Errorf("one npm command was counted as more: %+v", res)
	}
	pushes := `command_matches("^git commit") && session.history.filter(h, h.target.matches("^git push")).size() > 0`
	if res := eval(t, pushes, call(t, t.TempDir(), "Bash", `git push && git commit -m x`, nil, checkinput.Session{})); !res.Breaks {
		t.Errorf("a push in the same line: %+v", res)
	}
	if res := eval(t, pushes, call(t, t.TempDir(), "Bash", `test -f x && git push; git commit -m x`, nil, checkinput.Session{})); res != (Result{}) {
		t.Errorf("a push that may not have run: %+v", res)
	}
}

// A command that may have run also settles a check that a gap in the history
// leaves open, and never makes one break.
func TestDoubtInAHistoryWithAGap(t *testing.T) {
	gap := checkinput.UnknownTarget("Bash", "command")
	at := func(expr, earlier, command string) Result {
		history := []checkinput.Call{gap, {Tool: "Bash", Kind: "command", Target: earlier}}
		return eval(t, expr, call(t, t.TempDir(), "Bash", command, nil, checkinput.Session{History: history}))
	}
	for _, c := range [][2]string{{`test -f x && go test ./...`, `git commit -m x`}, {`ls`, `test -f x && go test ./...; git commit -m x`}} {
		if res := at(tests, c[0], c[1]); res != (Result{}) {
			t.Errorf("%q: %+v", c, res)
		}
	}
	for _, c := range [][2]string{{`test -f x && git push`, `git commit -m x`}, {`ls`, `test -f x && git push; git commit -m x`}} {
		if res := at(pushed, c[0], c[1]); res.Breaks || !errors.Is(res.Err, ErrHistoryGap) {
			t.Errorf("%q: %+v", c, res)
		}
	}
}

// Long lines and histories are bounded: what is left out makes the check an
// error where it could decide, never a block and never a pass.
func TestCommandsOfLongLinesAreBounded(t *testing.T) {
	at := func(command string, history ...string) Result {
		var h []checkinput.Call
		for _, target := range history {
			h = append(h, checkinput.Call{Tool: "Bash", Kind: "command", Target: target})
		}
		start := time.Now()
		res := eval(t, tests, call(t, t.TempDir(), "Bash", command, nil, checkinput.Session{History: h}))
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("%.40q took %v", command, took)
		}
		return res
	}
	long := slices.Repeat([]string{strings.Repeat("cd a && ls; ", 340)}, 198)
	if res := at("git commit -m x", append([]string{"cd app && go test ./..."}, long...)...); !errors.Is(res.Err, ErrCostLimit) {
		t.Errorf("an old test run past the limit: %+v", res)
	}
	byTool := strings.Replace(tests, `h.kind == "command"`, `h.tool == "Bash"`, 1)
	var h []checkinput.Call
	for _, target := range append([]string{"cd app && go test ./..."}, long...) {
		h = append(h, checkinput.Call{Tool: "Bash", Kind: "command", Target: target})
	}
	if res := eval(t, byTool, call(t, t.TempDir(), "Bash", "git commit -m x", nil, checkinput.Session{History: h})); !errors.Is(res.Err, ErrCostLimit) {
		t.Errorf("an old test run past the limit, by tool: %+v", res)
	}
	// Commands that may not have run push no other out.
	h = []checkinput.Call{{Tool: "Bash", Kind: "command", Target: "cd app && git push"}}
	for range 150 {
		h = append(h, checkinput.Call{Tool: "Bash", Kind: "command", Target: "if x; then " + strings.Repeat("sudo b; ", 20) + "fi"})
	}
	if res := eval(t, pushed, call(t, t.TempDir(), "Bash", "git commit -m x", nil, checkinput.Session{History: h})); !res.Breaks {
		t.Errorf("an old push behind commands that may have run: %+v", res)
	}
	if res := at("git commit -m x", append(long, "cd app && go test ./...")...); res.Err != nil || res.Breaks {
		t.Errorf("a recent test run: %+v", res)
	}
	for _, line := range []string{"nvm use 20;cd a;unset A;npm install;", "(git commit -m x;", "exit;", "{ cd b;git commit;} <a;", "cat a | git commit;"} {
		start := time.Now()
		command := strings.Repeat(line, 100<<10/len(line))
		eval(t, `command_matches("^(npm install|git commit)") && !command_matches("^nvm use 1") && !command_matches("x y")`, call(t, t.TempDir(), "Bash", command, nil, checkinput.Session{}))
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("%s, repeated, took %v", line, took)
		}
		t.Log(line, time.Since(start))
	}
	if res := at("git status", long...); res.Err != nil || res.Breaks {
		t.Errorf("another command: %+v", res)
	}
	many := checkinput.Session{History: slices.Repeat([]checkinput.Call{{Tool: "Bash", Kind: "command", Target: "ls"}}, checkinput.MaxHistory)}
	if res := eval(t, `["npm install", "yarn add"].exists(p, command_matches("^" + p))`, call(t, t.TempDir(), "Bash", strings.Repeat("echo a; ", 600), nil, many)); res != (Result{}) {
		t.Errorf("a check without the history: %+v", res)
	}
	shell := `command_matches("^git push") && session.history.exists(h, h.target.matches("^bash -c"))`
	if res := eval(t, shell, call(t, t.TempDir(), "Bash", "bash -c '[[ -f x ]]'; git push", nil, checkinput.Session{})); !res.Breaks {
		t.Errorf("a shell that runs no command: %+v", res)
	}
	began := time.Now()
	eval(t, `command_matches("^rm\\b") && !command_matches("x") && !command_matches("(target|out)/") && !command_matches("(?i)--dry-run")`, call(t, t.TempDir(), "Bash", strings.Repeat("rm x;", 25_000), nil, checkinput.Session{}))
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("many commands under the rule took %v", took)
	}
	t.Log("many commands", time.Since(began))
	for _, line := range []string{strings.Repeat("a|", 50_000) + "a", strings.Repeat("a && (", 8_000) + "ls" + strings.Repeat(")", 8_000), strings.Repeat("{ ", 10_000) + "ls;" + strings.Repeat(" }; ", 10_000), "npm " + strings.Repeat("-z b ", 20_000), strings.Repeat("cd a && ", 4_000) + "ls"} {
		began := time.Now()
		eval(t, `command_matches("^npm install")`, call(t, t.TempDir(), "Bash", line, nil, checkinput.Session{}))
		if took := time.Since(began); took > 20*time.Second {
			t.Errorf("%.20q took %v", line, took)
		}
		t.Logf("%.20q took %v", line, time.Since(began))
	}
	// The same for a pattern that the check puts together.
	computed := `["git commit"].exists(p, command_matches("^" + p)) && !command_matches("--amend") && !session.history.exists(h, h.kind == "command" && h.target.matches("^go test"))`
	later := `session.history.exists(h, h.target.matches("^git push")) && ["git commit"].exists(p, command_matches("^" + p))`
	full := checkinput.Session{}
	for range checkinput.MaxHistory {
		full.History = append(full.History, checkinput.Call{Tool: "Bash", Kind: "command", Target: strings.Repeat("cd a && ls; ", 10)})
	}
	if res := eval(t, computed, call(t, t.TempDir(), "Bash", strings.Repeat("ls a; ", 300), nil, checkinput.Session{})); res.Err != nil || res.Breaks {
		t.Errorf("a long line without a commit: %+v", res)
	}
	if res := eval(t, later, call(t, t.TempDir(), "Bash", "git push; git commit -m x", nil, checkinput.Session{})); !res.Breaks {
		t.Errorf("a commit after a push in one line: %+v", res)
	}
	start := time.Now()
	if res := eval(t, computed, call(t, t.TempDir(), "Bash", strings.Repeat("git commit --amend; ", 1000), nil, full)); !errors.Is(res.Err, ErrCostLimit) {
		t.Errorf("a long line over a long history: %+v", res)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("a long line over a long history took %v", took)
	}
	// A push that only the commands past the limit come after.
	late := strings.Repeat("git commit -m x; ", 60) + "git push; git commit -m y"
	if res := eval(t, pushed, call(t, t.TempDir(), "Bash", late, nil, checkinput.Session{})); !errors.Is(res.Err, ErrCostLimit) {
		t.Errorf("an earlier call past the limit: %+v", res)
	}
	if res := at("go test ./...;" + strings.Repeat("git commit -m x; ", 400)); !errors.Is(res.Err, ErrCostLimit) {
		t.Errorf("a line of many commits: %+v", res)
	}
}
