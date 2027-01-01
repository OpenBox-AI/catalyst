package codex

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/pelletier/go-toml/v2"
)

// Codex reads admin-owned hooks from requirements.toml ([[hooks.<Event>]]
// groups, each with [[hooks.<Event>.hooks]] command handlers), which skip hook
// trust and cannot be removed or disabled from ~/.codex. OpenBox's handlers
// sit in one block it owns, between the two marker lines below, appended after
// everything IT wrote: every byte outside the block is IT's and is never
// rewritten. The install never sets allow_managed_hooks_only, so the
// developer's own Codex hooks keep running beside these.

const (
	managedBlockBegin = "# BEGIN OpenBox managed hooks (written by the OpenBox install; edits inside this block are replaced)"
	managedBlockEnd   = "# END OpenBox managed hooks"
)

// ManagedHookArg marks a hook command registered in the admin-owned file (see
// the Claude Code adapter's constant of the same name).
const ManagedHookArg = "--managed"

// ErrManagedConflict is a requirements file OpenBox will not add to without
// rewriting entries that are not its own.
var ErrManagedConflict = errors.New("codex requirements conflict")

// MergeManagedRequirements returns requirements.toml with OpenBox's block for
// engine in place of any earlier one. It refuses a document that does not
// parse, one where IT already registers OpenBox's handlers outside the block,
// and one whose [features] table leaves hooks anything but on: OpenBox cannot
// pin the feature there without editing IT's table.
func MergeManagedRequirements(before []byte, engine string) ([]byte, error) {
	rest, _, err := stripManagedBlock(before)
	if err != nil {
		return nil, err
	}
	doc, err := parseRequirements(rest)
	if err != nil {
		return nil, err
	}
	if foreignOpenBoxHandlers(doc) {
		return nil, fmt.Errorf("%w: the requirements already register OpenBox's hooks outside OpenBox's own block "+
			"(an IT deployment of the template); remove those entries or leave the hooks to IT", ErrManagedConflict)
	}
	pin := true
	if f, ok := doc["features"]; ok {
		table, isTable := f.(map[string]any)
		on, _ := table["hooks"].(bool)
		if !isTable || !on {
			return nil, fmt.Errorf("%w: IT's [features] table does not set hooks = true, and OpenBox will not edit "+
				"IT's table; add hooks = true under [features]", ErrManagedConflict)
		}
		pin = false
	}

	var b strings.Builder
	// IT's bytes as they are, then exactly one newline before the block, which
	// removal takes off again: IT's file comes back byte for byte, final
	// newline or not.
	b.Write(rest)
	if len(rest) > 0 {
		b.WriteString("\n")
	}
	b.WriteString(managedBlockBegin + "\n")
	if pin {
		b.WriteString("\n# Pins the hooks feature on; a local features.hooks = false cannot turn the hook off.\n[features]\nhooks = true\n")
	}
	for _, ev := range hookedEvents {
		fmt.Fprintf(&b, "\n[[hooks.%s]]\n", ev)
		if ev == HookPreToolUse || ev == HookPostToolUse {
			b.WriteString("matcher = \"*\"\n")
		}
		fmt.Fprintf(&b, "\n[[hooks.%s.hooks]]\ntype = \"command\"\ncommand = %s\ntimeout = %d\n",
			ev, tomlBasicString(managedCodexCommand(engine, string(ev))), timeoutFor(ev))
	}
	b.WriteString(managedBlockEnd + "\n")
	out := []byte(b.String())

	parsed, err := parseRequirements(out)
	if err != nil {
		return nil, fmt.Errorf("%w: OpenBox's block does not fit this requirements file: %v", ErrManagedConflict, err)
	}
	if !ManagedRequirementsInstalled(out) || !hooksPinned(parsed) {
		return nil, fmt.Errorf("%w: the merged requirements do not read back with OpenBox's hooks pinned on", ErrManagedConflict)
	}
	return out, nil
}

// RemoveManagedRequirements takes OpenBox's block out and leaves every other
// byte as it was. removed is false when there was no block.
func RemoveManagedRequirements(before []byte) (out []byte, removed bool, err error) {
	rest, found, err := stripManagedBlock(before)
	if err != nil || !found {
		return before, false, err
	}
	if _, err := parseRequirements(rest); err != nil {
		return nil, false, err
	}
	return rest, true, nil
}

// ManagedRequirementsInstalled reports whether the document carries OpenBox's
// managed handler for every event OpenBox registers.
func ManagedRequirementsInstalled(doc []byte) bool {
	parsed, err := parseRequirements(doc)
	if err != nil {
		return false
	}
	hooks, _ := parsed["hooks"].(map[string]any)
	for _, ev := range hookedEvents {
		found := false
		groups, _ := hooks[string(ev)].([]any)
		for _, g := range groups {
			group, _ := g.(map[string]any)
			handlers, _ := group["hooks"].([]any)
			for _, h := range handlers {
				handler, _ := h.(map[string]any)
				cmd := managedHandlerCommand(handler)
				engine, rest, ok := managedEngineToken(cmd)
				if ok && rest == "hook codex "+ManagedHookArg+" "+string(ev) {
					// Older Windows registrations still identify the engine to migrate.
					want, windows := devconfig.WindowsCodexHookCommand(engine, string(ev))
					found = found || !windows || cmd == want
				}
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// ManagedRequirementsEngines returns the engine path of every OpenBox handler
// in a requirements document, inside OpenBox's block or not, each once and in
// a stable order: what the hooks run. A document that does not parse has none.
func ManagedRequirementsEngines(doc []byte) []string {
	parsed, err := parseRequirements(doc)
	if err != nil {
		return nil
	}
	hooks, _ := parsed["hooks"].(map[string]any)
	events := make([]string, 0, len(hooks))
	for ev := range hooks {
		events = append(events, ev)
	}
	sort.Strings(events)
	var engines []string
	seen := map[string]bool{}
	for _, ev := range events {
		groups, _ := hooks[ev].([]any)
		for _, g := range groups {
			group, _ := g.(map[string]any)
			handlers, _ := group["hooks"].([]any)
			for _, h := range handlers {
				handler, _ := h.(map[string]any)
				cmd := managedHandlerCommand(handler)
				engine, rest, ok := managedEngineToken(cmd)
				if ok && ownedInvocation.MatchString(rest) && !seen[engine] {
					seen[engine] = true
					engines = append(engines, engine)
				}
			}
		}
	}
	return engines
}

// ManagedHooksPinned reports whether the document pins [features] hooks on.
func ManagedHooksPinned(doc []byte) bool {
	parsed, err := parseRequirements(doc)
	return err == nil && hooksPinned(parsed)
}

func hooksPinned(doc map[string]any) bool {
	features, _ := doc["features"].(map[string]any)
	on, _ := features["hooks"].(bool)
	return on
}

func managedHandlerCommand(handler map[string]any) string {
	if handler["type"] != "command" {
		return ""
	}
	if runtime.GOOS == "windows" {
		if override, exists := handler["command_windows"]; exists {
			command, _ := override.(string)
			return command
		}
	}
	command, _ := handler["command"].(string)
	return command
}

func managedCodexCommand(engine, event string) string {
	if cmd, windows := devconfig.WindowsCodexHookCommand(engine, event); windows {
		return cmd
	}
	cmd := `"` + engine + `" hook codex ` + ManagedHookArg + " " + event
	if HookName(event).Gated() {
		cmd += devconfig.CodexGateFallback
	}
	return cmd
}

// ManagedRequirementsOutdated reports a gated handler this installer wrote on
// macOS or Linux before it added CodexGateFallback. The handler still governs,
// so it counts as installed, but setup rewrites it. The unquoted spelling comes
// from the fleet template: IT owns that file and updates it.
func ManagedRequirementsOutdated(doc []byte) bool {
	parsed, err := parseRequirements(doc)
	if err != nil {
		return false
	}
	hooks, _ := parsed["hooks"].(map[string]any)
	for ev := range gatedHooks {
		groups, _ := hooks[string(ev)].([]any)
		for _, g := range groups {
			group, _ := g.(map[string]any)
			handlers, _ := group["hooks"].([]any)
			for _, h := range handlers {
				handler, _ := h.(map[string]any)
				cmd := managedHandlerCommand(handler)
				engine, rest, ok := managedEngineToken(cmd)
				if ok && rest == "hook codex "+ManagedHookArg+" "+string(ev) && strings.HasPrefix(cmd, `"/`) &&
					cmd != managedCodexCommand(engine, string(ev)) {
					return true
				}
			}
		}
	}
	return false
}

// Read the installed engine so setup can verify its target during an upgrade.
// The Windows launcher is recognized only in the form written by OpenBox.
func managedEngineToken(cmd string) (engine, rest string, ok bool) {
	cmd = strings.TrimSpace(cmd)
	if strings.Contains(cmd, "\n") || len(cmd) > 2 && cmd[0] != '"' && cmd[2] == '"' {
		return devconfig.SplitWindowsCodexHookCommand(cmd)
	}
	return stripEngineToken(strings.TrimSuffix(cmd, devconfig.CodexGateFallback))
}

// stripManagedBlock removes the lines from the begin marker to the end marker
// (and the blank line that separated the block from IT's content). A begin
// without an end is refused: where the block stops cannot be told.
func stripManagedBlock(doc []byte) (rest []byte, found bool, err error) {
	lines := strings.SplitAfter(string(doc), "\n")
	begin, end := -1, -1
	for i, l := range lines {
		switch strings.TrimRight(l, "\r\n") {
		case managedBlockBegin:
			if begin >= 0 {
				return nil, false, fmt.Errorf("%w: OpenBox's block appears twice", ErrManagedConflict)
			}
			begin = i
		case managedBlockEnd:
			if begin >= 0 && end < 0 {
				end = i
			}
		}
	}
	if begin < 0 {
		return doc, false, nil
	}
	if end < 0 {
		return nil, false, fmt.Errorf("%w: OpenBox's block has no end marker; fix the file by hand", ErrManagedConflict)
	}
	head := strings.Join(lines[:begin], "")
	tail := strings.Join(lines[end+1:], "")
	// The one newline the merge put before the block is OpenBox's.
	head = strings.TrimSuffix(head, "\n")
	return []byte(head + tail), true, nil
}

func parseRequirements(doc []byte) (map[string]any, error) {
	parsed := map[string]any{}
	if len(bytes.TrimSpace(doc)) == 0 {
		return parsed, nil
	}
	if err := toml.Unmarshal(doc, &parsed); err != nil {
		return nil, fmt.Errorf("the requirements file is not valid TOML; fix it first: %w", err)
	}
	return parsed, nil
}

// foreignOpenBoxHandlers reports an OpenBox handler in the document outside
// OpenBox's block (the block is stripped before this is asked).
func foreignOpenBoxHandlers(doc map[string]any) bool {
	hooks, _ := doc["hooks"].(map[string]any)
	for _, v := range hooks {
		groups, _ := v.([]any)
		for _, g := range groups {
			group, _ := g.(map[string]any)
			handlers, _ := group["hooks"].([]any)
			for _, h := range handlers {
				handler, _ := h.(map[string]any)
				cmd := managedHandlerCommand(handler)
				if _, rest, ok := managedEngineToken(cmd); ok && ownedInvocation.MatchString(rest) {
					return true
				}
			}
		}
	}
	return false
}

// tomlBasicString quotes s as a TOML basic string.
func tomlBasicString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
