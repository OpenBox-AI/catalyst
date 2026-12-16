package shellcmd

import (
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

func isPowerShell(name string) bool {
	return name == "powershell" || name == "pwsh" || name == "pwsh-preview"
}

// powerShellWrites preserves a write whose destination cannot be computed.
// A plain content cmdlet with an explicit literal path can name its file.
// Compound scripts can change directories or select another provider, so a
// destination in one is not assigned to the caller's working directory.
func powerShellWrites(c Call) ([]check.FileChange, bool) {
	n, runs := powerShellCommand(c)
	if !runs {
		return nil, true
	}
	if !n.Readable || len(n.Scripts) != 1 {
		return nil, false
	}
	p := Parse(n.Reading(n.Scripts[0]), c.Cwd, c.home)
	if p.Unavailable {
		return nil, false
	}
	for _, call := range p.Calls {
		switch call.Name {
		case "set-content", "add-content", "clear-content", "out-file":
			if len(p.Calls) != 1 || !call.Literal || len(call.Redirects) != 0 || !powerShellInCallerDir(c) {
				return nil, false
			}
			// Only accept an unambiguous argument list. Wildcards, lists,
			// provider paths and expressions need PowerShell's own runtime.
			args := call.Argv[1:]
			if len(args) != 2 && len(args) != 4 || !strings.EqualFold(args[0], "-LiteralPath") ||
				len(args) == 4 && !strings.EqualFold(args[2], "-Value") {
				return nil, false
			}
			path := args[1]
			if strings.ContainsAny(path, "$@:,;|&(){}*?[]~") || strings.HasPrefix(path, "-") {
				return nil, false
			}
			fc, ok := change(c, path, check.OpWrite)
			if !ok {
				return nil, false
			}
			return []check.FileChange{fc}, true
		}
	}
	return nil, true
}

// A working-directory option can move an otherwise literal destination.
// Only assign relative paths for the invocation options known to keep cwd.
func powerShellInCallerDir(c Call) bool {
	for _, arg := range c.Argv[1:] {
		switch strings.ToLower(arg) {
		case "-command", "-c":
			return true
		case "-noprofile", "-noninteractive", "-nologo":
		default:
			return false
		}
	}
	return false
}
