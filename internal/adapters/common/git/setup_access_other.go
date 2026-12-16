//go:build !unix

package git

import "os"

// Git for Windows invokes hook scripts without Unix execute permissions.
func hookExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
