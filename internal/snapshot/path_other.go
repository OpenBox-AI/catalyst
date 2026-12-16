//go:build !windows

package snapshot

// longPath is the path as the operating system wants it: unchanged here.
func longPath(p string) string { return p }
