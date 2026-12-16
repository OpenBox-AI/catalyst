package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// That asymmetry is why the default inverted: a default the command cannot
// finish reports success while governing nothing.

// fileChangedMatcher is the watch list, not a pattern: Claude Code splits this
// on '|' into literal basenames in cwd, and "*" would watch a file named "*".
// Scope: the four files whose modification most changes what an agent can do
// or reach. .claude/settings*.json is deliberately NOT here -- ConfigChange
// covers it better, because ConfigChange can block and this cannot.
const fileChangedMatcher = ".env|.envrc|.mcp.json|CLAUDE.md"

// localHookEvent is one event OpenBox registers, with its handler spec.
type localHookEvent struct {
	Event         string
	Matcher       string
	Timeout       int
	StatusMessage string
	Async         bool
	// OnFailure "block" makes a hook that cannot start, crashes, times out or
	// prints invalid output stop the action (Claude Code 2.1.295+); only the
	// two gated decision points carry it.
	OnFailure string
}

var localHookEvents = []localHookEvent{
	{Event: "SessionStart", Timeout: otherHookTimeoutSec},
	{Event: "UserPromptSubmit", Timeout: preToolUseHookTimeoutSec, StatusMessage: "OpenBox governance…", OnFailure: "block"},
	{Event: "PreToolUse", Matcher: "*", Timeout: preToolUseHookTimeoutSec, StatusMessage: "OpenBox governance…", OnFailure: "block"},
	{Event: "PostToolUse", Matcher: "*", Timeout: otherHookTimeoutSec},
	{Event: "PostToolUseFailure", Matcher: "*", Timeout: otherHookTimeoutSec},
	{Event: "Stop", Timeout: otherHookTimeoutSec},
	{Event: "SubagentStop", Timeout: otherHookTimeoutSec},
	{Event: "SubagentStart", Timeout: otherHookTimeoutSec},
	{Event: "PermissionDenied", Matcher: "*", Timeout: otherHookTimeoutSec},
	{Event: "StopFailure", Timeout: otherHookTimeoutSec},
	{Event: "SessionEnd", Timeout: 15},

	// The 21 new hook classes below, with their sync/async split. ConfigChange is the one armed hook: it stays sync so a
	// headless run cannot silently lose a settings-edit decision, and it is
	// the only new row that carries a StatusMessage.
	{Event: "Setup", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "InstructionsLoaded", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "UserPromptExpansion", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "MessageDisplay", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "PermissionRequest", Timeout: otherHookTimeoutSec},
	{Event: "PostToolBatch", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "Notification", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "TaskCreated", Timeout: otherHookTimeoutSec},
	{Event: "TaskCompleted", Timeout: otherHookTimeoutSec},
	{Event: "TeammateIdle", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "ConfigChange", Timeout: preToolUseHookTimeoutSec, StatusMessage: "OpenBox governance…"},
	{Event: "CwdChanged", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "DirectoryAdded", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "FileChanged", Matcher: fileChangedMatcher, Timeout: otherHookTimeoutSec, Async: true},
	{Event: "WorktreeRemove", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "PreCompact", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "PostCompact", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "PreModelSwitch", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "PostModelSwitch", Timeout: otherHookTimeoutSec, Async: true},
	{Event: "Elicitation", Timeout: otherHookTimeoutSec},
	{Event: "ElicitationResult", Timeout: otherHookTimeoutSec},
}

// localHookPath addresses one event's matcher-group array. The event names are
// closed Go constants in localHookEvents and none carries gjson path syntax,
// which TestLocalHookEventNamesCarryNoPathSyntax holds rather than an escaper
// nothing would ever exercise.
func localHookPath(event string) string { return "hooks." + event }

// localHookEntries decodes one event's array into the []any shape sweepStale and
// reconcileLocalHook work on. Only the touched event; the rest stays as bytes.
func localHookEntries(raw []byte, event string) ([]any, error) {
	r := gjson.GetBytes(raw, localHookPath(event))
	if !r.Exists() || r.Type == gjson.Null {
		return nil, nil
	}
	if !r.IsArray() {
		// The old code read a non-array as absent and then overwrote it. Refusing
		// is the same posture as refusing an unparsable file: a shape somebody
		// chose is not ours to replace.
		return nil, fmt.Errorf("hooks.%s is not a JSON array; refusing to rewrite it", event)
	}
	var entries []any
	if err := json.Unmarshal([]byte(r.Raw), &entries); err != nil {
		return nil, fmt.Errorf("parse hooks.%s: %w", event, err)
	}
	return entries, nil
}

// deleteLocalHookEvent takes one event's key out of the document, and the hooks
// block with it once that key was the last one. Removal deletes rather than
// splicing an emptied array back in because encoding/json marshals an emptied
// slice as null, and Claude Code refuses a null event at load -- "must be an
// array of matchers; received null" -- warning once per key on every session
// start. An emptied array would load, but it is the same residue reading as a
// cleanup that failed. A developer's own event keeps the block, exactly as an
// org's own variables keep the env block in gatewayservice.
func deleteLocalHookEvent(raw []byte, event string) ([]byte, error) {
	out, err := sjson.DeleteBytes(raw, localHookPath(event))
	if err != nil {
		return nil, fmt.Errorf("remove hooks.%s: %w", event, err)
	}
	// Not an object is not our shape, and keys left are somebody's to keep.
	if block := gjson.GetBytes(out, "hooks"); !block.IsObject() || len(block.Map()) > 0 {
		return out, nil
	}
	if out, err = sjson.DeleteBytes(out, "hooks"); err != nil {
		return nil, fmt.Errorf("remove the emptied hooks block: %w", err)
	}
	return out, nil
}

// localHookEventIsNull reports the residue the removal above used to leave: the
// key present and null. It is checked separately from localHookEntries, which
// reads absent and null alike as "no entries", because the two need opposite
// treatment -- an absent key is nothing to write, and rewriting the file for it
// would reformat a document in the developer's own repository for no change.
// An empty array is left alone: it is valid, it is silent, and it may be theirs.
func localHookEventIsNull(raw []byte, event string) bool {
	r := gjson.GetBytes(raw, localHookPath(event))
	return r.Exists() && r.Type == gjson.Null
}

// MergeManagedHooks merges OpenBox's hook registrations into one Claude Code
// settings document, the admin-owned managed-settings.json, and returns the
// new bytes with notes on what it replaced. Only the events OpenBox owns are
// rewritten: every other key and every handler that is not OpenBox's keeps
// its bytes, so an IT-owned file stays IT's. OpenBox never adds
// allowManagedHooksOnly, so the developer's own hooks keep running beside
// these. A document that does not parse is refused, never rewritten: sjson
// edits a malformed document without complaint, and a broken managed file
// stops every hook in it applying.
func MergeManagedHooks(before []byte, engine string) (out []byte, notes []string, err error) {
	if len(bytes.TrimSpace(before)) > 0 && !gjson.ValidBytes(before) {
		detail := json.Unmarshal(before, new(any))
		return nil, nil, fmt.Errorf("managed-hooks: the managed settings file is not valid JSON; fix it first: %w", detail)
	}
	out = before
	if len(bytes.TrimSpace(out)) == 0 {
		out, before = []byte("{}"), nil
	}

	stale := map[string][]string{}
	var redundant []string
	for _, ev := range localHookEvents {
		var dropped []string
		var deduped bool
		if out, dropped, deduped, err = mergeEvent(out, ev, engine); err != nil {
			return nil, nil, fmt.Errorf("managed-hooks: %s: %w", ev.Event, err)
		}
		for _, path := range dropped {
			stale[path] = append(stale[path], ev.Event)
		}
		if deduped {
			redundant = append(redundant, ev.Event)
		}
	}
	// A file this created gets readable indentation; one that already ended in
	// a newline keeps it, which sjson's splice can consume.
	out = finishClaudeSettingsWrite(out, before)

	paths := make([]string, 0, len(stale))
	for p := range stale {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		notes = append(notes, fmt.Sprintf("replaced OpenBox hook registrations at a different engine path (old engine %s, events %s)",
			p, strings.Join(stale[p], ", ")))
	}
	if len(redundant) > 0 {
		notes = append(notes, "removed duplicate OpenBox hook registrations (events "+strings.Join(redundant, ", ")+")")
	}
	return out, notes, nil
}

// ManagedHookArg marks a hook command registered in an admin-owned file. A
// hook run without it comes from a user-level entry an older install left,
// and stands down while the managed entry is in place (see the hook runtime),
// so a machine part way through its migration never runs a hook twice.
const ManagedHookArg = "--managed"

// managedHookCommand is the command of one event's handler in the managed
// file.
func managedHookCommand(engine, event string) string {
	return localHookCommand(engine, "hook claude-code "+ManagedHookArg+" "+event)
}

// writeFileAtomic claude Code then cannot parse the settings for that project
// at all: every hook in the file stops applying, which is a governance failure
// that reports itself as nothing. The same reasoning is why the commit goes
// through hookflow's writer: this copy renamed without an fsync, so after a
// crash the settings file could come back zero-length -- unparseable, which is
// the failure above by another route.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	return hookflow.AtomicWriteFile(path, data, perm)
}

// LocalHookAudit is the read-only view of one settings file's OpenBox hook
// registration: which engine(s) it points at, and whether any invocation is
// registered more than once.
type LocalHookAudit struct {
	// SettingsPath is the file inspected, reported whether or not it exists so a
	// reader can see which directory was audited.
	SettingsPath string
	// Present reports whether that file exists. For the user-wide file, absent
	// means this machine was never initialized. For a project file, absent is
	// the ordinary state: an install governs every session without touching one.
	Present bool
	// Engines are the distinct engine paths classified as OpenBox-owned, sorted.
	Engines []string
	// DuplicateEvents are the events where one invocation is registered more than
	// once; the same defect within a single engine path.
	DuplicateEvents []string
	// ShortTimeoutEvents are the events where an OpenBox-owned primary handler
	// (the "hook claude-code <event>" invocation, not the PreToolUse rewake
	// helper, which carries its own much larger spec) is installed with a
	// "timeout" below that event's current spec in localHookEvents. `openbox
	// init` always writes the current spec (reconcileLocalHook rewrites
	// "timeout" on every run), so a lower value here is residue from before a
	// budget increase: this machine's settings file, not the running binary,
	// is stale. Claude Code kills a hook that outruns its timeout, and a
	// killed gated hook is a non-blocking error to Claude Code, so the tool
	// call it was supposed to gate proceeds ungoverned. An absent "timeout" is
	// Claude Code's own default (60s) and is never short.
	ShortTimeoutEvents []string
}

// AuditHooks reports what OpenBox registrations one settings file holds, so
// `openbox doctor` can surface a second engine. It exists so doctor and the
// installer cannot hold two opinions about what "ours" means: both classify
// through ownedLocalHook. The path is a parameter because doctor has two
// levels to report: the user-wide file and the cwd's project file.
func AuditHooks(settingsPath string) (LocalHookAudit, error) {
	audit := LocalHookAudit{SettingsPath: settingsPath}

	raw, err := os.ReadFile(audit.SettingsPath)
	if os.IsNotExist(err) {
		return audit, nil
	}
	if err != nil {
		return audit, fmt.Errorf("local-hooks: read %s: %w", audit.SettingsPath, err)
	}
	audit.Present = true
	settings := map[string]any{}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return audit, fmt.Errorf("local-hooks: %s is not valid JSON: %w", audit.SettingsPath, err)
	}
	hooks, _ := settings["hooks"].(map[string]any)

	engines := map[string]bool{}
	for _, ev := range localHookEvents {
		entries, _ := hooks[ev.Event].([]any)
		counts := map[string]int{}
		shortTimeout := false
		for _, e := range entries {
			entry, _ := e.(map[string]any)
			inner, _ := entry["hooks"].([]any)
			for _, h := range inner {
				hook, _ := h.(map[string]any)
				hookType, _ := hook["type"].(string)
				command, _ := hook["command"].(string)
				path, ok := ownedLocalHook(hookType, command, ev.Event)
				if !ok {
					continue
				}
				engines[path] = true
				_, invocation, _ := splitEngineToken(strings.TrimSpace(command))
				counts[invocation]++
				// Only the event's own primary handler carries this event's spec;
				// PreToolUse's "rewake claude-code" helper is a different invocation
				// with its own much larger timeout (rewakeHookTimeoutSec) and would
				// false-flag against ev.Timeout otherwise.
				if invocation != "hook claude-code "+ev.Event {
					continue
				}
				if raw, present := hook["timeout"]; present {
					// JSON numbers decode as float64 through map[string]any.
					if got, ok := raw.(float64); ok && got < float64(ev.Timeout) {
						shortTimeout = true
					}
				}
			}
		}
		for _, n := range counts {
			if n > 1 {
				audit.DuplicateEvents = append(audit.DuplicateEvents, ev.Event)
				break
			}
		}
		if shortTimeout {
			audit.ShortTimeoutEvents = append(audit.ShortTimeoutEvents, ev.Event)
		}
	}
	for e := range engines {
		audit.Engines = append(audit.Engines, e)
	}
	sort.Strings(audit.Engines)
	return audit, nil
}

func ownedLocalHook(hookType, command, event string) (engine string, ok bool) {
	if hookType != "command" {
		return "", false
	}
	token, rest, ok := splitEngineToken(strings.TrimSpace(command))
	if !ok {
		return "", false
	}
	if rest != "hook claude-code "+event && rest != "hook claude-code "+ManagedHookArg+" "+event && rest != "rewake claude-code" {
		return "", false
	}
	return unquoteHookCommand(token), true
}

func splitEngineToken(cmd string) (engine, rest string, ok bool) {
	if cmd == "" {
		return "", "", false
	}
	if cmd[0] == '"' {
		end := strings.IndexByte(cmd[1:], '"')
		if end < 0 {
			return "", "", false // unterminated quote; not our shape
		}
		return cmd[1 : end+1], strings.TrimSpace(cmd[end+2:]), true
	}
	if i := strings.IndexByte(cmd, ' '); i >= 0 {
		return cmd[:i], strings.TrimSpace(cmd[i+1:]), true
	}
	return cmd, "", true
}

// reconcileLocalHook it never touches a foreign hook, another of our
// invocations (the rewake watcher has its own command), or the group matcher.
// async is set or deleted exactly as statusMessage already is: that symmetry
// is what keeps a re-run of `openbox init` against an existing install from
// leaving a stale "async" key on an upgraded row (e.g. ConfigChange, whose
// Async is false). onFailure follows the same rule, so an install that predates
// it gains it on the gated rows and no other row keeps a stale one.
func reconcileLocalHook(entries []any, command string, timeoutSec int, statusMessage string, async bool, onFailure string) []any {
	want := unquoteHookCommand(command)
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		inner, _ := entry["hooks"].([]any)
		for _, h := range inner {
			hook, _ := h.(map[string]any)
			got, _ := hook["command"].(string)
			if unquoteHookCommand(got) != want {
				continue
			}
			hook["timeout"] = timeoutSec
			if statusMessage != "" {
				hook["statusMessage"] = statusMessage
			} else {
				delete(hook, "statusMessage")
			}
			if async {
				hook["async"] = true
			} else {
				delete(hook, "async") // never leave "async": false; absent and false must not be two states
			}
			if onFailure != "" {
				hook["onFailure"] = onFailure
			} else {
				delete(hook, "onFailure")
			}
		}
	}
	return entries
}

func hasLocalHookCommand(entries []any, command string) bool {
	want := unquoteHookCommand(command)
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		inner, _ := entry["hooks"].([]any)
		for _, h := range inner {
			hook, _ := h.(map[string]any)
			got, _ := hook["command"].(string)
			if unquoteHookCommand(got) == want {
				return true
			}
		}
	}
	return false
}

// unquoteHookCommand quotes never appear inside an engine path or an event
// name, so removing them all is sufficient and needs no parsing.
func unquoteHookCommand(command string) string {
	return strings.ReplaceAll(command, `"`, "")
}

// localHookCommand every hook in that project then fails to start, silently,
// with no error at install time.
func localHookCommand(engine, args string) string {
	return `"` + engine + `" ` + args
}
