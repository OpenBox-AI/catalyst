package claudecode

import (
	"encoding/json"
	"testing"
)

// A call whose content the safety check withheld says so to the policy.
func TestAPrivateGatedCallIsMarkedWithheld(t *testing.T) {
	e := &HookEvent{SessionID: "s", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"echo hi"}`)}
	for _, private := range []bool{false, true} {
		ev, ok := enforceTarget{mapper: Mapper{Identity: Identity{DeveloperDID: testDID}, SafetyPrivate: private}, ev: e}.DevEvent(nil)
		if !ok || ev.ContentWithheld != private || (ev.Content == nil) != private {
			t.Errorf("private %t: withheld = %t, content = %v (%t)", private, ev.ContentWithheld, ev.Content, ok)
		}
	}
}
