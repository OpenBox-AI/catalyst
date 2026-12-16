//go:build !windows

package hookflow

import (
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"os"

	"github.com/google/renameio/v2"
)

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := setuptransaction.BeforeWrite(path, data, perm); err != nil {
		return err
	}
	t, err := renameio.NewPendingFile(path, renameio.WithStaticPermissions(perm))
	if err != nil {
		return err
	}
	defer t.Cleanup()
	if _, err := t.Write(data); err != nil {
		return err
	}
	return t.CloseAtomicallyReplace()
}
