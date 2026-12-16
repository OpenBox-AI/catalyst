package shellcmd

import (
	"encoding/json"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// FromToolInput reads the shell command of a tool input: a "command" (or
// "cmd") string, or an argv list (Codex), quoted back into one command line.
func FromToolInput(input json.RawMessage) (string, bool) {
	var args struct {
		Command json.RawMessage `json:"command"`
		Cmd     json.RawMessage `json:"cmd"`
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return "", false
	}
	raw := args.Command
	if len(raw) == 0 {
		raw = args.Cmd
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	var argv []string
	if err := json.Unmarshal(raw, &argv); err != nil || len(argv) == 0 {
		return "", false
	}
	parts := make([]string, 0, len(argv))
	for _, a := range argv {
		q, err := syntax.Quote(a, syntax.LangBash)
		if err != nil {
			return "", false
		}
		parts = append(parts, q)
	}
	return strings.Join(parts, " "), true
}
