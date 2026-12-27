package desktopapproval

import (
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
	// Checking the dialog by its pid is sound here, unlike checking a socket
	// peer: the broker started this child and has not reaped it, so its pid
	// cannot be reused until Wait, and nothing else can exec in its place.
	// The check still catches a helper replaced on disk after the file
	// check above.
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
