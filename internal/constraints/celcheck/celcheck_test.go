package celcheck

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

// call builds a call in a temp repo from raw changes.
func call(t testing.TB, root, tool, command string, changes []constraints.FileChange, s checkinput.Session) Call {
	t.Helper()
	in := checkinput.Build(checkinput.Params{Tool: tool, RepoRoot: root, Changes: changes, Session: s})
	in.Action.Command = command
	return Call{Input: in, Root: root, Changes: changes}
}

func edit(root, rel string, added, removed []string) constraints.FileChange {
	p := filepath.Join(root, rel)
	return constraints.FileChange{Path: p, CanonicalPath: p, Op: constraints.OpEdit, Added: added, Removed: removed, Coverage: constraints.CoverageFull}
}

func mustCompile(t testing.TB, expr string) *Checked {
	t.Helper()
	c, err := Compile(expr)
	if err != nil {
		t.Fatalf("Compile(%q): %v", expr, err)
	}
	return c
}

func eval(t testing.TB, expr string, c Call) Result {
	t.Helper()
	return mustCompile(t, expr).Eval(c)
}

func TestCompileRefusesTypeErrorsAndNonBool(t *testing.T) {
	for _, bad := range []string{
		`changed(1)`,
		`action.tool`,
		`size(action.changes)`,
		`action.nope == ""`,
		`unknown_fn("x")`,
		`now() > 1`,
		``,
		strings.Repeat("a", MaxExprBytes+1),
	} {
		if _, err := Compile(bad); err == nil {
			t.Errorf("Compile accepted %q", bad)
		}
	}
	if _, err := Compile(`has(action.tool)`); err == nil {
		t.Error("the has macro is not allowed")
	}
	for _, ok := range []string{
		`changed("example-backend/**")`,
		`action.changes.exists(c, c.path.startsWith("src/")) && !command_matches("^npm (i|install)\\b")`,
		`action.changes.all(c, c.added.size() < 100)`,
		`action.changes.filter(c, c.op == "delete").size() > 0`,
		`action.changes.map(c, c.path).exists_one(p, p == "go.mod")`,
		`action.command.lowerAscii().contains("rm -rf")`,
	} {
		if _, err := Compile(ok); err != nil {
			t.Errorf("Compile(%q): %v", ok, err)
		}
	}
}

func TestCompileCachesByExpression(t *testing.T) {
	a := mustCompile(t, `changed("x/**")`)
	b := mustCompile(t, `changed("x/**")`)
	if a != b {
		t.Fatal("the same expression must reuse its checked program")
	}
}

func TestCostLimitIsAnErrorNotABlock(t *testing.T) {
	root := t.TempDir()
	added := make([]string, 1500)
	for i := range added {
		added[i] = strings.Repeat("x", 200)
	}
	c := call(t, root, "Write", "", []constraints.FileChange{edit(root, "big.txt", added, nil)}, checkinput.Session{})
	r := eval(t, `action.changes.all(c, c.added.all(a, c.added.all(b, a == b)))`, c)
	if r.Err == nil || !errors.Is(r.Err, ErrCostLimit) || r.Breaks {
		t.Fatalf("cost overrun = %+v", r)
	}
	if r.Outcome() != OutcomeError {
		t.Fatalf("outcome = %s", r.Outcome())
	}
}

func TestHelpers(t *testing.T) {
	root := t.TempDir()
	backend := edit(root, "example-backend/src/app.ts", []string{"const color = '#ff0000'"}, []string{"old line"})
	front := edit(root, "example-fe/src/app.tsx", []string{"<div style={{color: 'rgb(1,2,3)'}} />"}, nil)
	sess := checkinput.Session{
		History:   []checkinput.Call{{Tool: "Read", Kind: checkinput.KindRead, Target: "docs/DEMO-12.md"}},
		TicketKey: "DEMO-12", TicketsRead: []string{"DEMO-12"}, FirstChange: true,
	}
	c := call(t, root, "Edit", "", []constraints.FileChange{backend, front}, sess)
	bash := call(t, root, "Bash", "npm install left-pad", nil, sess)
	cases := []struct {
		expr string
		c    Call
		want bool
	}{
		{`path_matches("example-backend/src/app.ts", "example-backend/**")`, c, true},
		{`path_matches("example-fe/x", "example-backend/**")`, c, false},
		{`changed("example-backend/**")`, c, true},
		{`changed("docs/**")`, c, false},
		{`changed_outside(["example-fe/**"])`, c, true},
		{`changed_outside(["example-fe/**", "example-backend/**"])`, c, false},
		{`added_matches("example-backend/**", "#[0-9a-f]{6}")`, c, true},
		{`added_matches("example-fe/**", "#[0-9a-f]{6}")`, c, false},
		{`removed_matches("**", "^old")`, c, true},
		{`removed_matches("**", "^new")`, c, false},
		{`command_matches("^npm (i|install)\\b")`, bash, true},
		{`command_matches("^yarn")`, bash, false},
		{`history_has("read", "docs/**")`, c, true},
		{`history_has("change", "docs/**")`, c, false},
		{`ticket_read()`, c, true},
		{`ticket_mentioned()`, c, true},
		{`token_violations("example-fe/**") > 0`, c, true},
		{`token_violations("docs/**") == 0`, c, true},
	}
	for _, tc := range cases {
		r := eval(t, tc.expr, tc.c)
		if r.Err != nil || r.Breaks != tc.want {
			t.Errorf("%s = %+v, want %v", tc.expr, r, tc.want)
		}
	}
	noTicket := call(t, root, "Edit", "", []constraints.FileChange{backend}, checkinput.Session{FirstChange: true})
	if r := eval(t, `ticket_read() || ticket_mentioned()`, noTicket); r.Err != nil || r.Breaks {
		t.Fatalf("no ticket = %+v", r)
	}
	unprovable := call(t, root, "Edit", "", []constraints.FileChange{backend}, checkinput.Session{TicketKey: "DEMO-1", ReadUnprovable: true})
	if r := eval(t, `!ticket_read()`, unprovable); r.Err == nil {
		t.Fatalf("an unprovable read must be an error, got %+v", r)
	}
}

// A change whose path is unknown makes a path helper an error unless some
// other change already decides it: a violation found wins.
func TestUnknownPathsAreErrorsUnlessDecided(t *testing.T) {
	root := t.TempDir()
	unknown := constraints.FileChange{Op: constraints.OpWrite, Coverage: constraints.CoverageUnavailable}
	only := call(t, root, "Write", "", []constraints.FileChange{unknown}, checkinput.Session{})
	if r := eval(t, `changed("x/**")`, only); r.Err == nil {
		t.Fatalf("unknown path = %+v", r)
	}
	both := call(t, root, "Write", "", []constraints.FileChange{unknown, edit(root, "x/a", nil, nil)}, checkinput.Session{})
	if r := eval(t, `changed("x/**")`, both); r.Err != nil || !r.Breaks {
		t.Fatalf("found violation must win = %+v", r)
	}
}

func TestDesignTokenAllowlistOverload(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "web", "globals.css"), []byte(":root { --brand: #ff0000; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok := call(t, root, "Edit", "", []constraints.FileChange{edit(root, "web/a.tsx", []string{`<p className="text-[#ff0000]" />`}, nil)}, checkinput.Session{})
	bad := call(t, root, "Edit", "", []constraints.FileChange{edit(root, "web/a.tsx", []string{`<p className="text-[#00ff00]" />`}, nil)}, checkinput.Session{})
	const expr = `token_violations("web/globals.css", ["**"], ["hex"]) > 0`
	if r := eval(t, expr, ok); r.Err != nil || r.Breaks {
		t.Fatalf("allowlisted token = %+v", r)
	}
	if r := eval(t, expr, bad); r.Err != nil || !r.Breaks {
		t.Fatalf("raw token = %+v", r)
	}
	if r := eval(t, `token_violations("web/missing.css", ["**"], ["hex"]) > 0`, bad); r.Err == nil {
		t.Fatalf("an unreadable allowlist is an error, got %+v", r)
	}
}

func TestScopedKeepsOnlyInRepoChangesUnderTheScope(t *testing.T) {
	root := t.TempDir()
	unknown := constraints.FileChange{Op: constraints.OpWrite, Coverage: constraints.CoverageUnavailable}
	outside := constraints.FileChange{Path: "/etc/hosts", CanonicalPath: "/etc/hosts", Op: constraints.OpWrite, Coverage: constraints.CoverageFull}
	c := call(t, root, "Write", "", []constraints.FileChange{edit(root, "src/api/a.ts", nil, nil), edit(root, "web/b.tsx", nil, nil), outside, unknown}, checkinput.Session{})
	s := c.Scoped([]string{"src/**"})
	if len(s.Changes) != 2 || len(s.Input.Action.Changes) != 2 || s.Input.Action.Changes[0].Path != "src/api/a.ts" || s.Input.Action.Changes[1].Path != "" {
		t.Fatalf("scoped = %+v", s.Input.Action.Changes)
	}
	if !c.Touches([]string{"docs/**"}) {
		t.Fatal("a change whose path is unknown touches every scope")
	}
	known := call(t, root, "Write", "", []constraints.FileChange{edit(root, "src/api/a.ts", nil, nil), outside}, checkinput.Session{})
	if !known.Touches([]string{"src/**"}) || known.Touches([]string{"docs/**"}) || known.Touches([]string{"**"}) && len(known.Scoped([]string{"**"}).Changes) != 1 {
		t.Fatal("Touches/Scoped is wrong for known paths")
	}
}
