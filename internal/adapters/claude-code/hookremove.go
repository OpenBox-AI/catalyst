package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/tidwall/gjson"
)

// RemoveLocalHooks takes every OpenBox registration out of one Claude Code
// settings file and reports what it removed as "event engine" lines. It is the
// mirror of writeLocalHooks, and takes a settings-file path rather than a
// project directory because the same removal serves the user-scope file, a
// project's settings.local.json and the plugin bundle's own document.
//
// It differs from sweepStale in one way that matters: sweepStale keeps the
// handler registered at the engine currently being installed, because that one
// is the live registration. Removal has no live engine to keep, so ours goes
// at every engine path. A handler left behind keeps firing at once — Claude
// Code's file watcher picks up settings edits immediately — against a machine
// whose credentials this command is about to delete.
//
// An absent file is success: uninstall walks every surface unconditionally
// rather than branching on a detected provider, so "never installed here" is
// the ordinary case.
func RemoveLocalHooks(settingsPath string) (removed []string, err error) {
	before, err := os.ReadFile(settingsPath)
	switch {
	case err == nil:
	case os.IsNotExist(err):
		return nil, nil
	default:
		return nil, fmt.Errorf("local-hooks: read %s: %w", settingsPath, err)
	}
	out, removed, err := RemoveOwnedHooks(before)
	if err != nil {
		return removed, fmt.Errorf("local-hooks: %s: %w", settingsPath, err)
	}
	if bytes.Equal(out, before) {
		// Nothing of ours was in it. Rewriting would reformat a document in the
		// developer's own repository for no change at all.
		return removed, nil
	}
	if err := hookflow.WriteUserFile(settingsPath, out); err != nil {
		return removed, fmt.Errorf("local-hooks: write %s: %w", settingsPath, err)
	}
	return removed, nil
}

// RemoveOwnedHooks is RemoveLocalHooks on a document's bytes: OpenBox's
// handlers, in either the user-level or the managed form and at any engine
// path, come out, and everything else keeps its bytes. It serves the
// developer's own settings files and the admin-owned managed file alike. A
// document that does not parse is refused: sjson edits a malformed document
// without complaint, and a truncated settings file stops every hook in it
// applying, including other people's.
func RemoveOwnedHooks(before []byte) (out []byte, removed []string, err error) {
	if len(bytes.TrimSpace(before)) == 0 {
		return before, nil, nil
	}
	if !gjson.ValidBytes(before) {
		detail := json.Unmarshal(before, new(any))
		return nil, nil, fmt.Errorf("not valid JSON; fix or remove it by hand: %w", detail)
	}
	out = before
	for _, ev := range localHookEvents {
		var engines []string
		var changed bool
		out, changed, err = filterGroups(out, ev.Event, func(hook map[string]any) bool {
			hookType, _ := hook["type"].(string)
			command, _ := hook["command"].(string)
			engine, owned := ownedLocalHook(hookType, command, ev.Event)
			if owned {
				engines = append(engines, engine)
			}
			return !owned
		})
		if err != nil {
			return nil, removed, fmt.Errorf("%s: %w", ev.Event, err)
		}
		for _, engine := range engines {
			removed = append(removed, ev.Event+" "+engine)
		}
		// An event left with no group, or an older removal's null, goes: see
		// deleteLocalHookEvent for why an emptied array is not written.
		if r := gjson.GetBytes(out, localHookPath(ev.Event)); (changed && r.IsArray() && len(r.Array()) == 0) || localHookEventIsNull(out, ev.Event) {
			if out, err = deleteLocalHookEvent(out, ev.Event); err != nil {
				return nil, removed, fmt.Errorf("%s: %w", ev.Event, err)
			}
		}
	}
	if !bytes.Equal(out, before) && before[len(before)-1] == '\n' && (len(out) == 0 || out[len(out)-1] != '\n') {
		out = append(out, '\n') // sjson's splice can consume the trailing newline
	}
	return out, removed, nil
}

// ManagedHookEngines returns the engine path of every OpenBox handler in a
// settings document, each once, in document order: what the hooks run. A
// document that is not valid JSON, or whose events are not arrays, has none.
func ManagedHookEngines(doc []byte) []string {
	if !gjson.ValidBytes(doc) {
		return nil
	}
	var engines []string
	seen := map[string]bool{}
	for _, ev := range localHookEvents {
		entries, err := localHookEntries(doc, ev.Event)
		if err != nil {
			return nil
		}
		for _, e := range entries {
			entry, _ := e.(map[string]any)
			inner, _ := entry["hooks"].([]any)
			for _, h := range inner {
				hook, _ := h.(map[string]any)
				hookType, _ := hook["type"].(string)
				command, _ := hook["command"].(string)
				if engine, ok := ownedLocalHook(hookType, command, ev.Event); ok && !seen[engine] {
					seen[engine] = true
					engines = append(engines, engine)
				}
			}
		}
	}
	return engines
}

// ManagedHooksInstalled reports whether a managed settings document carries
// OpenBox's managed handler for every event OpenBox registers.
func ManagedHooksInstalled(doc []byte) bool {
	if !gjson.ValidBytes(doc) {
		return false
	}
	for _, ev := range localHookEvents {
		entries, err := localHookEntries(doc, ev.Event)
		if err != nil {
			return false
		}
		found := false
		for _, e := range entries {
			entry, _ := e.(map[string]any)
			inner, _ := entry["hooks"].([]any)
			for _, h := range inner {
				hook, _ := h.(map[string]any)
				command, _ := hook["command"].(string)
				_, rest, ok := splitEngineToken(strings.TrimSpace(command))
				found = found || ok && rest == "hook claude-code "+ManagedHookArg+" "+ev.Event
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// dropOwnedHandlers removes our handlers from one event's matcher groups and
// reports the engine path each removal was registered at. A group left with no
// handlers is dropped whole: Claude Code reads an empty group as a group, and
// the residue reads as a cleanup that failed. Anything it cannot parse is
// kept, which is the same direction of error the install side takes -- keep a
// stranger's entry rather than guess.
func dropOwnedHandlers(entries []any, event string) (kept []any, engines []string) {
	for _, e := range entries {
		entry, ok := e.(map[string]any)
		if !ok {
			kept = append(kept, e)
			continue
		}
		inner, ok := entry["hooks"].([]any)
		if !ok {
			kept = append(kept, e)
			continue
		}
		survivors := make([]any, 0, len(inner))
		for _, h := range inner {
			hook, _ := h.(map[string]any)
			hookType, _ := hook["type"].(string)
			command, _ := hook["command"].(string)
			if engine, owned := ownedLocalHook(hookType, command, event); owned {
				engines = append(engines, engine)
				continue
			}
			survivors = append(survivors, h)
		}
		if len(survivors) == 0 && len(inner) > 0 {
			continue
		}
		entry["hooks"] = survivors
		kept = append(kept, entry)
	}
	return kept, engines
}

// DefaultPluginDir is where every install materializes the engine copy at
// bin/openbox. Exported because a full uninstall has to delete the directory --
// and because an install from an older binary also left a plugin manifest and a
// second copy of the hook config there, which is the one hook path Claude Code
// does not de-duplicate against the settings files.
func DefaultPluginDir() string { return userPluginDir() }

// HookInvocationMarkers are the substrings that identify an OpenBox
// registration in a settings file, derived from the same event list the
// installer writes so a renamed event cannot silently escape detection. The
// engine path is deliberately not part of them: a registration carries
// whichever path installed it.
func HookInvocationMarkers() []string {
	seen := map[string]bool{"rewake claude-code": true}
	markers := []string{"rewake claude-code"}
	for _, ev := range localHookEvents {
		for _, m := range []string{"hook claude-code " + ev.Event, "hook claude-code " + ManagedHookArg + " " + ev.Event} {
			if !seen[m] {
				seen[m] = true
				markers = append(markers, m)
			}
		}
	}
	return markers
}
