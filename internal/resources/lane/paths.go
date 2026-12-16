package lane

import "path/filepath"

// SocketName and LockName are the lane's files in its directory.
const (
	SocketName = "resources.sock"
	LockName   = "resources.lock"
)

// SocketPath is the lane's socket in dir.
func SocketPath(dir string) string { return filepath.Join(dir, SocketName) }
