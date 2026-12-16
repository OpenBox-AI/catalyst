//go:build windows

package scanner

import (
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"path/filepath"
	"strings"
)

// ValidateSocketPath checks Windows AF_UNIX's 108-byte sockaddr_un, including
// the trailing NUL. Keep the socket in its safety directory, not a shared temp path.
func ValidateSocketPath(path string) error {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || len(path) > 107 {
		return fmt.Errorf("scanner: Windows socket path must be absolute and at most 107 UTF-8 bytes; choose a shorter OpenBox home (path is %d bytes)", len(path))
	}
	return store.ValidatePrivateDir(filepath.Dir(path))
}
