package decide

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Every on_timeout a rule may hold has its own entry in unknownActions, and
// none of them lets an unchecked call through silently: block denies, allow
// is a recorded note, acknowledge asks. A value added to TimeoutActions
// without an entry fails here instead of falling to a default.
func TestUnknownActionCoversEveryOnTimeout(t *testing.T) {
	want := map[string]check.Action{ActionBlock: check.ActBlock, ActionAllow: check.ActNote, ActionAcknowledge: check.ActAsk}
	for _, v := range TimeoutActions {
		if _, ok := unknownActions[v]; !ok {
			t.Errorf("on_timeout %q has no entry in unknownActions", v)
		}
		got := unknownAction(v)
		if got == check.ActNone {
			t.Errorf("on_timeout %q: an unknown result does nothing", v)
		}
		if w, ok := want[v]; !ok {
			t.Errorf("on_timeout %q: this test has no expectation for it", v)
		} else if got != w {
			t.Errorf("on_timeout %q: %q, want %q", v, got, w)
		}
	}
	if got := unknownAction("not-a-value"); got != check.ActAsk {
		t.Errorf("an on_timeout outside TimeoutActions: %q, want ask", got)
	}
}
