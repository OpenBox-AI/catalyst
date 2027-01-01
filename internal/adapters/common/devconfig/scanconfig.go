package devconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ErrMalformedScanConfig deliberately carries no provider text. Decoder errors
// can quote configuration keys and values.
var ErrMalformedScanConfig = errors.New("malformed scan configuration")

// ScanCommand is the allowlist for a command read from provider config.
type ScanCommand struct {
	Command string   `json:"command" toml:"command"`
	Args    []string `json:"args" toml:"args"`
}

// Text gives the local evaluator only the command and its arguments.
func (c ScanCommand) Text() string {
	if len(c.Args) == 0 {
		return c.Command
	}
	return c.Command + " " + strings.Join(c.Args, " ")
}

type scanHookGroup[Handler any] struct {
	Hooks []Handler `json:"hooks"`
}

// ScanHookConfig retains only the event, matcher-group and handler structure
// shared by the providers' hook files.
type ScanHookConfig[Handler any] struct {
	Hooks map[string][]scanHookGroup[Handler] `json:"hooks"`
}

// Handlers visits events in sorted order and preserves each event's group and
// handler ordering.
func (c ScanHookConfig[Handler]) Handlers(visit func(Handler)) {
	for _, event := range slices.Sorted(maps.Keys(c.Hooks)) {
		for _, group := range c.Hooks[event] {
			for _, h := range group.Hooks {
				visit(h)
			}
		}
	}
}

// ScanHook is the command handler shape shared by Claude Code and Codex.
type ScanHook struct {
	Type     string `json:"type"`
	Selector string `json:"-"`
	// Codex only: the command for Windows, under either of its names.
	CommandWindows      string `json:"commandWindows"`
	CommandWindowsAlias string `json:"command_windows"`
	ScanCommand
}

// ParseScanHooks reads only the command handler fields.
func ParseScanHooks(data []byte) ([]ScanHook, error) {
	var doc *ScanHookConfig[ScanHook]
	if json.Unmarshal(data, &doc) != nil || doc == nil {
		return nil, ErrMalformedScanConfig
	}
	var hooks []ScanHook
	for _, event := range slices.Sorted(maps.Keys(doc.Hooks)) {
		for groupIndex, group := range doc.Hooks[event] {
			for hookIndex, h := range group.Hooks {
				h.Selector = fmt.Sprintf("hooks[%q][%d].hooks[%d]", event, groupIndex, hookIndex)
				hooks = append(hooks, h)
			}
		}
	}
	return hooks, nil
}
