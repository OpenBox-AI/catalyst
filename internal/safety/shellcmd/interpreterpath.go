package shellcmd

import (
	"regexp"
	"runtime"
	"strings"
)

// hostOS is the system whose folders systemPython reads. It is a variable so
// that a test can run every arm on any system.
var hostOS = runtime.GOOS

// namedByPath reports a program word that is a path, in POSIX or Windows
// form: the file it names runs, not the one PATH finds.
func namedByPath(word string) bool {
	return strings.ContainsAny(word, `/\`) || len(word) > 1 && word[1] == ':'
}

// systemPythons are the Python interpreters only an administrator can put in
// place, per system. Homebrew's folders, /usr/local/bin and the python.org
// framework are not among them: the developer's own account may write there. Nor is /usr/bin on Windows,
// which is wherever Git was installed. A path with an empty, . or .. segment
// matches none.
var systemPythons = map[string]*regexp.Regexp{
	"darwin":  regexp.MustCompile(`^(?:/usr/bin|/Library/Developer/CommandLineTools/usr/bin)/python(?:3(?:\.[0-9]+)?)?$`),
	"linux":   regexp.MustCompile(`^(?:/usr)?/bin/python(?:3(?:\.[0-9]+)?)?$`),
	"windows": regexp.MustCompile(`(?i)^(?:c:[/\\]|/c/)Program Files[/\\]Python3[0-9]+(?:-arm64)?[/\\]python(?:3(?:\.[0-9]+)?)?(?:\.exe)?$`),
}

// systemPython reports a call that runs one of the systemPythons, with nothing
// in the command that may make it load something else. It is then read as
// plain python3 is.
func systemPython(c Call, goos string) bool {
	re := systemPythons[goos]
	return re != nil && !c.loaderSet && re.MatchString(c.Argv[0])
}

// changesInterpreter reports a variable that may change which interpreter or
// which code a system Python runs: macOS's /usr/bin/python3 starts the one in
// DEVELOPER_DIR. Windows reads a variable's name in any letter case.
func changesInterpreter(name string) bool {
	name = strings.ToUpper(name)
	switch name {
	case "DEVELOPER_DIR", "TOOLCHAINS", "SDKROOT":
		return true
	}
	return strings.HasPrefix(name, "DYLD_") || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "PYTHON")
}

// interpreterVar is the name of such a variable anywhere in a command.
var interpreterVar = regexp.MustCompile(`DEVELOPER_DIR|TOOLCHAINS|SDKROOT|\b(?:DYLD|LD)_|PYTHON[A-Z]`)

// shellQuoting is what may split a name in a command without changing it.
var shellQuoting = strings.NewReplacer(`'`, "", `"`, "", `\`, "")
