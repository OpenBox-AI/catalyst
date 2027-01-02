package celcheck

import (
	"encoding/json"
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

// command_matches is asked about each command in the line, and the whole check
// is judged for one command at a time.
func TestCommandMatchesEachCommandInTheLine(t *testing.T) {
	const (
		npm    = `command_matches("^npm (i|install)\\b")`
		push   = `command_matches("^git push")`
		rm     = `command_matches("\\brm\\s+-rf\\b") && !command_matches("node_modules")`
		sudoRm = `command_matches("^rm ") && !command_matches("^sudo -u ci ")`
		inWeb  = `command_matches("^npm install") && !command_matches("^cd web && ")`
		gen    = `changed("gen/**") && !command_matches("^make gen")`
		venv   = `command_matches("pip install") && !command_matches("activate")`
		lists  = `["^npm install", "^yarn add"].exists(p, command_matches(p)) && !["^cd web"].exists(p, command_matches(p))`
		tee    = `command_matches("^go test") && !command_matches("tee")`
		either = `(action.tool == "Bash" && !command_matches("^make")) || command_matches("^npm install")`
		always = `action.kind == "command" && !command_matches("^ls")`
	)
	root := t.TempDir()
	for _, c := range []struct {
		expr, command string
		breaks        bool
	}{
		{npm, `npm install`, true},
		{npm, `npm i lodash`, true},
		{npm, `cd app && npm install`, true},
		{npm, `npm ci && npm install lodash`, true},
		{npm, `NODE_ENV=test npm install`, true},
		{npm, `npm --prefix app install`, true},
		{npm, `npm -C app --loglevel error install`, true},
		{npm, `bash -c 'npm install'`, true},
		{npm, `(cd app; npm  install)`, true},
		{npm, "npm \\\n  install", true},
		{npm, `env CI=1 npm i && ls`, true},
		{npm, `/usr/local/bin/npm install`, true},
		{npm, `echo "$(npm install)"`, true},
		{npm, `if true; then npm install; fi`, true},
		{npm, `find . -name app -exec npm install {} ';'`, true},
		{npm, "bash <<'EOF'\nnpm install\nEOF", true},
		{npm, `npm test`, false},
		{npm, `npm ci && npm test`, false},
		{npm, `npm --prefix install test`, false},
		{npm, `echo "npm install"`, false},
		{npm, `grep "npm install" README.md`, false},
		{npm, `git commit -m "npm install"`, false},
		{npm, `cd app && git commit -m "docs: npm install"`, false},
		{npm, "cat > README <<'EOF'\nnpm install\nEOF", false},
		{npm, `ls # npm install`, false},
		{push, `cd . && git push`, true},
		{push, `git -C . push`, true},
		{push, `sudo git push`, true},
		{push, `git  push`, true},
		{push, `cd a && GIT push`, true},
		{npm, `npm --omit dev install`, true},
		{`command_matches("^gh pr merge")`, `gh -R o/r pr merge 1`, true},
		{push, `git stash push && git log`, false},

		{npm, `npm --location global install x`, true},
		{npm, `npm --new-option value install x`, true},
		{npm, `npm --prefix="$APP" install`, true},
		{npm, `npm --if-present run install`, false},
		{npm, `npm -d view install`, false},
		{`(command_matches("^git commit") && changed("other/**")) || command_matches("^npm install")`, "git add . && git commit -F - <<'EOF'\nnpm install now runs ci\nEOF", false},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql <<'EOF'\nselect * from a LIMIT 1\nEOF\npsql -c 'select * from b'", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "cd a && psql <<'EOF'\nselect * from a LIMIT 1\nEOF", false},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql <<EOF\nselect * from $T LIMIT 1\nEOF\npsql <<'EOF'\nselect 1 LIMIT 1\nEOF", false},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "cat <<'EOF' | psql\nselect 2 LIMIT 1\nEOF\npsql <<'EOF'\nselect 1 LIMIT 1\nEOF", true}, // a piped here-document is not read
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql -c 'delete from b'; psql <<EOF\nselect $T\nEOF\npsql <<'EOF'\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql <<< 'delete from b'\npsql <<'EOF'\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "cat <<'EOF' | psql\ndelete from b\nEOF\npsql <<'EOF'\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql <<'EOF'\nEOF\npsql -c 'delete from b'\npsql <<'EOF'\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql src <<'EOF' | psql dst\nselect stmt from todo LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "cat <<'EOF' | { psql -c 'select 1 LIMIT 1'; psql -c 'delete from b'; }\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql -c 'select 1 LIMIT 1'; psql <<EOF\nselect * from a $LIMIT;\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql <<EOF\ndelete from $T\nEOF\npsql <<'EOF'\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql -c 'select 1 LIMIT 1'; { echo 'delete from b;'; cat <<'EOF'; } | psql\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql -c 'select 1 LIMIT 1'; cat <<'EOF' | bash -c 'tee log; psql -c \"delete from b\"'\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql -c 'select 1 LIMIT 1'; cat <<'EOF' < q.sql | psql\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^psql") && command_matches("DROP TABLE")`, "cd a && cat <<'EOF' > q.sql | psql\nDROP TABLE x\nEOF", false},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "cat <<'A' | psql\nselect 1 LIMIT 1\nA\ncat <<'B' | psql | tail -5\nselect 2 LIMIT 1\nB", false},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql -c 'select 1 LIMIT 1'; cat <<'EOF' | psql -c 'delete from b'\nselect 1 LIMIT 1\nEOF", true},
		{`command_matches("^mysql") && command_matches("from ` + "`users`" + `")`, "cd a && mysql <<EOF\ndelete from \\`users\\` where ts < $T\nEOF", true},
		{`command_matches("^psql") && command_matches("DROP TABLE")`, "cd a && psql -f /dev/fd/3 3<<'EOF'\nDROP TABLE x;\nEOF", true},
		{`command_matches("^psql") && command_matches("DROP TABLE")`, "cd a && psql <<'EOF' < more.sql\nDROP TABLE x;\nEOF", true},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql <<'EOF' < more.sql\nselect 1 LIMIT 1\nEOF\npsql -c 'delete from b'", true},
		{`command_matches("^psql") && !command_matches("where .+")`, "psql <<EOF\ndelete from a where id=1 and b=$B\nEOF", false},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql -c 'LIMIT'; psql 2<&- <<'EOF'\nselect 1 LIMIT 1\nEOF", false},
		{`command_matches("^psql") && command_matches("DROP TABLE") == true`, "cd a && psql <<'EOF' < more.sql\nDROP TABLE x;\nEOF", true},
		{`command_matches("^psql") && command_matches("(?m)^DROP TABLE")`, "cd a && psql <<-EOF\n\tDROP TABLE x;\n\tEOF", true},
		{`command_matches("^psql") && command_matches("DROP TABLE")`, "cd a && psql <<EOF\nDROP TABLE $T;\nEOF", true},
		{`command_matches("^psql") && command_matches("DROP TABLE")`, "psql 3<<'A' <<'EOF'\nx\nA\nDROP TABLE x;\nEOF", true},
		{`command_matches("^psql") && command_matches("DROP TABLE")`, "cd a && psql <<'EOF'\nDROP TABLE x;\nEOF", true},
		{`command_matches("^sudo npm install")`, `cd a; sudo npm --prefix app install`, true},
		{`command_matches("^python3? -m pip install")`, `cd a; python3 -m pip --quiet install x`, true},
		{npm, `cd a && sudo FOO=1 -u root npm install`, true},
		{npm, `cd a && sudo -n FOO=1 -E BAR=2 npm install`, true},
		{npm, `cd a && npm $FLAGS install`, true},
		{npm, `cd a && npm run $NAME install`, false},
		{`command_matches("^git push")`, `cd a && git $OPTS push`, true},
		{`command_matches("^rm -rf") && !command_matches("node_modules")`, `setsid rm -rf node_modules; rm -rf src`, true},
		{`command_matches("^rm -rf") && !command_matches("node_modules")`, `find . -name x -exec rm -rf node_modules ';' ; rm -rf src`, true},
		{`command_matches("^rm -rf") && !command_matches("node_modules")`, `fish -c 'rm -rf node_modules; rm -rf src'`, true},
		{`command_matches("^rm -rf") && !command_matches("node_modules")`, `find . -name node_modules -exec rm -rf {} +`, false},
		{npm, `bash --noprofile -c 'npm install'`, true},
		{npm, `bash -noprofile -c 'npm install'`, true},
		{npm, `bash -login -c 'npm install'`, true},
		{npm, `bash -noprofile -norc -c 'npm install'`, true},
		{npm, `bash --rcfile x -c 'npm install'`, true},
		{npm, `bash -c -- 'npm install'`, true},
		{npm, `bash -norc 'npm install'`, false},
		{npm, `cd a && sudo FOO=1 npm install`, true},
		{npm, `sudo -u root FOO="$X" BAR=2 npm install`, true},
		{`command_matches("^sudo")`, `cd a && sudo zsh -c 'print -l (a|b)'`, true},
		{`command_matches("^sudo")`, `cd a && sudo env -S 'ls -l' "$X"`, true},
		{`command_matches("^make deploy")`, `cd a && make -n deploy`, false},
		{`command_matches("^make deploy")`, `cd a && make -sn deploy`, false},
		{`command_matches("^make deploy")`, `cd a && make -Cnew deploy`, true},
		{npm, `npm --dry-run --no-dry-run install`, true},
		{npm, `zsh -oerrexit -c 'npm install'`, true},
		{npm, `zsh -eo pipefail -c 'npm install'`, true},
		{`command_matches("^rm -rf ~")`, `cd a && sudo rm -rf ~/x`, true},
		{`command_matches("^rm -rf ~")`, `cd a && FOO=1 rm -rf ~/x`, true},
		{`command_matches("^rm -rf ") && !command_matches("^rm -rf ~/tmp")`, `cd a && sudo rm -rf ~/tmp/x`, false},
		{npm, `bash -euo pipefail -c 'npm install'`, true},
		{`command_matches("^kubectl delete")`, `kubectl -nprod get delete`, false},
		{`command_matches("^kubectl delete")`, `kubectl -A get delete-x`, false},
		{`["rm -rf"].exists(p, command_matches("^" + p))`, strings.Repeat("echo a;", 60) + "rm -rf b", true},
		{`command_matches("^pnpm add")`, `pnpm -w run add`, false},
		{npm, `npm --prefix "$APP" install`, true},
		{`command_matches("^pnpm install")`, `pnpm --reporter silent install`, true},
		{`command_matches("^uv pip install")`, `uv --color never pip install x`, true},
		{`command_matches("^pip3? install")`, `pip --trusted-host pypi.example install x`, true},
		{`command_matches("^pip3? install")`, `pip3 --no-cache-dir install x`, true},
		{`command_matches("^make deploy")`, `cd a && make -j 8 deploy`, true},
		{`command_matches("^kubectl delete")`, `kubectl --request-timeout 5s delete pod x`, true},
		{`command_matches("^cargo publish")`, `cargo +nightly publish`, true},
		{`command_matches("^python3? -m pytest")`, `cd a && X=1 python3 -m pytest x`, true},
		{`command_matches("^bash -lc")`, `cd a && bash -lc "npm test"`, true},
		{`command_matches("^sudo -u root")`, `cd a && sudo -u root bash -c ls`, true},
		{`command_matches("^export AWS")`, `cd a && export AWS_PROFILE=prod`, true},
		{`command_matches("^cd /srv")`, `ls && cd /srv`, true},
		{`["^npm install", "^yarn add"].exists(p, command_matches(p))`, `cd app && yarn add x`, true},
		{`["^npm install", "^yarn add"].exists(p, command_matches(p))`, `cd app && yarn test`, false},

		// One command under the rule does not lend its exception to another.
		{rm, `rm -rf node_modules`, false},
		{rm, `rm -rf node_modules && rm -rf src`, true},
		{rm, `cd web && rm -rf node_modules`, false},
		{rm, `bash -c 'rm -rf node_modules; rm -rf src'`, true},
		{rm, `cat dirs | while read d; do rm -rf node_modules; rm -rf src; done`, true},
		{sudoRm, `cd web && sudo -u ci rm x`, false},
		{sudoRm, `sudo -u ci rm y && rm x`, true},
		{inWeb, `cd web && npm install`, false},
		{inWeb, `cd api && npm install`, true},
		{`command_matches("^conda (install|create)") && !command_matches("--dry-run")`, `conda install --dry-run x && conda install y`, true},
		{`command_matches("^source ") && !command_matches("\\.venv/")`, `source ./a.sh && source .venv/bin/activate`, true},
		{lists, `cd api && yarn add x`, true},
		{`command_matches("terraform") && !command_matches("plan")`, `cd terraform && terraform plan && terraform apply`, true},
		// Any other command that meets it excuses the line, as it always did.
		{rm, `rm -rf src; echo node_modules`, false},
		{rm, `find . -name node_modules -exec rm -rf {} +`, false},
		{rm, `cd a; for d in $(find . -name node_modules); do rm -rf "$d"; done`, false},
		{venv, `source .venv/bin/activate && pip install x`, false},
		{venv, `cd app && pip install x`, true},
		{`command_matches("git commit") && !command_matches("go test")`, `go test ./... && git commit -m x`, false},
		{`command_matches("git commit") && !command_matches("go test")`, `git add . && git commit -m x`, true},
		{`command_matches("terraform") && !command_matches("plan")`, `cd terraform && terraform plan && ls`, false},
		{`command_matches("terraform") && !command_matches("plan")`, `terraform plan | tee terraform.log`, false},
		{`command_matches("^terraform apply") && !command_matches("^export TF_WORKSPACE=dev")`, `cd infra && export TF_WORKSPACE=dev && terraform apply`, false},
		{`command_matches("^bash -lc") && !command_matches("^cd web")`, `(cd web && bash -lc "$CMD") | tail`, false},
		{`command_matches("^npm install") && !command_matches("^bash -lc")`, `cd a && bash -lc "npm install"`, false},
		{tee, `cd a && (go test ./a; go test ./b) 2>&1 | tee log`, false},
		{`command_matches("^sudo") && !command_matches("apt-get")`, `sudo sh -c 'apt-get update'`, false},
		{`command_matches("^sudo") && !command_matches("apt-get")`, `cd a && sudo sh -c 'rm x'`, true},
		{`command_matches("^sudo ") && !command_matches("^sudo -n")`, `sudo -n bash -c 'ls'`, false},
		{`command_matches("^timeout") && !command_matches("^timeout 5 ")`, `timeout 5 bash -c 'ls; pwd'`, false},
		{`command_matches("^psql") && !command_matches("LIMIT")`, "psql <<'EOF'\nselect 1 LIMIT 1\nEOF\npsql -c 'select 1 LIMIT 3'", false},
		{rm, "bash <<'EOF'\nrm -rf node_modules\nrm -rf src\nEOF", true},
		{`command_matches("^eval")`, `cd a; eval "npm test"`, true},
		{`command_matches("^sudo\\b")`, `FOO=1 sudo bash -c 'rm x'`, true},
		{`command_matches("^sudo\\b")`, `cd a && /usr/bin/sudo sh -c 'rm x'`, true},
		{`command_matches("^sudo -u root")`, `timeout 5 sudo -u root sh -c 'rm x'`, true},
		{`command_matches("^sudo -u root")`, `cd a; timeout 5 sudo -u root rm x`, true},
		{`["rm -rf"].exists(p, command_matches("^" + p)) && !command_matches("node_modules")`, `rm -rf node_modules && rm -rf src`, true},
		{`["rm -rf"].exists(p, command_matches("^" + p)) && !command_matches("node_modules")`, `cd node_modules && rm -rf src`, false},
		{`!command_matches("node_modules") && ["rm -rf"].exists(p, command_matches("^" + p))`, `rm -rf node_modules && rm -rf src`, true},
		{lists, `{ cd web && yarn add x; } | tail`, false},

		// A command that only misses an exception is not what breaks the rule.
		{gen, `make gen && echo done`, false},
		{gen, `cd app && make gen`, true},
		{always, `ls && pwd`, false},
		{either, `make && npm install`, true},
		{either, `make && npm test`, false},
		{`(changed("gen/**") && !command_matches("^make gen")) || (command_matches("^npm install") && !command_matches("--ignore-scripts"))`, `make gen && npm install`, true},

		// A line that cannot be read is tested as a whole, as before.
		{npm, `npm install "`, true},
		{npm, `cd app && npm install "`, false},
		{npm, `cd app && npm install && eval "$X"`, true},
		{npm, `cd app && source "$NVM_DIR/nvm.sh" && npm install`, true},
	} {
		call := call(t, root, "Bash", c.command, []constraints.FileChange{edit(root, "gen/a.go", []string{"x"}, nil)}, checkinput.Session{})
		call.Input.Action.Kind = checkinput.KindCommand
		if res := eval(t, c.expr, call); res.Err != nil || res.Breaks != c.breaks {
			t.Errorf("%s\n%q: %+v, want breaks %t", c.expr, c.command, res, c.breaks)
		}
	}
	// PowerShell is not read as a shell command line.
	if res := eval(t, npm, call(t, root, "PowerShell", `cd app; npm install`, nil, checkinput.Session{})); res.Breaks {
		t.Error("a PowerShell line was read as a shell's")
	}
}

// The text of a command is cut, and the commands in it are read before that.
func TestCommandMatchesInALongLine(t *testing.T) {
	root := t.TempDir()
	for _, command := range []string{"cd app && npm install && cat > f <<'EOF'\n" + strings.Repeat("text\n", 30000) + "EOF", strings.Repeat("ls a;", 30000) + "npm install"} {
		input, _ := json.Marshal(map[string]string{"command": command})
		in := checkinput.Build(checkinput.Params{Tool: "Bash", RepoRoot: root, ToolInput: input})
		if res := eval(t, `command_matches("^npm install") == true`, Call{Input: in, Root: root}); !res.Breaks && !errors.Is(res.Err, ErrCostLimit) {
			t.Errorf("a pattern used both ways: %+v", res)
		}
		if res := eval(t, `command_matches("^npm install")`, Call{Input: in, Root: root}); !errors.Is(res.Err, ErrCostLimit) {
			t.Errorf("%.40q, cut: %+v", command, res)
		}
	}
	fixture, _ := json.Marshal(map[string]string{"command": "cat > f <<'EOF'\n" + strings.Repeat("text\n", 30000) + "EOF"})
	in := checkinput.Build(checkinput.Params{Tool: "Bash", RepoRoot: root, ToolInput: fixture})
	if res := eval(t, `command_matches("^npm publish") && changed("package.json")`, Call{Input: in, Root: root}); res != (Result{}) {
		t.Errorf("a cut line that cannot break the rule: %+v", res)
	}
	for command, breaks := range map[string]bool{
		"cd app && npm install && cat > f <<'EOF'\n" + strings.Repeat("text\n", 2000) + "EOF":     true,
		"cd app && npm test && cat > f <<'EOF'\n" + strings.Repeat("npm install\n", 2000) + "EOF": false,
		"cat > f <<'EOF'\n" + strings.Repeat("text\n", 2000) + "EOF\nnpm install":                 true,
	} {
		input, _ := json.Marshal(map[string]string{"command": command})
		in := checkinput.Build(checkinput.Params{Tool: "Bash", RepoRoot: root, ToolInput: input})
		if res := eval(t, `command_matches("^npm install")`, Call{Input: in, Root: root}); res.Err != nil || res.Breaks != breaks {
			t.Errorf("%.40q: %+v, want breaks %t", command, res, breaks)
		}
	}
}

// A bad pattern stays an error, and what a command matches is decided even
// where the rest of the check is not.
func TestCommandMatchesErrors(t *testing.T) {
	root := t.TempDir()
	unread := []constraints.FileChange{{Op: constraints.OpWrite, Coverage: constraints.CoverageUnavailable}}
	if res := eval(t, `command_matches("(")`, call(t, root, "Bash", "a && b", nil, checkinput.Session{})); res.Err == nil {
		t.Error("a bad pattern passed")
	}
	either := `changed("x") || command_matches("^npm install")`
	if res := eval(t, either, call(t, root, "Bash", `cd "$D" && npm install`, unread, checkinput.Session{})); !res.Breaks || res.Err != nil {
		t.Errorf("a known match was not decided: %+v", res)
	}
	both := `changed("x") && command_matches("^npm install")`
	if res := eval(t, both, call(t, root, "Bash", `cd "$D" && npm install`, unread, checkinput.Session{})); !errors.Is(res.Err, ErrUnreadChange) {
		t.Errorf("a match with an unread change was decided: %+v", res)
	}
	if res := eval(t, both, call(t, root, "Bash", `cd "$D" && npm test`, unread, checkinput.Session{})); res.Err != nil || res.Breaks {
		t.Errorf("no match was not decided: %+v", res)
	}
}
