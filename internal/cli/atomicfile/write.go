//go:build !windows

// Package atomicfile writes a file atomically. A crash or a full disk part-way
// through a plain os.WriteFile truncates ~/.claude/settings.json to invalid
// JSON; and every reader here refuses to rewrite a file it cannot parse, so
// that truncation would block its own repair. Atomicity bounds the damage to a
// lost update rather than a corrupt file; a lock is what would close the race,
// and this package deliberately does not claim to have one.
//
// Both branches write a temp file, fsync it, and rename. Neither fsyncs the
// parent directory, so a power failure can lose the rename -- leaving the
// previous file whole, which is the bound above. Two implementations of one
// guarantee, not two guarantees.
package atomicfile

import (
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"os"

	"github.com/google/renameio/v2"
)

// Write writes data to path atomically, creating a new file with perm. A
// caller that requires a mode; the activation record, which can hold a
// displaced relay URL with an embedded credential; must chmod after writing
// rather than trust this argument.
func Write(path string, data []byte, perm os.FileMode) error {
	if err := setuptransaction.BeforeWrite(path, data, perm); err != nil {
		return err
	}
	return renameio.WriteFile(path, data, perm)
}
