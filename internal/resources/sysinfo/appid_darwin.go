package sysinfo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The OpenBox app talks to the daemon through the openbox CLI bundled in it
// (Contents/MacOS/openbox), which it runs as a child process.
const appHelper = "/Contents/MacOS/openbox"

// The app's main executable and the installed bundles that hold it. The Rune
// package names its own (runeapp_darwin.go).
var (
	appMain       = "/Contents/MacOS/openbox-desktop"
	installedApps = []string{"/Applications/Catalyst.app", "/Applications/OpenBox.app"}
)

// AppCaller reports whether pid is the OpenBox app: the openbox CLI of a trusted OpenBox.app,
// run by that same app's main executable. Everything is read from the kernel at the time of
// the call, not from what the processes say about themselves:
//
//   - the caller's real executable (proc_pidpath) is <bundle>/Contents/MacOS/openbox, and
//     agrees with the process table (the PID was not reused in between);
//   - its parent's real executable is <bundle>/Contents/MacOS/openbox-desktop. Running the helper
//     detached, or from a shell, does not make it the app;
//   - the bundle is /Applications/Catalyst.app, /Applications/OpenBox.app (its name before
//     Catalyst; an install updated in place keeps it) or the bundle this daemon itself runs from;
//   - both executables are validly signed by the team that signed this daemon. An unsigned
//     daemon (a development build) cannot check this, and trusts the paths alone.
//
// This is a caller class, not an identity: the peer pid names whichever process last used the
// socket, and anything the app starts as a direct child (an agent CLI) passes. It keeps agents
// from using the app's routes by mistake; nothing secret goes to or comes from a caller on its
// strength alone. Vault secrets go only sealed to a key the lane signs (api.OfferFor); the
// resource manager's privileged actions are a named exception, to be signed in a follow-up.
func AppCaller(procs map[int]*Proc, pid int) bool {
	p := procs[pid]
	if p == nil || p.Path == "" {
		return false
	}
	path, ppid, ok := liveExe(pid)
	if !ok || path != p.Path {
		return false
	}
	for _, b := range appBundles() {
		if path != b+appHelper {
			continue
		}
		parent, _, ok := liveExe(ppid)
		return ok && parent == b+appMain && appSigned(b+appHelper) && appSigned(b+appMain)
	}
	return false
}

// liveExe reads a process's real executable path and parent from the kernel. A variable so that
// tests can stand in for the kernel.
var liveExe = func(pid int) (path string, ppid int, ok bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || kp.Proc.P_pid != int32(pid) {
		return "", 0, false
	}
	path = ExePath(pid)
	return path, int(kp.Eproc.Ppid), path != ""
}

// appBundles are the app bundles whose helper speaks for the app: Catalyst.app in /Applications,
// OpenBox.app (the same app under its former name, which an in-place update keeps), and the one
// this daemon runs from, if it runs from one. Each must still be signed by this daemon's team.
var appBundles = sync.OnceValue(func() []string {
	out := slices.Clone(installedApps)
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		if i := strings.Index(exe, ".app/Contents/"); i >= 0 && !slices.Contains(out, exe[:i+4]) {
			out = append(out, exe[:i+4])
		}
	}
	return out
})

// ---- code signature ----

var teamIDRe = regexp.MustCompile(`(?m)^TeamIdentifier=(\S+)`)

// selfTeam is the team that signed this daemon, or "" when it is not signed by a team.
var selfTeam = sync.OnceValue(func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return signingTeam(exe)
})

func signingTeam(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "/usr/bin/codesign", "-dv", path).CombinedOutput()
	if m := teamIDRe.FindSubmatch(out); m != nil && string(m[1]) != "not" {
		return string(m[1])
	}
	return ""
}

// fileID is what changes when a file is replaced or rewritten: a check of the file is valid
// while its fileID is the same.
type fileID struct {
	dev, ino, size int64
	mtime, ctime   syscall.Timespec
}

func statID(path string) (fileID, bool) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return fileID{}, false
	}
	return fileID{int64(st.Dev), int64(st.Ino), st.Size, st.Mtimespec, st.Ctimespec}, true
}

var sigCache = struct {
	sync.Mutex
	m map[string]fileID // path -> the file that was verified
}{m: map[string]fileID{}}

// appSigned reports whether the file at path is validly signed by this daemon's team. The
// result is remembered while the file stays the same (device, inode, size, mtime, ctime), so
// codesign runs once per install, not once per request.
var appSigned = func(path string) bool {
	team := selfTeam()
	if team == "" {
		return true // an unsigned daemon has no team to compare with: paths only
	}
	id, ok := statID(path)
	if !ok {
		return false
	}
	sigCache.Lock()
	verified, hit := sigCache.m[path]
	sigCache.Unlock()
	if hit && verified == id {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req := `=anchor apple generic and certificate leaf[subject.OU] = "` + team + `"`
	if exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", "-R", req, path).Run() != nil {
		return false
	}
	if after, ok := statID(path); !ok || after != id {
		return false // replaced while it was being checked
	}
	sigCache.Lock()
	sigCache.m[path] = id
	sigCache.Unlock()
	return true
}
