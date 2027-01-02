package hookflow

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

func keptCall(in PerCallInput) []constraints.PastCall {
	frame := perCallFrameForState(in, constraints.State{}, PerCallChanging(in.Scope, in.Cwd, in.Tool, in.Input))
	return frame.pastCall(in)
}

func toolInput(fields map[string]string) json.RawMessage {
	raw, _ := json.Marshal(fields)
	return raw
}

func TestPastCallKeepsOnlyTextThatMayBeKept(t *testing.T) {
	goalEnv(t, true)
	t.Setenv(devconfig.EnvContentCapture, "1")
	root := constraints.Canonical(t.TempDir())
	in := PerCallInput{Scope: testScope(t, "past-call", root), Cwd: root, Tool: "Bash"}
	secret := "AKIA" + strings.Repeat("Q7", 8)
	for _, c := range []struct {
		name, command, want string
		change              func(*PerCallInput)
	}{
		{"plain", "go test ./...", "go test ./...", nil},
		{"secret", "AWS_ACCESS_KEY_ID=" + secret + " go test ./...", "", nil},
		{"too long", "go test " + strings.Repeat("x", constraints.MaxPastTargetBytes), "", nil},
		{"cut by the check input", "go test " + strings.Repeat("x", 2*checkinput.MaxCommandBytes), "", nil},
		{"cut inside a character", strings.Repeat("x", checkinput.MaxCommandBytes-3) + "😀", "", nil},
		{"private", "go test ./...", "", func(in *PerCallInput) { in.Activity.ContentPrivate = true }},
		{"excluded session", "go test ./...", "", func(in *PerCallInput) { in.Scope.RuleDecisionsOnly = true }},
		{"capture off", "go test ./...", "", func(*PerCallInput) { t.Setenv(devconfig.EnvContentCapture, "0") }},
	} {
		in := in
		in.Input = toolInput(map[string]string{"command": c.command})
		if c.change != nil {
			c.change(&in)
		}
		want := constraints.PastCall{Tool: "Bash", Kind: checkinput.KindCommand, Target: c.want, Withheld: c.want == ""}
		if got := keptCall(in); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %+v, want %+v", c.name, got, want)
		}
	}
}

// A path is read relative to the repository of the rule, whichever
// repository the earlier call was checked against.
func TestSessionCallsArePlacedInTheRulesRepository(t *testing.T) {
	goalEnv(t, true)
	t.Setenv(devconfig.EnvContentCapture, "1")
	one, two := constraints.Canonical(t.TempDir()), constraints.Canonical(t.TempDir())
	in := PerCallInput{Scope: testScope(t, "past-paths", one), Cwd: one}
	var s constraints.State
	run := func(id, tool string, fields map[string]string) {
		in.Tool, in.Input = tool, toolInput(fields)
		constraints.ProposeCall(&s, id, keptCall(in))
		constraints.FinishCall(&s, id, false, false)
	}
	run("1", "Write", map[string]string{"file_path": filepath.Join(one, "src", "a.go"), "content": "x"})
	run("2", "Read", map[string]string{"file_path": filepath.Join(two, "docs", "b.md")})
	run("3", "Read", map[string]string{"file_path": "docs/c.md"})
	run("4", "WebFetch", map[string]string{"url": "https://example.com/x"})
	targets := func(root string) (out []string) {
		ran, running := sessionCalls(s, root, "")
		if len(running) != 0 {
			t.Fatalf("still running: %+v", running)
		}
		for _, c := range ran {
			out = append(out, c.Kind+" "+c.Target)
		}
		return out
	}
	slash := filepath.ToSlash
	if got, want := targets(one), []string{"change src/a.go", "read " + slash(two) + "/docs/b.md", "read docs/c.md", "fetch https://example.com/x"}; !slices.Equal(got, want) {
		t.Errorf("first repository: %q, want %q", got, want)
	}
	if got, want := targets(two), []string{"change " + slash(one) + "/src/a.go", "read docs/b.md", "read " + slash(one) + "/docs/c.md", "fetch https://example.com/x"}; !slices.Equal(got, want) {
		t.Errorf("second repository: %q, want %q", got, want)
	}
}

// Without local constraints no result is recorded, so nothing is known.
func TestSessionCallsAreUnknownWithoutLocalConstraints(t *testing.T) {
	goalEnv(t, false)
	if ran, _ := sessionCalls(constraints.State{}, t.TempDir(), ""); len(ran) != 1 || ran[0].KindKnown() {
		t.Fatalf("calls: %+v", ran)
	}
}

// BenchmarkSessionHistory is what a full history adds to one allowed call:
// "rule" checks a rule that loops over every call, "record" keeps the call
// and its result in the session state.
func BenchmarkSessionHistory(b *testing.B) {
	b.Setenv(devconfig.EnvHome, b.TempDir())
	b.Setenv(devconfig.EnvContentCapture, "1")
	root := constraints.Canonical(b.TempDir())
	in := PerCallInput{Scope: testScope(b, "history-bench", root), Cwd: root, Tool: "Bash", Input: bashInput("git commit -m done"), ToolUseID: "commit"}
	rule := constraints.ActiveRule{UID: "r", Method: constraints.MethodExact,
		Expr: `command_matches("^git commit") && !session.history.exists(h, h.kind == "command" && h.target.matches("go test .*"))`}
	for _, size := range []int{0, constraints.MaxPastCalls} {
		state, err := constraints.Update(in.Scope, func(s *constraints.State) error {
			for i := range size {
				id := fmt.Sprint("seed-", i)
				constraints.ProposeCall(s, id, []constraints.PastCall{{Tool: "Bash", Kind: "command", Target: fmt.Sprintf("npm run step-%d -- %s", i, strings.Repeat("x", 500))}})
				constraints.FinishCall(s, id, false, false)
			}
			return nil
		})
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("rule/%d", size), func(b *testing.B) {
			for b.Loop() {
				frame := perCallFrameForState(in, state, PerCallChanging(in.Scope, in.Cwd, in.Tool, in.Input))
				frame.evalExact(rule)
			}
		})
		b.Run(fmt.Sprintf("record/%d", size), func(b *testing.B) {
			ev := CatalystActionEvaluation{call: perCallFrameForState(in, state, PerCallChanging(in.Scope, in.Cwd, in.Tool, in.Input)), keepCall: true}
			for b.Loop() {
				ev.rememberSteps(b.Context(), discard(), in, false)
			}
		})
	}
}
