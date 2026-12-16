package constraints

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// A command that runs OpenBox inside homes it made for the purpose (a test
// home, a UAT sandbox) changes those homes, not the developer's: its
// session, safety, rules and mode commands, and the home it names, are a
// throwaway home's. It is still refused what reaches past any home: the
// install, sign-in and uninstall verbs (the per-user launchd domain, the
// keychain), a launchd job, OpenBox's endpoints, and the developer's real
// home named by its path.

// throwaway is what a command's homes are, as self-protection reads them.
type throwaway struct {
	// homes is set when every OpenBox home the command's openbox calls use,
	// and every home variable it sets, is provably a temporary or scratch
	// folder (tempHome), set before anything uses it.
	homes bool
	// openboxHome and userHome are set when the command itself sets
	// OPENBOX_HOME or HOME, for every later call, to such a folder: its
	// $OPENBOX_HOME, and its ~/.openbox and $HOME/.openbox, name that
	// folder's OpenBox home.
	openboxHome, userHome bool
}

// tempHome reports a home value that is provably throwaway: an absolute
// path under the system's temporary directory ($TMPDIR, the OS temp
// folder, Windows's %TEMP%, a mktemp result) and outside the project the
// command runs in (check.Scratch), written and once its links are
// followed: a link in a temporary folder that points at the developer's
// home is the developer's home.
//
// The developer's own homes are never throwaway, wherever they are: not
// the OpenBox home in force (home) or the default one, nor a folder
// holding either, nor the user's home itself. A temporary folder may sit
// under the user's home (Windows's %TEMP% does).
func tempHome(h shellcmd.HomeAssign, cwd, home string) bool {
	if !h.Literal || h.Value == "" || !absolutePath(h.Value) {
		return false
	}
	resolved := Canonical(h.Value)
	if !check.Scratch(h.Value, cwd) || !check.Scratch(resolved, cwd) {
		return false
	}
	// A user's home holds the OpenBox home at .openbox: a link planted there
	// (by an earlier call, or one racing this check) is the real home.
	if h.Name == "HOME" || h.Name == "USERPROFILE" {
		inner := shellcmd.HomeAssign{Name: devconfig.EnvHome, Value: filepath.Join(h.Value, ".openbox"), Literal: true}
		if !tempHome(inner, cwd, home) {
			return false
		}
	}
	// The account's home as the operating system records it counts beside the
	// one the environment names: a command can only change the second.
	userHomes := devconfig.AccountHomes()
	if h, err := os.UserHomeDir(); err == nil && h != "" && !slices.Contains(userHomes, h) {
		userHomes = append(userHomes, h)
	}
	openboxHomes := []string{home}
	for _, u := range userHomes {
		openboxHomes = append(openboxHomes, filepath.Join(u, ".openbox"))
	}
	for _, real := range openboxHomes {
		if real == "" {
			continue
		}
		if underHome(h.Value, real) || underHome(resolved, real) || check.Inside(real, h.Value) || check.Inside(Canonical(real), h.Value) ||
			check.Inside(Canonical(real), resolved) {
			return false
		}
	}
	for _, userHome := range userHomes {
		if h.Value == userHome || check.Inside(userHome, h.Value) || check.Inside(Canonical(userHome), h.Value) || check.Inside(Canonical(userHome), resolved) {
			return false
		}
	}
	return true
}

// absolutePath is an absolute path in this system's form, or on Windows
// the slash-rooted form a POSIX shell (Git Bash) writes.
func absolutePath(p string) bool {
	return filepath.IsAbs(p) || (runtime.GOOS == "windows" && strings.HasPrefix(p, "/"))
}

// homesOf reads p's homes. Nothing is throwaway in a command the parser
// could not read, one that sets a home variable to anything but a
// throwaway folder, sets one after a call that may use it, runs openbox
// with an OpenBox home it did not set, or changes, cancels or replaces a
// variable by a route the model does not read (unset, env -u or -i, read,
// a loop variable, printf -v, source, an arithmetic or ${NAME:=x}
// assignment): a home it cannot account for may be the real one. It is not
// throwaway either when a call before the last openbox call may make a link
// or move a folder, since a path under a temporary folder can then lead to
// the developer's home.
func homesOf(p shellcmd.Parsed, cwd, home string) throwaway {
	if p.Unavailable || p.HomeEdits {
		return throwaway{}
	}
	// A variable that makes a shell run a script of its own first, and a
	// HOME where the binary does not read one, relocate nothing the text
	// can be trusted about.
	for _, name := range shellcmd.ShellInitVars {
		if count(p.Assigned, name) > 0 {
			return throwaway{}
		}
	}
	if hostOS == "windows" && count(p.Assigned, "HOME") > 0 {
		return throwaway{}
	}
	userVar := userHomeVar(hostOS)
	first, last := len(p.Calls), -1
	for i, c := range p.Calls {
		if runsOpenbox(c) || namesHome(c) {
			first = min(first, i)
		}
		if runsOpenbox(c) {
			last = i
		}
		if changesVariables(c) {
			return throwaway{}
		}
	}
	for i, c := range p.Calls {
		if i < last && !runsOpenbox(c) && !leavesFoldersAlone(c) {
			return throwaway{}
		}
	}
	// Every assignment to a home variable is one the parser read.
	for _, name := range shellcmd.HomeVars {
		modeled := 0
		for _, h := range p.Homes {
			if h.Name == name {
				modeled++
			}
		}
		for _, c := range p.Calls {
			for _, h := range c.Homes {
				if h.Name == name {
					modeled++
				}
			}
		}
		if count(p.Assigned, name) > modeled {
			return throwaway{}
		}
	}
	var t throwaway
	wide := map[string]bool{}
	for _, h := range p.Homes {
		if !tempHome(h, cwd, home) || h.At > first {
			return throwaway{}
		}
		if h.Exported {
			wide[h.Name] = true
		}
	}
	any := len(wide) > 0
	for _, c := range p.Calls {
		for _, h := range c.Homes {
			if !tempHome(h, cwd, home) {
				return throwaway{}
			}
			any = true
		}
		if !runsOpenbox(c) {
			continue
		}
		own := map[string]bool{}
		for _, h := range c.Homes {
			own[h.Name] = true
		}
		// An env in front of the call that clears or removes a home, or that
		// this model does not read, was refused above (HomeEdits); a call
		// that still carries one is not read at all.
		if c.ClearsEnv {
			return throwaway{}
		}
		for _, name := range c.UnsetVars {
			if slices.Contains(shellcmd.HomeVars, name) {
				return throwaway{}
			}
		}
		inherited := func(name string) bool { return own[name] || wide[name] }
		switch {
		case inherited(devconfig.EnvHome):
		case inherited(userVar) && os.Getenv(devconfig.EnvHome) == "":
			// OpenBox's home defaults to <the user's home>/.openbox, and the
			// binary reads the user's home from $HOME (USERPROFILE on Windows).
		default:
			return throwaway{}
		}
	}
	t.homes = any
	t.openboxHome, t.userHome = any && wide[devconfig.EnvHome], any && wide[userVar]
	return t
}

// hostOS is the system the hook runs on; a seam so a test can read a
// Windows command on any system.
var hostOS = runtime.GOOS

// userHomeVar is the variable the binary reads the user's home from: HOME
// on Unix, USERPROFILE on Windows (os.UserHomeDir), where HOME relocates
// nothing.
func userHomeVar(goos string) string {
	if goos == "windows" {
		return "USERPROFILE"
	}
	return "HOME"
}

// changesVariables reports a call that can set, unset or rebind a variable
// of the shell it runs in, or that runs a script of unknown content in it.
func changesVariables(c shellcmd.Call) bool {
	switch c.Name {
	case "unset", "read", "mapfile", "readarray", "getopts", "source", ".", "let", "eval", "typeset", "declare", "local":
		return true
	case "printf":
		return slices.Contains(c.Argv, "-v")
	}
	return false
}

// leavesFoldersAlone reports a call that cannot make a link or move a
// folder: the few commands a test setup runs before it uses its home. Any
// other program, one that may make a link, rename a folder or run code that
// does, is not on the list.
func leavesFoldersAlone(c shellcmd.Call) bool {
	if !c.NameLiteral() {
		return false
	}
	switch c.Name {
	case "mktemp", "mkdir", "rm", "rmdir", "touch", "echo", "printf", "cat", "ls", "pwd", "cd", "true", "false", "test", "[", "sleep",
		"date", "wc", "head", "tail", "grep", "sort", "uniq", "tr", "cut", "chmod", "basename", "dirname", "export":
		return true
	case "cp":
		// cp -s and -l make links to the files they copy.
		return !c.Flags["s"] && !c.Flags["l"] && !c.Flags["symbolic-link"] && !c.Flags["link"] && !slices.ContainsFunc(c.Argv, func(a string) bool {
			return a == "-s" || a == "-l" || a == "--symbolic-link" || a == "--link" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "sl"))
		})
	}
	return false
}

// namesHome reports a call whose words name a home variable or OpenBox's
// home directory: it must come after the command sets them.
func namesHome(c shellcmd.Call) bool {
	for _, a := range c.Argv {
		if strings.Contains(a, ".openbox") || homeVarRef.MatchString(a) {
			return true
		}
	}
	for _, r := range c.Redirects {
		if strings.Contains(r.Target, ".openbox") || homeVarRef.MatchString(r.Target) {
			return true
		}
	}
	return false
}

// homeVarRef is a reference to a home variable, as a word keeps it when
// the parser could not resolve it.
var homeVarRef = regexp.MustCompile(`\$\{?(?:HOME|OPENBOX_HOME|CODEX_HOME|CLAUDE_CONFIG_DIR)\b`)

var (
	openboxHomeRef = regexp.MustCompile(`\$\{?OPENBOX_HOME\b\}?`)
	userHomeRef    = regexp.MustCompile(`~/\.openbox\b|\$\{?HOME\}?/\.openbox\b`)
)

// homeText is text with the references to a throwaway home blanked: the
// home rule's text match reads what is left.
func (t throwaway) homeText(text string) string {
	blank := func(m string) string { return strings.Repeat(" ", len(m)) }
	if t.openboxHome {
		text = openboxHomeRef.ReplaceAllStringFunc(text, blank)
	}
	if t.userHome {
		text = userHomeRef.ReplaceAllStringFunc(text, blank)
	}
	return text
}

func count(list []string, want string) int {
	n := 0
	for _, s := range list {
		if s == want {
			n++
		}
	}
	return n
}
