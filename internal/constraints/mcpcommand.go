package constraints

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// MaxCheckedCommandBytes is the complete command that fits in a CEL input.
const MaxCheckedCommandBytes = 8 << 10

// ProjectMCPCommand returns shell input for the verified single-command
// contract. Callers must evaluate it at ExecutionCWD alongside the native
// operation. A nil input without an error means no supported command was
// established. Errors mean a verified command requires unresolved handling.
func ProjectMCPCommand(tool string, input json.RawMessage, invocation *MCPInvocation) (json.RawMessage, error) {
	if invocation == nil || !invocation.Verified || invocation.Operation != "run_command" {
		return nil, nil
	}
	selector := MCPSelector{Version: 1, Server: invocation.Server, Operation: invocation.Operation}
	if selector.Validate() != nil || invocation.Discovery || invocation.NonMCP || invocation.Incomplete ||
		tool != "mcp__"+invocation.Server+"__"+invocation.Operation || !filepath.IsAbs(invocation.ExecutionCWD) {
		return nil, errors.New("connected command identity or working directory unresolved")
	}
	// Decode the single key explicitly. Struct decoding accepts case aliases
	// and overwrites duplicate keys. Never let a truncated prefix reach CEL.
	invalid := errors.New("connected command arguments invalid or exceed coverage")
	if len(input) > 6*MaxCheckedCommandBytes+256 || !utf8.Valid(input) || !json.Valid(input) {
		return nil, invalid
	}
	d := json.NewDecoder(bytes.NewReader(input))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil, invalid
	}
	if key, err := d.Token(); err != nil || key != "command" {
		return nil, invalid
	}
	var command string
	if err := d.Decode(&command); err != nil || d.More() || len(command) > MaxCheckedCommandBytes || strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) || strings.ContainsRune(command, utf8.RuneError) {
		return nil, invalid
	}
	return input, nil
}
