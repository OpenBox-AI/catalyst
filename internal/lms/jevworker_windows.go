package lms

import (
	"context"
	"net"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func jevRuntimeRoot() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
}

func detachJevWorker(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
}

func jevPipe(dir string) (string, string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", "", err
	}
	sid := user.User.Sid.String()
	return `\\.\pipe\` + filepath.Base(dir) + "-" + sid, sid, nil
}

func listenJev(dir string) (net.Listener, error) {
	name, sid, err := jevPipe(dir)
	if err != nil {
		return nil, err
	}
	return winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")"})
}

func dialJev(ctx context.Context, dir string) (net.Conn, error) {
	name, _, err := jevPipe(dir)
	if err != nil {
		return nil, err
	}
	return winio.DialPipeContext(ctx, name)
}

func jevPeerPID(conn net.Conn) int {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return 0
	}
	// Refuse a pipe pre-created by another account before sending evidence.
	var pid uint32
	fd, ok := conn.(interface{ Fd() uintptr })
	if !ok || windows.GetNamedPipeServerProcessId(windows.Handle(fd.Fd()), &pid) != nil || !jevSameUser(pid, user.User.Sid.String()) {
		return 0
	}
	return int(pid)
}

func jevSameUser(pid uint32, sid string) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var token windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	return err == nil && user.User.Sid.String() == sid
}
