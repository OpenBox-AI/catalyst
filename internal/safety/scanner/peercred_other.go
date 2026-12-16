//go:build !darwin && !linux && !windows

package scanner

import (
	"errors"
	"net"
	"os"
)

// errNoPeerCred refuses every peer where the platform cannot name one.
var errNoPeerCred = errors.New("peer credentials are not available on this platform")

func peerUID(*net.UnixConn) (int, error) { return -1, errNoPeerCred }

func fileOwner(*os.File) (int, error) { return -1, errNoPeerCred }
