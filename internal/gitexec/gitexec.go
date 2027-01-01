// Package gitexec is the one place OpenBox decides which Git it runs, and
// with which environment.
//
// The environment of a hook comes from the coding agent, and a project's own
// settings can set variables in it. A Git found through PATH alone would let
// a project name the program that a hook starts, outside every check the
// agent's own commands get, and that program would also answer the hook's
// questions about the repository. So a Git that only an administrator can
// change is used wherever the machine has one.
package gitexec

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// fallback is Git as PATH finds it, for a machine without a trusted one.
const fallback = "git"

var (
	mu       sync.Mutex
	resolved = map[string]string{} // by PATH; "" when no Git is trusted
	stand    *string               // SetForTest's answer
)

// SetForTest makes path the Git every caller runs, as an untrusted one: its
// environment is kept. It returns the function that puts the search back.
func SetForTest(path string) (restore func()) {
	mu.Lock()
	defer mu.Unlock()
	previous := stand
	stand = &path
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stand = previous
	}
}

// Path is the Git to run: the first one in PATH that only an administrator
// can change (devconfig.CheckAdminOwned), then one in the system's own
// folders, so a PATH that leaves those out changes nothing. A machine that
// has neither (Git installed for one user only) gets "git", which PATH
// resolves: there PATH still chooses.
func Path() string {
	path, _ := find()
	return path
}

// Trusted reports whether Path is a Git only an administrator can change.
func Trusted() bool {
	_, trusted := find()
	return trusted
}

func find() (path string, trusted bool) {
	mu.Lock()
	defer mu.Unlock()
	if stand != nil {
		return *stand, false
	}
	key := os.Getenv("PATH")
	found, ok := resolved[key]
	if !ok {
		found = search(append(filepath.SplitList(key), systemDirs()...))
		resolved[key] = found
	}
	if found == "" {
		return fallback, false
	}
	return found, true
}

// search is the first trusted Git in dirs, with its links resolved, or "".
func search(dirs []string) string {
	name := "git"
	if runtime.GOOS == "windows" {
		name = "git.exe"
	}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		file, err := filepath.EvalSymlinks(filepath.Join(dir, name))
		// A link named git can lead to another of the administrator's
		// programs, such as a shell, which would read Git's arguments as its own.
		if err != nil || !strings.EqualFold(filepath.Base(file), name) {
			continue
		}
		info, err := os.Stat(file)
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
			continue
		}
		if devconfig.CheckAdminOwned(file) == nil {
			return file
		}
	}
	return ""
}

func systemDirs() []string {
	if runtime.GOOS != "windows" {
		return []string{"/usr/bin", "/bin", "/usr/local/bin"}
	}
	var dirs []string
	// The variable may name any folder; the ownership check decides.
	for _, root := range []string{`C:\Program Files`, os.Getenv("ProgramFiles")} {
		if root != "" {
			dirs = append(dirs, filepath.Join(root, "Git", "cmd"))
		}
	}
	return dirs
}

// Environ is this process's environment for a child Git. For a trusted Git it
// leaves out the variables that make the same program load or start other
// code: the loader's, Git's own program folder, and the one that points
// macOS's /usr/bin/git at another developer folder.
func Environ() []string {
	env := append(os.Environ(), emptySetting+"=")
	if !Trusted() {
		return env
	}
	return slices.DeleteFunc(env, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		return strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") || name == "GIT_EXEC_PATH" || name == "DEVELOPER_DIR"
	})
}

// Args is args with core.fsmonitor off: a repository's own configuration
// names that program, and Git starts it on most reads of the index.
func Args(args ...string) []string {
	return append([]string{"-c", "core.fsmonitor=false"}, args...)
}

// CommandContext is a Git child with Path, Args and Environ.
func CommandContext(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, Path(), Args(args...)...)
	cmd.Env = Environ()
	return cmd
}

// Command is CommandContext without a context.
func Command(args ...string) *exec.Cmd { return CommandContext(context.Background(), args...) }

// FilterKeys is the pattern, for git config --get-regexp, of the settings that
// name a content filter's program. Git starts such a program whenever it
// compares or stores the content of a file the filter applies to.
const FilterKeys = `^filter\..*\.(clean|smudge|process)$`

// FilterDriver is the driver a key that FilterKeys matches belongs to. Its name
// can be empty: [filter ""] is a driver "filter=" in .gitattributes selects.
func FilterDriver(key string) (name string, ok bool) {
	rest, ok := strings.CutPrefix(key, "filter.")
	if !ok {
		return "", false
	}
	i := strings.LastIndexByte(rest, '.')
	if i < 0 {
		return "", false
	}
	return rest[:i], true
}

// FilterDrivers is every content filter that the configuration git reads
// names a program for. git runs one Git command in the repository.
func FilterDrivers(git func(...string) (string, error)) (map[string]bool, error) {
	out, err := git("config", "--includes", "--name-only", "-z", "--get-regexp", FilterKeys)
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil, nil // no key matches
	} else if err != nil {
		return nil, err
	}
	drivers := map[string]bool{}
	for _, key := range strings.Split(out, "\x00") {
		if name, ok := FilterDriver(key); ok {
			drivers[name] = true
		}
	}
	return drivers, nil
}

// emptySetting is the variable, empty in Environ, that FiltersOff reads.
const emptySetting = "OPENBOX_EMPTY_GIT_SETTING"

// FiltersOff is the git arguments that switch the filter drivers off, and
// "required" with them (empty is false), so that a driver that is off is not
// an error. Git needs Environ with them: git -c ends a key at the first "=",
// so a driver with one in its name would stay on, while --config-env ends it
// at the last. A Git too old to know that option fails and starts nothing.
func FiltersOff(drivers map[string]bool) []string {
	var cfg []string
	for _, name := range slices.Sorted(maps.Keys(drivers)) {
		for _, setting := range []string{"clean", "smudge", "process", "required"} {
			if key := "filter." + name + "." + setting; strings.Contains(name, "=") {
				cfg = append(cfg, "--config-env="+key+"="+emptySetting)
			} else {
				cfg = append(cfg, "-c", key+"=")
			}
		}
	}
	return cfg
}
