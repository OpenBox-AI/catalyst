//go:build !darwin && !windows

package lms

import (
	"net"
	"os"
)

// jevSignedVerdicts is false where the worker is checked by the program
// serving its socket. On Linux that check cannot establish the peer's
// identity against the same user: SO_PEERCRED's pid names the process as it
// is when asked, which a stranger can become by exec. Linux is not a release
// target; Windows has its own check (jevworker_windows.go).
const jevSignedVerdicts = false

// jevPeerTrusted reports whether the program serving conn is engine.
func jevPeerTrusted(conn net.Conn, engine string) bool {
	pid := jevPeerPID(conn)
	if pid <= 0 {
		return false
	}
	peer, err := os.Stat(processExecutable(pid))
	if err != nil {
		return false
	}
	trusted, err := os.Stat(engine)
	return err == nil && os.SameFile(peer, trusted)
}
