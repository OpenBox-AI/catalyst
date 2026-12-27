//go:build darwin || linux || windows

package hookflow

// UseResourceSocketForTest points the hooks at the resource lane socket sock
// (a test lane: a socket under a temporary OpenBox home is too long for a
// unix socket path on macOS) and returns the restore. Tests only.
func UseResourceSocketForTest(sock string) (restore func()) {
	old := resourceSocket
	resourceSocket = func() string { return sock }
	return func() { resourceSocket = old }
}
