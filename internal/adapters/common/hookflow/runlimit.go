//go:build darwin || linux || windows

package hookflow

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// The process limit on Claude Code's shell commands (docs/architecture.md). Claude
// Code runs the lines of the session's env file in the shell of every command,
// before the command: the command and its permission prompt stay as they are.
// Codex and Muse Code have no such file, and a limit written into the command
// itself would stop the developer's saved permission rules from matching it.
// Windows shells have no such limit: there a command is only watched.

// runLimitDir is where the lane publishes the limit while it runs.
func runLimitDir() string {
	home, err := devconfig.Home()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "resources", model.RunLimitDir)
}

// publishedLimit is how many processes a command may add now; 0 for no limit.
func publishedLimit() int {
	b, err := os.ReadFile(filepath.Join(runLimitDir(), model.RunLimitFile))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

// processRefused recognises the error of a program that could not start
// another one. The same words also come from a busy file or lock.
func processRefused(out string) bool {
	return strings.Contains(strings.ToLower(out), "resource temporarily unavailable") &&
		(strings.Contains(out, "fork") || strings.Contains(out, "spawn") || strings.Contains(out, "BlockingIOError") || strings.Contains(out, "EAGAIN"))
}

var plainSession = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

const runLimitHead = "# Catalyst: run marker and process limit"

// runLimitLines go into the session's env file. They run in the user's shell
// (zsh or bash), so they start as little as they can, keep every failure to
// themselves and leave only the marker and the limit behind.
//
// macOS and Linux compare the limit with all processes of the account, so it
// is counted anew for each command. A count of 0 means that ps may not run
// here (a sandbox): then there is no limit. The hard limit goes with the soft
// one, so what the command starts cannot raise it, and one that is lower
// already (a session inside another one's command) stays.
func runLimitLines(session, dir string) string {
	return fmt.Sprintf(`%s
export %s='%s'.$$
__catalyst_n=0
{ read -r __catalyst_n < '%s/%s'; } 2>/dev/null || __catalyst_n=0
if [ "${__catalyst_n:-0}" -gt 0 ] 2>/dev/null; then
if [ -r '%[4]s/%[3]s.trial' ]; then
__catalyst_t=$(<'%[4]s/%[3]s.trial')
case "${ZSH_EXECUTION_STRING-}${BASH_EXECUTION_STRING-}" in *"${__catalyst_t#*:}"*) __catalyst_n=${__catalyst_t%%%%:*} ;; esac
fi
__catalyst_c=$(ps -axo uid= 2>/dev/null | grep -c "^ *$UID\$" || :)
if [ "${__catalyst_c:-0}" -gt 0 ] 2>/dev/null; then
__catalyst_n=$((__catalyst_c + __catalyst_n))
__catalyst_c=$(ulimit -u)
if [ "$__catalyst_c" = unlimited ] || [ "$__catalyst_n" -lt "$__catalyst_c" ]; then ulimit -SHu "$__catalyst_n" 2>/dev/null || :; fi
fi
fi
unset __catalyst_n __catalyst_t __catalyst_c || :
`, runLimitHead, sysinfo.RunEnv, session, dir, model.RunLimitFile)
}

// RunLimitSessionStart gives the session's shell commands their marker and
// their process limit. Only with the lane there: it is what explains a refusal
// and ends what runs away.
func RunLimitSessionStart(logger *log.Logger, session, envFile string) {
	dir := runLimitDir()
	if runtime.GOOS == "windows" || envFile == "" || !filepath.IsAbs(envFile) || dir == "" || strings.ContainsAny(dir, "'\n") || !plainSession.MatchString(session) || resourceSocket() == "" {
		return
	}
	if b, err := os.ReadFile(envFile); err == nil && strings.Contains(string(b), runLimitHead) {
		return // a resumed session keeps its file
	}
	f, err := os.OpenFile(envFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		logger.Printf("resources: run limit: %v", err)
		return
	}
	defer f.Close()
	if _, err := f.WriteString(runLimitLines(session, dir)); err != nil {
		logger.Printf("resources: run limit: %v", err)
	}
}

// writeTrialLimit tells the shell of one command to use another limit, or
// takes back what an earlier command was given. The shell compares the text
// with what it was asked to run, so a second command at the same time keeps
// its own.
//
// The file holds the command as it is, so one with a secret in it gets none:
// its run is judged by the tighter limit all the same.
func writeTrialLimit(logger *log.Logger, ev ResourceEvent, cmd string, limit int) {
	dir := runLimitDir()
	if runtime.GOOS == "windows" || ev.Agent != "claude" || dir == "" || !plainSession.MatchString(ev.Session) {
		return
	}
	path := filepath.Join(dir, ev.Session+".trial")
	if limit <= 0 || redact(cmd) != cmd {
		// The usual limit again, if this is the command that had another one.
		if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), quotedCommand(cmd)) {
			_ = os.Remove(path)
		}
		return
	}
	if err := atomicWriteFile(path, []byte(strconv.Itoa(limit)+":"+quotedCommand(cmd)), 0o600); err != nil {
		logger.Printf("resources: trial limit: %v", err)
	}
}

// quotedCommand is cmd as Claude Code hands it to the shell.
func quotedCommand(cmd string) string {
	return "eval '" + strings.ReplaceAll(cmd, "'", `'"'"'`) + "'"
}
