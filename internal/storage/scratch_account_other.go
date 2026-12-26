//go:build !windows

package storage

import (
	"errors"
	"fmt"
	"os"
	"strconv"
)

func scratchAccount() string { return strconv.Itoa(os.Getuid()) }

// privateDir makes dir (mode 0700) or checks the one there: a real folder,
// not a link, owned by this account.
func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		if errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
		} else {
			return err
		}
	}
	id, err := lstatIdent(dir)
	if err != nil {
		return err
	}
	if id.Kind != "dir" || id.Uid != ownUID() {
		return fmt.Errorf("storage: %s is not a folder owned by this account; not used", dir)
	}
	return os.Chmod(dir, 0o700)
}
