package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

type protectionGuard func(tool string, input json.RawMessage, cwd, home string) (bool, constraints.Violation)

var namesPowerShell = regexp.MustCompile(`(?i)\b(?:powershell|pwsh)\b`)

// powerShellViolation is guard, extended to PowerShell: a native call, or a
// host that a POSIX command starts. The guard parses POSIX command lines. The
// openbox calls and the changed files of a PowerShell command come from the
// reader that has its grammar, and the guard's own rules decide them.
// ruleFiles includes the repository rule files.
func powerShellViolation(guard protectionGuard, ruleFiles bool, tool string, input json.RawMessage, cwd, home string) (bool, constraints.Violation) {
	if bad, v := guard(tool, input, cwd, home); bad {
		return bad, v
	}
	line, _ := shellcmd.FromToolInput(input)
	if line == "" || !proofShell(tool) {
		return false, constraints.Violation{}
	}
	userHome, _ := os.UserHomeDir()
	p := powerShellGuard{guard: guard, ruleFiles: ruleFiles, home: home, userHome: userHome}
	if check.KindOf(tool) != check.KindShell {
		return p.script(line, cwd, 0)
	}
	if !namesPowerShell.MatchString(line) {
		return false, constraints.Violation{}
	}
	for _, c := range shellcmd.Parse(line, cwd, userHome).Calls {
		if !c.Literal || c.Name != "powershell" && c.Name != "pwsh" {
			continue
		}
		words := []string{c.Name}
		for _, w := range c.Argv[1:] {
			if strings.ContainsAny(w, " \t\n;|&(){}") {
				quote := "'"
				if strings.Contains(w, quote) {
					quote = `"`
				}
				w = quote + w + quote
			}
			words = append(words, w)
		}
		if bad, v := p.script(strings.Join(words, " "), c.Cwd, 0); bad {
			return bad, v
		}
	}
	return false, constraints.Violation{}
}

// maxScriptRead bounds a script file that is read before it runs, and
// maxScriptDepth the scripts inside scripts.
const (
	maxScriptRead  = 256 << 10
	maxScriptDepth = 3
)

type powerShellGuard struct {
	guard          protectionGuard
	ruleFiles      bool
	home, userHome string
}

// script decides one PowerShell script, with the encoded text and the script
// files that it runs. A file that cannot be read is left alone, as it is for a
// POSIX shell.
func (g powerShellGuard) script(line, cwd string, depth int) (bool, constraints.Violation) {
	posix := assemble.ProgramCalls(line, "openbox")
	for _, call := range assemble.ProgramCalls(line, "git") {
		// Git replaces and removes files of its own accord.
		call = strings.ReplaceAll(call, `\`, "/")
		if gitChangesRules.MatchString(call) {
			posix = append(posix, call)
		}
	}
	posix = append(posix, assemble.ShellScripts(line)...)
	runs := assemble.ReadScript(line)
	if slices.Contains(runs.Env, "OPENBOX_MODE") {
		posix = append(posix, "export OPENBOX_MODE=set")
	}
	for _, command := range posix {
		call, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			continue
		}
		if bad, v := g.guard("Bash", call, cwd, g.home); bad {
			return bad, v
		}
	}
	input, _ := json.Marshal(map[string]string{"command": line})
	paths, unread := assemble.ChangedPaths(assemble.Call{Tool: "PowerShell", Command: line, Input: input, CWD: cwd, Home: g.userHome})
	patternDir := cwd
	if movesFirst.MatchString(line) {
		patternDir = ""
	}
	if bad, v := constraints.PowerShellHomeChange(paths, unread, patternDir, g.userHome, g.home); bad {
		return bad, v
	}
	if g.ruleFiles {
		if bad, v := constraints.PowerShellRuleChange(paths, unread, cwd, localcore.ProtectedRepoRulePath); bad {
			return bad, v
		}
	}
	if depth == maxScriptDepth {
		return false, constraints.Violation{}
	}
	inner := runs.Encoded
	for _, name := range runs.Files {
		name = filepath.FromSlash(strings.ReplaceAll(name, `\`, "/"))
		if !filepath.IsAbs(name) {
			if patternDir == "" {
				continue
			}
			name = filepath.Join(patternDir, name)
		}
		if body, err := constraints.ReadRegular(name, maxScriptRead); err == nil {
			inner = append(inner, string(body))
		}
	}
	for _, text := range inner {
		if bad, v := g.script(text, cwd, depth+1); bad {
			return bad, v
		}
	}
	return false, constraints.Violation{}
}
