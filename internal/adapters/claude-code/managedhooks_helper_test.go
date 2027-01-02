package claudecode

import (
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// writeHooks merges OpenBox's managed hooks into the settings file at path,
// as the elevated admin step does into the managed file: the tests that
// check the merge's byte preservation, quoting and stale-engine sweep read
// the result from disk.
func writeHooks(path, engine string) error {
	_, err := writeHooksNotes(path, engine)
	return err
}

// writeHooksNotes is writeHooks returning the merge's notes on what it
// replaced or de-duplicated.
func writeHooksNotes(path, engine string) ([]string, error) {
	before, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	out, notes, err := MergeManagedHooks(before, engine)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return notes, hookflow.AtomicWriteFile(path, out, 0o644)
}

// managedEventEntry is one event's matcher-group array holding OpenBox's
// managed primary handler at engine with the given timeout.
func managedEventEntry(engine, event string, timeout int) []any {
	hook := map[string]any{"type": "command", "command": managedHookCommand(engine, event), "timeout": timeout}
	return []any{map[string]any{"matcher": "*", "hooks": []any{hook}}}
}
