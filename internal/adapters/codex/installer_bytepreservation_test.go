package codex

import (
	"strings"
	"testing"
)

// TestHookedEventNamesCarryNoPathSyntax. The event names go straight into a
// gjson/sjson path when the user-level hooks.json is emptied (RemoveHooks),
// and into a TOML table header in the managed block; gjson reads `.` as a
// separator and `*?#|@` as query syntax, and TOML reads `.` as a key
// separator. An escaper here would be code no input ever exercises; this
// holds the property instead, and fails the day somebody adds an event name
// that needs one.
func TestHookedEventNamesCarryNoPathSyntax(t *testing.T) {
	const meta = `.*?#|@\"[] `
	for _, ev := range hookedEvents {
		if strings.ContainsAny(string(ev), meta) {
			t.Errorf("event name %q contains path syntax; hooksEventPath and the managed block's "+
				"table headers would address the wrong node, so this needs an escaper before the name can ship", ev)
		}
		if ev == "" {
			t.Error("an empty event name would address the hooks object itself")
		}
	}
	// The count is pinned so adding an event is a deliberate act: a new entry
	// changes the admin-owned requirements file, which only an elevated step
	// rewrites. Bump this only together with the HookName const and the
	// RunHook branch (see hookedEvents' own comment).
	if len(hookedEvents) != 11 {
		t.Errorf("hookedEvents has %d entries; the installer's Plan output names eleven", len(hookedEvents))
	}
}
