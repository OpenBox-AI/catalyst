package desktopapproval

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// These pins are linked only by the Desktop build.
var DialogCDHash, TeamID string

var cdhashPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var teamPattern = regexp.MustCompile(`^[A-Z0-9]{10}$`)

func dialogSupported() bool {
	return DialogSigningRequirement() != ""
}

// DialogSigningRequirement is the identity accepted for the approval dialog.
func DialogSigningRequirement() string {
	if teamPattern.MatchString(TeamID) {
		return `identifier "ai.openbox.approval" and anchor apple generic and certificate leaf[subject.OU] = "` + TeamID + `"`
	}
	if cdhashPattern.MatchString(DialogCDHash) {
		return `cdhash H"` + DialogCDHash + `"`
	}
	return ""
}

func dynamicRequirement(ctx context.Context, pid int, requirement string) bool {
	return pid > 0 && exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--verbose=1", "--strict",
		"-R="+requirement, strconv.Itoa(pid)).Run() == nil
}

func ownCDHash(ctx context.Context) string {
	data, err := exec.CommandContext(ctx, "/usr/bin/codesign", "--display", "--verbose=4",
		"+"+strconv.Itoa(os.Getpid())).CombinedOutput()
	if err != nil {
		return ""
	}
	lines := bufio.NewScanner(strings.NewReader(string(data)))
	for lines.Scan() {
		if hash, ok := strings.CutPrefix(lines.Text(), "CDHash="); ok && cdhashPattern.MatchString(hash) {
			return hash
		}
	}
	return ""
}

func trustedPeer(ctx context.Context, c *net.UnixConn, hash string) bool {
	if !cdhashPattern.MatchString(hash) {
		return false
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	pid := 0
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err == nil && cred.Uid == uint32(os.Getuid()) {
			pid, _ = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		}
	})
	if err != nil || pid <= 0 {
		return false
	}
	return dynamicRequirement(ctx, pid, `cdhash H"`+hash+`"`)
}

func showDialog(ctx context.Context, helper string, r request) bool {
	requirement := DialogSigningRequirement()
	// Validate the running process as well as the file so a path replacement
	// between checking and launching cannot produce an approval.
	if requirement == "" || exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", "-R="+requirement, helper).Run() != nil {
		return false
	}
	cmd := exec.CommandContext(ctx, helper)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	// The dialog reads only from the private inherited pipe. No argv or
	// public IPC operation can signal an approval.
	cmd.Stdin = strings.NewReader(cleanLabel(r.Provider+" · "+r.Tool) + "\n" + cleanLabel(r.Summary))
	if err := cmd.Start(); err != nil {
		return false
	}
	trusted := dynamicRequirement(ctx, cmd.Process.Pid, requirement)
	if !trusted {
		_ = cmd.Process.Kill()
	}
	return dialogApproved(cmd.Wait()) && trusted
}

func listen(home string) (*net.UnixListener, error) {
	path := filepath.Join(home, socketName)
	lock, err := unix.Open(path+".lock", unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	defer unix.Close(lock)
	if err := unix.Flock(lock, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("approval endpoint is not a socket")
		}
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			return nil, fmt.Errorf("approval endpoint is already in use")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
