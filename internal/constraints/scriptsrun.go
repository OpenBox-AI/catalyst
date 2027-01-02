package constraints

import "github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"

// ScriptRun is a script file that a call runs.
type ScriptRun struct {
	Path, Body string
	// Shell is set for a shell script. Any other script is program source.
	Shell bool
}

// ScriptsRun reads the script files that c, one of calls, runs from the
// folder dir. A file that cannot be read, or is no text, is left out.
func ScriptsRun(c shellcmd.Call, calls []shellcmd.Call, dir string) (out []ScriptRun) {
	for _, file := range scriptsRun(c, calls) {
		abs, err := absolute(dir, file)
		if err != nil {
			continue
		}
		if body, ok := readScript(abs); ok {
			out = append(out, ScriptRun{Path: abs, Body: body, Shell: runsInShell(c, abs, body)})
		}
	}
	return out
}

// InterpretsPrograms reports a program that runs source it is given, such as
// python3 or node.
func InterpretsPrograms(name string) bool { return scriptInterpreters.MatchString(name) }
