package celcheck

import (
	"testing"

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
