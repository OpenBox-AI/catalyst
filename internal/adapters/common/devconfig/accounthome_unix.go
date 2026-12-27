//go:build !windows

package devconfig

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// recordedHome is the passwd entry's home directory. A Linux build without cgo
// answers user.Current from HOME, so there the file is read, and then the
// system's own lookup is asked, which also knows directory accounts.
func recordedHome() (string, error) {
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile("/etc/passwd")
		if err != nil {
			return "", err
		}
		if home := passwdHome(string(raw), os.Getuid()); home != "" {
			return home, nil
		}
		if home := lookupHome([]string{"/usr/bin/getent", "/bin/getent"}, os.Getuid()); home != "" {
			return home, nil
		}
		return "", errors.New("neither /etc/passwd nor getent lists this account")
	}
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	if u.HomeDir == "" {
		return "", errors.New("the operating system records no home directory for this account")
	}
	return u.HomeDir, nil
}

// lookupTimeout bounds one getent call: a directory server can be away.
const lookupTimeout = 2 * time.Second

// lookupHome asks the first administrator-owned getent of paths for uid's
// home. It starts with no environment, because the caller's is the agent's
// and could load code into it.
func lookupHome(paths []string, uid int) string {
	for _, path := range paths {
		if CheckAdminOwned(path) != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, "passwd", strconv.Itoa(uid))
		cmd.Env, cmd.Dir, cmd.WaitDelay = []string{}, "/", runWaitDelay
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return passwdHome(string(out), uid)
	}
	return ""
}

// ownFolder reports a folder that belongs to this account.
func ownFolder(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	owner, err := uidOf(path, fi)
	return err == nil && owner == strconv.Itoa(os.Getuid())
}

// passwdHome is uid's home directory in a passwd file, "" when it has none.
func passwdHome(passwd string, uid int) string {
	for line := range strings.Lines(passwd) {
		if f := strings.Split(strings.TrimSpace(line), ":"); len(f) == 7 && f[2] == strconv.Itoa(uid) && filepath.IsAbs(f[5]) {
			return f[5]
		}
	}
	return ""
}

// accountConfigBase is the account's per-user config folder, where
// os.UserConfigDir puts it for that home.
func accountConfigBase(account string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(account, "Library", "Application Support")
	}
	return filepath.Join(account, ".config")
}
