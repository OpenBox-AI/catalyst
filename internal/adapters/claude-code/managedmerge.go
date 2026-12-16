package claudecode

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// The managed settings file is usually IT's, so OpenBox edits one event's
// array element by element: a matcher group that holds none of OpenBox's
// handlers is never re-encoded and keeps every byte, a group that held only
// OpenBox's handlers is deleted, and only a group that mixes the two is
// rewritten. Encoding the whole array would keep IT's groups' content but not
// their key order or spacing.

// groupEdit is what one element of an event's array becomes.
type groupEdit struct {
	index   int
	drop    bool
	replace []byte
}

// applyGroupEdits applies edits to the array at path, last index first so
// the earlier indexes still point where they did.
func applyGroupEdits(raw []byte, path string, edits []groupEdit) ([]byte, error) {
	var err error
	for i := len(edits) - 1; i >= 0; i-- {
		e := edits[i]
		at := path + "." + strconv.Itoa(e.index)
		if e.drop {
			raw, err = sjson.DeleteBytes(raw, at)
		} else {
			raw, err = sjson.SetRawBytes(raw, at, e.replace)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", at, err)
		}
	}
	return raw, nil
}

// eventGroups is one event's array as raw elements; absent or null is none.
func eventGroups(raw []byte, event string) ([]gjson.Result, error) {
	r := gjson.GetBytes(raw, localHookPath(event))
	if !r.Exists() || r.Type == gjson.Null {
		return nil, nil
	}
	if !r.IsArray() {
		return nil, fmt.Errorf("hooks.%s is not a JSON array; refusing to rewrite it", event)
	}
	return r.Array(), nil
}

// filterGroups walks an event's groups and drops the handlers keep rejects;
// keep sees each handler with its group's place. A group left with no
// handler is deleted; one that lost some is rewritten; the rest stay as they
// are. A group it cannot parse is kept.
func filterGroups(raw []byte, event string, keep func(hook map[string]any) bool) ([]byte, bool, error) {
	groups, err := eventGroups(raw, event)
	if err != nil {
		return nil, false, err
	}
	var edits []groupEdit
	for i, g := range groups {
		var entry map[string]any
		if json.Unmarshal([]byte(g.Raw), &entry) != nil {
			continue
		}
		inner, ok := entry["hooks"].([]any)
		if !ok {
			continue
		}
		survivors := make([]any, 0, len(inner))
		for _, h := range inner {
			hook, _ := h.(map[string]any)
			if hook == nil || keep(hook) {
				survivors = append(survivors, h)
			}
		}
		switch {
		case len(survivors) == len(inner):
		case len(survivors) == 0:
			edits = append(edits, groupEdit{index: i, drop: true})
		default:
			entry["hooks"] = survivors
			enc, err := json.Marshal(entry)
			if err != nil {
				return nil, false, err
			}
			edits = append(edits, groupEdit{index: i, replace: enc})
		}
	}
	if len(edits) == 0 {
		return raw, false, nil
	}
	out, err := applyGroupEdits(raw, localHookPath(event), edits)
	return out, true, err
}

// mergeEvent brings one event to OpenBox's managed registration at engine:
// OpenBox's handlers at another engine, in the user-level form, or registered
// twice go; the managed handler (and, on PreToolUse, the rewake watcher) is
// added when missing or reconciled in place. It reports the engine paths it
// replaced and whether it dropped a duplicate.
func mergeEvent(raw []byte, ev localHookEvent, engine string) (out []byte, stale []string, deduped bool, err error) {
	want := unquoteHookCommand(engine)
	command := managedHookCommand(engine, ev.Event)
	rewake := localHookCommand(engine, "rewake claude-code")
	seen := map[string]bool{}
	registered := map[string]bool{}
	out, _, err = filterGroups(raw, ev.Event, func(hook map[string]any) bool {
		hookType, _ := hook["type"].(string)
		cmd, _ := hook["command"].(string)
		path, owned := ownedLocalHook(hookType, cmd, ev.Event)
		if !owned {
			return true
		}
		_, invocation, _ := splitEngineToken(strings.TrimSpace(cmd))
		switch {
		case path != want:
			if !seen[path] {
				seen[path] = true
				stale = append(stale, path)
			}
			return false
		case invocation != "rewake claude-code" && invocation != "hook claude-code "+ManagedHookArg+" "+ev.Event:
			return false // the user-level form: the managed one replaces it
		case registered[invocation]:
			deduped = true
			return false
		}
		registered[invocation] = true
		return true
	})
	if err != nil {
		return nil, nil, false, err
	}
	if !registered["hook claude-code "+ManagedHookArg+" "+ev.Event] {
		hook := map[string]any{"type": "command", "command": command, "timeout": ev.Timeout}
		if ev.StatusMessage != "" {
			hook["statusMessage"] = ev.StatusMessage
		}
		if ev.Async {
			hook["async"] = true // never write "async": false; absent and false must not be two states
		}
		if ev.OnFailure != "" {
			hook["onFailure"] = ev.OnFailure
		}
		handlers := []any{hook}
		if ev.Event == "PreToolUse" && !registered["rewake claude-code"] {
			handlers = append(handlers, map[string]any{
				"type": "command", "command": rewake, "asyncRewake": true, "timeout": rewakeHookTimeoutSec,
			})
		}
		group, err := json.Marshal(map[string]any{"matcher": ev.Matcher, "hooks": handlers})
		if err != nil {
			return nil, nil, false, err
		}
		if out, err = appendGroup(out, ev.Event, group); err != nil {
			return nil, nil, false, err
		}
		return out, stale, deduped, nil
	}
	// Reconcile the group that holds the managed handler, in place.
	groups, err := eventGroups(out, ev.Event)
	if err != nil {
		return nil, nil, false, err
	}
	for i, g := range groups {
		var entry map[string]any
		if json.Unmarshal([]byte(g.Raw), &entry) != nil || !hasLocalHookCommand([]any{entry}, command) && !hasLocalHookCommand([]any{entry}, rewake) {
			continue
		}
		next := reconcileLocalHook([]any{entry}, command, ev.Timeout, ev.StatusMessage, ev.Async, ev.OnFailure)
		if ev.Event == "PreToolUse" {
			next = reconcileLocalHook(next, rewake, rewakeHookTimeoutSec, "", false, "")
		}
		enc, err := json.Marshal(next[0])
		if err != nil {
			return nil, nil, false, err
		}
		if hookflow.CanonicalJSONEqual([]byte(g.Raw), enc) {
			continue
		}
		if out, err = sjson.SetRawBytes(out, localHookPath(ev.Event)+"."+strconv.Itoa(i), enc); err != nil {
			return nil, nil, false, err
		}
	}
	return out, stale, deduped, nil
}

// appendGroup adds one group at the end of an event's array, creating the
// array when the event has none.
func appendGroup(raw []byte, event string, group []byte) ([]byte, error) {
	if r := gjson.GetBytes(raw, localHookPath(event)); r.IsArray() {
		return sjson.SetRawBytes(raw, localHookPath(event)+".-1", group)
	}
	return sjson.SetRawBytes(raw, localHookPath(event), append(append([]byte("["), group...), ']'))
}
