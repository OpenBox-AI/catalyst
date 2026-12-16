package constraints

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineGoalUsesExactScopeAndCapture(t *testing.T) {
	for _, capture := range []string{"false", "true"} {
		t.Run(capture, func(t *testing.T) {
			isolate(t)
			t.Setenv("OPENBOX_CONTENT_CAPTURE", capture)
			dir := t.TempDir()
			restore := trace.SetDefault(&trace.Writer{Dir: dir})
			defer restore()
			scope := sc("same-native")
			rev := mustQueue(t, scope.SessionID, "private goal words")
			if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "private goal words"}) {
				t.Fatal("goal was not applied")
			}
			rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Activity != nil && r.Activity.Kind == "goal" })
			if err != nil || len(rows) != 1 {
				t.Fatalf("goal evidence: %d %v", len(rows), err)
			}
			r := rows[0]
			if r.SessionRef != "sref1_"+scope.Key() || strings.Contains(r.Summary, "private") {
				t.Fatal("scope or structural summary is wrong")
			}
			want := "capture_disabled"
			if capture == "true" {
				want = "captured"
			}
			if r.Activity.Content["goal"].State != want {
				t.Fatal("capture setting ignored")
			}
			b, _ := json.Marshal(r)
			if (strings.Contains(string(b), "private goal words")) != (capture == "true") {
				t.Fatal("goal content contract violated")
			}
		})
	}
}
