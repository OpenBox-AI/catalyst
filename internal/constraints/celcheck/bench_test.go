package celcheck

import (
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

// freshProcess drops the environment and every cached program, as a new
// hook process starts.
func freshProcess() {
	envOnce, envErr, theEnv = sync.Once{}, nil, nil
	checked.Range(func(k, _ any) bool { checked.Delete(k); return true })
	regexCache.Range(func(k, _ any) bool { regexCache.Delete(k); return true })
}

var benchExprs = []string{
	`changed("example-backend/**")`,
	`changed_outside(["src/**", "docs/**"])`,
	`changed("go.mod") && !changed("go.sum")`,
	`changed("package.json") && !changed("package-lock.json")`,
	`added_matches("**/*.ts", "console\\.log\\(")`,
	`added_matches("src/api/**", "app\\.(get|post|put|delete)\\(") && !added_matches("src/api/**", "validate\\(")`,
	`removed_matches("**/*_test.go", "^func Test")`,
	`command_matches("^npm (i|install)\\b")`,
	`command_matches("rm -rf /")`,
	`command_matches("^git push( .*)? --force")`,
	`history_has("read", "docs/**")`,
	`session.first_change && (!ticket_mentioned() || !ticket_read())`,
	`token_violations("web/**") > 0`,
	`action.changes.exists(c, c.op == "delete" && path_matches(c.path, "migrations/**"))`,
	`action.changes.filter(c, c.path.endsWith(".sql")).size() > 3`,
	`action.changes.exists(c, c.added.exists(l, l.contains("TODO")))`,
	`action.kind == "command" && action.command.contains("curl")`,
	`action.changes.exists(c, c.path.startsWith(".github/workflows/"))`,
	`changed("**/*.pem") || changed("secrets/**")`,
	`action.changes.all(c, c.added.size() < 500) == false`,
}

func BenchmarkFreshProcess(b *testing.B) {
	root := b.TempDir()
	c := call(b, root, "Edit", "npm install left-pad", []constraints.FileChange{
		edit(root, "src/api/users.ts", []string{"app.post('/users', h)", "console.log(x)"}, []string{"old"}),
		edit(root, "web/a.tsx", []string{`<p className="text-[#00ff00]" />`}, nil),
	}, checkinput.Session{FirstChange: true, TicketKey: "DEMO-1", TicketsRead: []string{"DEMO-1"}})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		freshProcess()
		for _, e := range benchExprs {
			chk, err := Compile(e)
			if err != nil {
				b.Fatal(err)
			}
			if r := chk.Eval(c); r.Err != nil {
				b.Fatalf("%s: %v", e, r.Err)
			}
		}
	}
}

// One warm evaluation, the per-rule cost after the first call in a process.
func BenchmarkWarmEval(b *testing.B) {
	root := b.TempDir()
	c := call(b, root, "Edit", "", []constraints.FileChange{edit(root, "src/api/users.ts", []string{"x"}, nil)}, checkinput.Session{})
	chk, err := Compile(`changed("example-backend/**") || added_matches("src/**", "console\\.log")`)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if r := chk.Eval(c); r.Err != nil {
			b.Fatal(r.Err)
		}
	}
}
