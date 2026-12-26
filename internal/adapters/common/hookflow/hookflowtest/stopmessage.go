package hookflowtest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

// StopHookLimit is how long each provider waits for its Stop hook.
const StopHookLimit = 5 * time.Second

// StopSession is one provider's session, for the tests of its Stop message.
type StopSession struct {
	Scope    constraints.Scope
	Provider string
	Cwd      string
	// MaxReason is the most bytes the provider takes as the reason.
	MaxReason int
	// Correct makes the first held call, which gets a correction.
	Correct func()
	// Hold makes a call that waits for the developer and returns its label.
	// The same id is the same action. A released call fails the test.
	Hold func(id string) string
	// Stop runs the provider's Stop hook and returns its output.
	Stop func(active bool, lastMessage string) string
}

var stopQuestion = regexp.MustCompile(`(?m)^- (Action [0-9]+): `)

func stopLabels(text string) string {
	var labels []string
	for _, m := range stopQuestion.FindAllStringSubmatch(text, -1) {
		labels = append(labels, m[1])
	}
	return strings.Join(labels, ",")
}

// OnlyCorrected is in a refusal that gives a correction and asks nobody.
const OnlyCorrected = "Nothing was released. Catalyst will check the revised attempt."

// GuidedRouting turns guided routing on for the test.
func GuidedRouting(t *testing.T) {
	t.Helper()
	t.Setenv(devconfig.EnvGuidedRouting, "on")
}

func (s StopSession) stop(t *testing.T, active bool, lastMessage string) (string, string) {
	t.Helper()
	began := time.Now()
	out := s.Stop(active, lastMessage)
	if took := time.Since(began); took >= StopHookLimit {
		t.Fatalf("the Stop hook took %s", took)
	}
	if out == "" {
		return "", ""
	}
	var line struct{ Decision, Reason string }
	if strings.Count(out, "\n") != 1 || json.Unmarshal([]byte(out), &line) != nil || line.Decision != "block" {
		t.Fatalf("Stop output = %q, want one block line", out)
	}
	return out, line.Reason
}

// OneStopMessage holds an action nobody answers, and makes a flagged change, a
// rule handoff and a cleanup request due at the same Stop. That Stop must carry
// all of them in one line, in their order, within the provider's limits.
func OneStopMessage(t *testing.T, s StopSession) {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	ledger := storage.Open(home)
	if _, _, err := ledger.Begin(s.Provider, s.Scope.SessionID, s.Cwd, s.Cwd); err != nil {
		t.Fatal(err)
	}
	if _, err := constraints.Update(s.Scope, func(st *constraints.State) error {
		constraints.AddConstraint(st, "keep the login form accessible", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Correct()
	label := s.Hold("held")
	made := filepath.Join(t.TempDir(), "agent-build")
	input, _ := json.Marshal(map[string]string{"command": "mkdir " + made})
	call := storage.Call{ToolUseID: "made", Tool: "Bash", Input: input, Cwd: s.Cwd, ProjectDir: s.Cwd}
	if err := ledger.Pre(s.Provider, s.Scope.SessionID, call); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(made, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Post(s.Provider, s.Scope.SessionID, call); err != nil {
		t.Fatal(err)
	}
	if _, err := constraints.Update(s.Scope, func(st *constraints.State) error {
		st.Drift.CoverageGap = true
		st.Run.Flagged = append(st.Run.Flagged, constraints.FlaggedChange{Path: "src/flagged.ts", Kind: constraints.SignalOutsideArea, Reason: "is outside the area the goal covers"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, text := s.stop(t, false, "Finished.\n"+hookflow.HandoffMarker)
	t.Logf("%s, %d bytes:\n%s", s.Provider, len(text), text)
	at := -1
	for _, part := range []string{"Catalyst needs you to review the following checks", "agent-build", "- " + label + ": ", "- src/flagged.ts: ", hookflow.ReviewInstruction} {
		i := strings.Index(text, part)
		if i <= at || strings.Count(text, part) != 1 {
			t.Fatalf("%q is at %d, after %d", part, i, at)
		}
		at = i
	}
	if len(text) > s.MaxReason {
		t.Fatalf("%d bytes, want at most %d", len(text), s.MaxReason)
	}
	if out, _ := s.stop(t, true, "Finished."); out != "" {
		t.Fatalf("the next Stop was held too: %q", out)
	}
	if again := s.Hold("held"); again != label { // still refused
		t.Fatalf("the retry is %s, want %s", again, label)
	}
}

// ManyQuestionsAtStop asks more questions than Catalyst keeps. Each kept one
// must be shown once, and a count must stand for those that do not fit.
func ManyQuestionsAtStop(t *testing.T, s StopSession) {
	t.Helper()
	if _, err := constraints.Update(s.Scope, func(st *constraints.State) error {
		for n := range constraints.MaxCatalystQuestions + 1 {
			q := constraints.CatalystQuestion{Action: "action-" + string(rune('a'+n)), Basis: "basis", Findings: "findings", Thread: "thread",
				Summary: "Catalyst paused a command in /repo. " + strings.Repeat("The goal does not cover it, and more. ", 8)}
			if _, asked := constraints.AskCatalyst(st, q, time.Now()); asked != (n < constraints.MaxCatalystQuestions) {
				t.Errorf("question %d: asked %t", n+1, asked)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seen := ""
	for stops := 0; ; stops++ {
		out, text := s.stop(t, stops > 0, "Waiting.")
		if out == "" {
			break
		}
		if stops > 4 || len(text) > s.MaxReason {
			t.Fatalf("stop %d, %d bytes", stops, len(text))
		}
		if stops == 0 && !strings.Contains(text, "blocked without a question") {
			t.Fatalf("the action without a question is not reported: %q", text)
		}
		seen += stopLabels(text) + ","
		if left := constraints.MaxCatalystQuestions - strings.Count(seen, "Action "); left > 0 && !strings.Contains(text, "more waiting questions are not shown here") {
			t.Fatalf("%d questions are left out without a count: %q", left, text)
		}
	}
	for n := range constraints.MaxCatalystQuestions {
		if label := (constraints.CatalystQuestion{Sequence: uint64(n + 1)}).Label(); strings.Count(seen, label+",") != 1 {
			t.Errorf("%s is not shown once in %s", label, seen)
		}
	}
}

// StopWithLockedState holds the session's state locked for a whole Stop. The
// hook must end in time and hold nothing, and the next Stop must show the
// question.
func StopWithLockedState(t *testing.T, s StopSession) {
	t.Helper()
	s.Correct()
	label := s.Hold("held")
	locked, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = constraints.Update(s.Scope, func(*constraints.State) error { close(locked); <-release; return nil })
	}()
	<-locked
	out, _ := s.stop(t, false, "Waiting.")
	close(release)
	<-done
	if out != "" {
		t.Fatalf("a Stop without the state wrote %q", out)
	}
	if _, text := s.stop(t, false, "Waiting."); stopLabels(text) != label {
		t.Fatalf("the next Stop shows %q", text)
	}
}
