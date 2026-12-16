//go:build windows

package snapshot

import (
	"path/filepath"
	"strings"
)

// longPath prefixes an absolute path with \\?\ so paths over the legacy
// 260-character limit work.
func longPath(p string) string {
	if len(p) < 240 || strings.HasPrefix(p, `\\?\`) || !filepath.IsAbs(p) {
		return p
	}
	if strings.HasPrefix(p, `\\`) {
		return `\\?\UNC\` + p[2:]
	}
	return `\\?\` + p
}
