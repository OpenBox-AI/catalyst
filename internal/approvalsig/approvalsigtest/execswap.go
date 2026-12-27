//go:build darwin || linux

package approvalsigtest

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The exec-swap impostor: a process that opens or listens on a local socket,
// leaves the descriptor with a helper, then becomes the genuine program by
// exec. The operating system reports a socket's peer as the last process to
// use it, as that process is now, so a check made before the helper next
// touches the socket sees the genuine program. These fixtures stage that
// attack with the test binary as "the genuine program", so a peer check that
// trusts the kernel's account of the peer passes them, and one that needs the
// peer to prove itself in the exchange does not.

const (
	roleEnv   = "OPENBOX_TEST_EXECSWAP_ROLE"
	sockEnv   = "OPENBOX_TEST_EXECSWAP_SOCK"
	dataEnv   = "OPENBOX_TEST_EXECSWAP_DATA"
	markEnv   = "OPENBOX_TEST_EXECSWAP_MARK"
	recordEnv = "OPENBOX_TEST_EXECSWAP_RECORD"
	helperEnv = "OPENBOX_TEST_EXECSWAP_HELPER"
	greetEnv  = "OPENBOX_TEST_EXECSWAP_GREET"
)

// helperDelay is how long the impostor's helper leaves the socket untouched
// after the exec: the window in which the victim checks its peer.
const helperDelay = 1500 * time.Millisecond

// ExecSwapMain runs the impostor role this test binary was started as, and
// exits; it returns at once when the binary was not started as one. Call it
// first in the TestMain of a package that uses ImpostorListener or
// ImpostorDial.
func ExecSwapMain() {
	role := os.Getenv(roleEnv)
	if role == "" {
		return
	}
	if err := runRole(role); err != nil {
		fmt.Fprintf(os.Stderr, "exec-swap %s: %v\n", role, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func runRole(role string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	switch role {
	case "listen":
		// Listen, hand the listener to a helper that accepts only after the
		// delay, then become the genuine program.
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: os.Getenv(sockEnv), Net: "unix"})
		if err != nil {
			return err
		}
		f, err := l.File()
		if err != nil {
			return err
		}
		helper := exec.Command("/bin/sh", "-c", "sleep "+seconds(helperDelay)+`; exec "$0"`, self)
		helper.Env = withRole("relay")
		helper.ExtraFiles = []*os.File{f}
		if err := helper.Start(); err != nil {
			return err
		}
		return becomeGenuine(self, helper.Process.Pid)
	case "dial":
		// Connect and send the request, leave the connection with a helper
		// that never touches it, then become the genuine program.
		c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: os.Getenv(sockEnv), Net: "unix"})
		if err != nil {
			return err
		}
		if _, err := c.Write([]byte(os.Getenv(dataEnv))); err != nil {
			return err
		}
		f, err := c.File()
		if err != nil {
			return err
		}
		helper := exec.Command("/bin/sleep", "10")
		helper.ExtraFiles = []*os.File{f}
		if err := helper.Start(); err != nil {
			return err
		}
		return becomeGenuine(self, helper.Process.Pid)
	case "relay":
		// The helper: accept on the inherited listener, record what arrives,
		// answer with the impostor's reply.
		l, err := net.FileListener(os.NewFile(3, "listener"))
		if err != nil {
			return err
		}
		c, err := l.Accept()
		if err != nil {
			return err
		}
		defer c.Close()
		// A protocol where the server speaks first: greet before reading.
		if greet := os.Getenv(greetEnv); greet != "" {
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = c.Write([]byte(greet))
		}
		var got bytes.Buffer
		buf := make([]byte, 64<<10)
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		for {
			n, err := c.Read(buf)
			got.Write(buf[:n])
			if err != nil {
				break
			}
			_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		}
		_ = c.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = c.Write([]byte(os.Getenv(dataEnv)))
		// Keep recording after the reply: a client that accepted it would send
		// what comes next (the request itself, a sealed secret) only now.
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		for {
			n, err := c.Read(buf)
			got.Write(buf[:n])
			if err != nil {
				break
			}
			_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		}
		if path := os.Getenv(recordEnv); path != "" {
			if err := os.WriteFile(path, got.Bytes(), 0o600); err != nil {
				return err
			}
		}
		return nil
	case "genuine":
		// The exec'd program: announce the exec and its helper, then stay
		// alive so the kernel keeps reporting this process as the peer.
		mark := strconv.Itoa(os.Getpid()) + " " + os.Getenv(helperEnv)
		if err := os.WriteFile(os.Getenv(markEnv), []byte(mark), 0o600); err != nil {
			return err
		}
		time.Sleep(10 * time.Second)
		return nil
	}
	return fmt.Errorf("unknown role")
}

func becomeGenuine(self string, helper int) error {
	return syscall.Exec(self, []string{self}, append(withRole("genuine"), helperEnv+"="+strconv.Itoa(helper)))
}

// withRole is this process's environment with its role replaced: exec does
// not drop a duplicate name, and the first one would win.
func withRole(role string) []string {
	env := []string{roleEnv + "=" + role}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, roleEnv+"=") {
			env = append(env, kv)
		}
	}
	return env
}

func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) }

// ImpostorListener stands an exec-swap impostor on sock. Until the helper
// accepts (helperDelay after the exec), a client's peer check sees the
// genuine test binary. The helper then accepts one connection, records what
// it received in the file it returns, and answers reply. It returns once
// the impostor has become the genuine program.
func ImpostorListener(t testing.TB, sock string, reply []byte) (record string) {
	t.Helper()
	return ImpostorServer(t, sock, nil, reply)
}

// ImpostorServer is ImpostorListener for a protocol where the server speaks
// first: the impostor sends greeting as soon as it accepts, then records
// what arrives and answers with reply.
func ImpostorServer(t testing.TB, sock string, greeting, reply []byte) (record string) {
	t.Helper()
	record = sock + ".received"
	start(t, "listen", sock, reply, record, greetEnv+"="+string(greeting))
	return record
}

// ImpostorDial connects to sock as an exec-swap impostor and sends request.
// It returns once the impostor has become the genuine program; the
// connection is then held by a helper that never touches it, so a server
// checking its peer from here on sees the genuine test binary.
func ImpostorDial(t testing.TB, sock string, request []byte) {
	t.Helper()
	start(t, "dial", sock, request, "", "")
}

func start(t testing.TB, role, sock string, data []byte, record, extraEnv string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	mark := sock + ".genuine"
	_ = os.Remove(mark)
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), roleEnv+"="+role, sockEnv+"="+sock, dataEnv+"="+string(data),
		markEnv+"="+mark, recordEnv+"="+record)
	if extraEnv != "" {
		cmd.Env = append(cmd.Env, extraEnv)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(mark)
		var pid, helper int
		if n, _ := fmt.Sscan(string(raw), &pid, &helper); err == nil && n == 2 && pid == cmd.Process.Pid {
			// The helper is the impostor's child, not ours: end it by pid.
			t.Cleanup(func() { _ = syscall.Kill(helper, syscall.SIGKILL) })
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the exec-swap impostor did not become the genuine program")
}

// ShortSocketDir is a fresh folder with a path short enough for a unix
// socket name, which t.TempDir on macOS is not.
func ShortSocketDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "obx-execswap-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
