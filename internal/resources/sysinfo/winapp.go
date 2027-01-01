package sysinfo

import (
	"debug/pe"
	"os"
	"strings"
	"sync"
	"time"
)

// winRoots are the folders that Windows programs are installed in.
type winRoots struct {
	programs []string // for every user
	user     []string
	apps     []string // where Windows says that a program was installed (winAppDirs)
}

// winInstall is one entry of Windows' own list of installed programs, the one that Settings > Apps
// shows. Every installer adds one, for one user or for all, wherever it puts the program. What is
// only unpacked or downloaded (npm, pip, a browser for tests) has none.
type winInstall struct {
	location string // the folder it was installed in; many leave it out
	icon     string // a file of the program, often with ",0" after it
}

// winInstalls reads that list. It is set on Windows only.
var winInstalls = func() []winInstall { return nil }

// winAppDirs are the folders of the installed programs. An entry that names a folder which holds
// more than its program, such as a drive or the user's profile, says nothing: shared are such
// folders, and whatever holds one is left out too.
func winAppDirs(list []winInstall, shared []string) []string {
	var out []string
	for _, in := range list {
		dir := winPath(strings.Trim(in.location, `" `))
		if dir == "" {
			icon := strings.Trim(in.icon, " ")
			if i := strings.LastIndexByte(icon, ','); i > 0 {
				icon = icon[:i]
			}
			dir = winDir(strings.Trim(icon, `" `))
		}
		if len(dir) < 4 || dir[1] != ':' {
			continue // no folder, or a whole drive
		}
		holds := false
		for _, s := range shared {
			s = winPath(s)
			holds = holds || s != "" && (s == dir || strings.HasPrefix(s, dir+`\`))
		}
		if !holds {
			out = append(out, dir)
		}
	}
	return out
}

func readWinRoots() winRoots {
	var r winRoots
	add := func(to *[]string, name, below string) {
		if v := os.Getenv(name); v != "" {
			*to = append(*to, v+below)
		}
	}
	add(&r.programs, "ProgramFiles", "")
	add(&r.programs, "ProgramFiles(x86)", "")
	add(&r.programs, "ProgramW6432", "")
	add(&r.programs, "SystemRoot", "")
	add(&r.user, "LOCALAPPDATA", `\Programs`)
	add(&r.user, "LOCALAPPDATA", `\Microsoft\WindowsApps`)
	var shared []string
	for _, name := range []string{"USERPROFILE", "LOCALAPPDATA", "APPDATA", "TEMP", "ProgramData", "ProgramFiles", "ProgramFiles(x86)", "SystemRoot"} {
		add(&shared, name, "")
	}
	r.apps = winAppDirs(winInstalls(), shared)
	return r
}

func winPath(p string) string {
	return strings.ToLower(strings.TrimRight(strings.ReplaceAll(p, "/", `\`), `\`))
}

func winWithin(file string, dirs []string) bool {
	for _, d := range dirs {
		if d = winPath(d); d != "" && strings.HasPrefix(winPath(file), d+`\`) {
			return true
		}
	}
	return false
}

// winDir is the folder of a Windows path.
func winDir(file string) string {
	if i := strings.LastIndexByte(winPath(file), '\\'); i >= 0 {
		return winPath(file)[:i]
	}
	return ""
}

// installedWindowsApp reports whether a program is an app with windows of its own that is installed
// on this computer. The folder alone does not say so: node, go and Git's shells are there too.
func installedWindowsApp(file string, roots winRoots, windowed func(string) bool) bool {
	return (winWithin(file, roots.programs) || winWithin(file, roots.user) || winWithin(file, roots.apps)) && windowed(file)
}

var winApps = struct {
	sync.Mutex
	at    time.Time
	roots winRoots
	known map[string]bool
}{known: map[string]bool{}}

// InstalledWindowsApp is installedWindowsApp for this computer. Answers are kept for a minute: a
// program may be installed meanwhile.
func InstalledWindowsApp(file string) bool {
	if file == "" {
		return false
	}
	winApps.Lock()
	defer winApps.Unlock()
	if time.Since(winApps.at) > time.Minute {
		clear(winApps.known)
		winApps.roots, winApps.at = readWinRoots(), time.Now()
	}
	app, ok := winApps.known[file]
	if !ok {
		app = installedWindowsApp(file, winApps.roots, windowedProgram)
		winApps.known[file] = app
	}
	return app
}

// windowedProgram reads from a program file whether it has windows rather than a console.
func windowedProgram(file string) bool {
	f, err := pe.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	switch h := f.OptionalHeader.(type) {
	case *pe.OptionalHeader32:
		return h.Subsystem == pe.IMAGE_SUBSYSTEM_WINDOWS_GUI
	case *pe.OptionalHeader64:
		return h.Subsystem == pe.IMAGE_SUBSYSTEM_WINDOWS_GUI
	}
	return false
}

// winDesktop is the Catalyst app's program, in lower case. The Rune package
// names its own (runeapp.go).
var winDesktop = "openbox-desktop.exe"

// windowsAppCaller reports whether a caller is the Catalyst app: the openbox.exe that is installed
// beside the app and that the app itself started, with no agent anywhere above them. programs is
// Program Files, where only an administrator can write. Windows builds are not signed yet, so the
// folder stands in for the signature. A program that forges its parent can still pass: this keeps
// an agent from answering for the developer by accident, not a malicious program.
func windowsAppCaller(procs map[int]*Proc, pid int, programs string) bool {
	p := procs[pid]
	if p == nil {
		return false
	}
	app := procs[p.PPID]
	if app == nil || !winWithin(app.Path, []string{programs}) {
		return false
	}
	if dir := winDir(app.Path); winPath(app.Path) != dir+`\`+winDesktop || winPath(p.Path) != dir+`\openbox.exe` {
		return false
	}
	agent, _ := AgentAncestor(procs, pid)
	return agent == 0
}
