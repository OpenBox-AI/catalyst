//go:build !windows

package scanner

// ValidateSocketPath checks platform-specific scanner address restrictions.
func ValidateSocketPath(string) error { return nil }
