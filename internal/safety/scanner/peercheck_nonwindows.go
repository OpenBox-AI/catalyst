//go:build !windows

package scanner

import (
	"errors"
	"net"
)

func verifyScannerPeer(_ *net.UnixConn, expectedWindowsPID uint32) error {
	if expectedWindowsPID != 0 {
		return errors.New("cannot verify a Windows scanner PID on this platform")
	}
	return nil
}
