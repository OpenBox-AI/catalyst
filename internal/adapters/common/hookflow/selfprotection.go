package hookflow

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/assemble"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// movesFirst matches a PowerShell command that changes the current folder.
var movesFirst = regexp.MustCompile(`(?i)(?:^|[\s;{(&|])(?:cd|chdir|sl|pushd|set-location|push-location)\s`)

// gitChangesRules matches a Git call that can replace or remove a file, and
// names an OpenBox folder.
var gitChangesRules = regexp.MustCompile(`(?i)\s(?:checkout|restore|rm|mv)\s.*openbox`)

// selfProtectionViolation is constraints.SelfAckViolation for every tool the
// hook sees, native PowerShell included.
func selfProtectionViolation(tool string, input json.RawMessage, cwd, home string) (bool, constraints.Violation) {
	return powerShellViolation(constraints.SelfAckViolation, false, tool, input, cwd, home)
}

// selfTamperViolation is constraints.SelfTamperViolation with the same reach.
func selfTamperViolation(tool string, input json.RawMessage, cwd, home string, standalone bool) (bool, constraints.Violation) {
	guard := func(tool string, input json.RawMessage, cwd, home string) (bool, constraints.Violation) {
		return constraints.SelfTamperViolation(tool, input, cwd, home, standalone, localcore.ProtectedRepoRulePath)
	}
	return powerShellViolation(guard, standalone, tool, input, cwd, home)
}

// powerShellViolation is guard, extended to a native PowerShell call. The
// guard parses POSIX command lines. The openbox calls and the changed files of
// a PowerShell command come from the reader that has its grammar, and the
// guard's own rules decide them. ruleFiles includes the repository rule files.
func powerShellViolation(guard func(string, json.RawMessage, string, string) (bool, constraints.Violation), ruleFiles bool,
	tool string, input json.RawMessage, cwd, home string) (bool, constraints.Violation) {
	if bad, v := guard(tool, input, cwd, home); bad {
		return bad, v
	}
	if !proofShell(tool) || check.KindOf(tool) == check.KindShell {
		return false, constraints.Violation{}
	}
	line, _ := shellcmd.FromToolInput(input)
	if line == "" {
		return false, constraints.Violation{}
	}
	posix := assemble.ProgramCalls(line, "openbox")
	for _, call := range assemble.ProgramCalls(line, "git") {
		// Git replaces and removes files of its own accord.
		call = strings.ReplaceAll(call, `\`, "/")
		if gitChangesRules.MatchString(call) {
			posix = append(posix, call)
		}
	}
	posix = append(posix, assemble.ShellScripts(line)...)
	for _, command := range posix {
		call, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			continue
		}
		if bad, v := guard("Bash", call, cwd, home); bad {
			return bad, v
		}
	}
	userHome, _ := os.UserHomeDir()
	paths, unread := assemble.ChangedPaths(assemble.Call{Tool: tool, Command: line, Input: input, CWD: cwd, Home: userHome})
	patternDir := cwd
	if movesFirst.MatchString(line) {
		patternDir = ""
	}
	if bad, v := constraints.PowerShellHomeChange(paths, unread, patternDir, userHome, home); bad || !ruleFiles {
		return bad, v
	}
	return constraints.PowerShellRuleChange(paths, unread, cwd, localcore.ProtectedRepoRulePath)
}
