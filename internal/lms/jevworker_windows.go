package lms

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// On Windows the worker is checked by the program serving its pipe: the pipe's
// DACL limits serving it to this account, and Windows has no exec to swap a
// checked process's program. The check is not a boundary against this account
// itself, which can inject into a genuine engine; and the pid the pipe reports
// is recorded at connect time, so a server that hands its pipe to another
// process and exits leaves a pid that may be reused before it is opened.
const jevSignedVerdicts = false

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

// jevPeerTrusted reports whether the program serving conn is engine, running as
// this account. The pipe's server pid is looked up once; the account and the program
// are read through one handle to it, which keeps the pid from being given to another
// process while they are checked.
func jevPeerTrusted(conn net.Conn, engine string) bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	var pid uint32
	fd, ok := conn.(interface{ Fd() uintptr })
	if !ok || windows.GetNamedPipeServerProcessId(windows.Handle(fd.Fd()), &pid) != nil {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	// Refuse a pipe pre-created by another account before sending evidence.
	if !jevSameUser(h, user.User.Sid.String()) {
		return false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil {
		return false
	}
	peer, err := os.Stat(windows.UTF16ToString(buf[:size]))
	if err != nil {
		return false
	}
	trusted, err := os.Stat(engine)
	return err == nil && os.SameFile(peer, trusted)
}

func jevSameUser(h windows.Handle, sid string) bool {
	var token windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	return err == nil && user.User.Sid.String() == sid
}
