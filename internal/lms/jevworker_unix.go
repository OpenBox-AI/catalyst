//go:build !windows

package lms

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

func jevRuntimeRoot() (string, error) {
	dir := filepath.Join("/tmp", "openbox-"+strconv.Itoa(os.Getuid()))
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if fi, err := os.Lstat(dir); err != nil || !ownPrivateDir(fi) {
		return "", jevNativeUnavailable()
	}
	return dir, nil
}

func detachJevWorker(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func listenJev(dir string) (net.Listener, error) {
	path := filepath.Join(dir, "score.sock")
	// Only the holder of worker.lock may remove a stale socket.
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(path)
	}
	return net.Listen("unix", path)
}

func dialJev(ctx context.Context, dir string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "score.sock"))
}
