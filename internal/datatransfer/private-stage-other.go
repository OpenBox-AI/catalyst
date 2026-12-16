//go:build !windows

package datatransfer

import (
	"errors"
	"os"
)

func MkdirPrivate(path string) error { return os.Mkdir(path, 0o700) }

func TempPrivateDir(parent, prefix string) (string, error) {
	return os.MkdirTemp(parent, prefix)
}

func CheckPrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("directory is not private")
	}
	return nil
}
