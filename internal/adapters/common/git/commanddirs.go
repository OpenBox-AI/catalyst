package git

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// CommandGitDirs lists the directories a shell command runs git in: each git
// call's working directory after any cd and its -C options. A call whose
// directory cannot be read literally is skipped; nothing here guesses.
func CommandGitDirs(command, cwd string) []string {
	if !strings.Contains(command, "git") || !filepath.IsAbs(cwd) {
		return nil
	}
	home, _ := os.UserHomeDir()
	var dirs []string
	for _, c := range shellcmd.Parse(command, cwd, home).Calls {
		if c.Name == "git" && c.Cwd != "" && !slices.Contains(dirs, c.Cwd) {
			dirs = append(dirs, c.Cwd)
		}
	}
	return dirs
}

// InstallForCommand installs the commit hooks into every repository a shell
// command is about to run git in, so a commit made there is stamped even when
// the session started somewhere else. Best-effort, like InstallAmbient.
func InstallForCommand(command, cwd string, logf func(string, ...any)) {
	for _, dir := range CommandGitDirs(command, cwd) {
		InstallAmbient(dir, logf)
	}
}
