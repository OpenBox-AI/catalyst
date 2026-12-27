package lms

import "net"

// jevSignedVerdicts: on macOS a unix socket's peer (its pid, and its audit
// token too) is whichever process last used the socket, as that process is
// now, so a stranger that listens and then execs the engine passes any such
// check. The worker proves itself with a signed verdict instead
// (jevproof.go).
const jevSignedVerdicts = true

func jevPeerTrusted(net.Conn, string) bool { return true }
