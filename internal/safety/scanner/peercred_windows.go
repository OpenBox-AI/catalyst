//go:build windows

package scanner

import (
	"errors"
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/windows"
)

// SIO_AF_UNIX_GETPEERPID is _WSAIOR(IOC_VENDOR, 256), from the Windows SDK
// shared/afunix.h. The result is ULONG, even on 64-bit Windows.
const sioAFUnixGetPeerPID = 0x58000100

func peerUID(c *net.UnixConn) (int, error) {
	return peerUIDForPID(c, 0)
}

func verifyScannerPeer(c *net.UnixConn, expected uint32) error {
	_, err := peerUIDForPID(c, expected)
	return err
}

func peerUIDForPID(c *net.UnixConn, expected uint32) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	var output [4]byte
	var returned uint32
	var inner error
	if err := raw.Control(func(fd uintptr) {
		inner = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0, &output[0], uint32(len(output)), &returned, nil, 0)
	}); err != nil {
		return -1, err
	}
	if inner != nil {
		return -1, fmt.Errorf("scanner peer PID: %w", inner)
	}
	pid, err := decodeWindowsPeerPID(output, returned, expected)
	if err != nil {
		return -1, err
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return -1, err
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return -1, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return -1, err
	}
	return currentUserUID(user.User.Sid)
}

func fileOwner(f *os.File) (int, error) {
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return -1, err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return -1, err
	}
	return currentUserUID(owner)
}

// Windows has no numeric Unix uid. Return os.Getuid's sentinel only AFTER
// comparing the account SID; unsupported identities and lookup failures refuse.
func currentUserUID(owner *windows.SID) (int, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return -1, err
	}
	if owner == nil || !owner.Equals(user.User.Sid) {
		return -1, errors.New("not owned by the scanner's Windows account")
	}
	return os.Getuid(), nil
}
