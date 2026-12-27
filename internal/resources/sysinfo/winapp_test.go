package sysinfo

import (
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

var testRoots = winRoots{programs: []string{`C:\Program Files`, `C:\Windows`}, user: []string{`C:\Users\v\AppData\Local\Programs`}}

func TestInstalledWindowsApps(t *testing.T) {
	for _, c := range []struct {
		file          string
		windowed, app bool
	}{
		{`C:\Users\v\AppData\Local\Programs\Microsoft VS Code\Code.exe`, true, true},
		{`c:\program files\WindowsApps\Terminal\WindowsTerminal.exe`, true, true},
		{`C:\Program Files\nodejs\node.exe`, false, false},
		{`C:\Program Files\Git\usr\bin\bash.exe`, false, false},
		{`C:\Program Files Other\x.exe`, true, false},
		{`C:\src\game\game.exe`, true, false}, // what the agent built
	} {
		if got := installedWindowsApp(c.file, testRoots, func(string) bool { return c.windowed }); got != c.app {
			t.Errorf("%s: %v", c.file, got)
		}
	}
}

func TestOnlyTheInstalledAppSpeaksForTheDeveloper(t *testing.T) {
	const app, cli = `C:\Program Files\OpenBox\openbox-desktop.exe`, `C:\Program Files\OpenBox\openbox.exe`
	for name, c := range map[string]struct {
		app, cli string
		above    *Proc
		want     bool
	}{
		"the app":                      {app, cli, nil, true},
		"a copy of the app elsewhere":  {`C:\Users\v\openbox-desktop.exe`, cli, nil, false},
		"a CLI the user can replace":   {app, `C:\Users\v\.local\bin\openbox.exe`, nil, false},
		"copies in a Windows folder":   {`C:\Windows\Temp\openbox-desktop.exe`, `C:\Windows\Temp\openbox.exe`, nil, false},
		"a CLI from another folder":    {app, `C:\Program Files\Other\openbox.exe`, nil, false},
		"a terminal":                   {`C:\Windows\System32\cmd.exe`, cli, nil, false},
		"an app that an agent started": {app, cli, &Proc{PID: 8, Exe: "claude", Args: "claude"}, false},
	} {
		procs := map[int]*Proc{16: {PID: 16, PPID: 12, Path: c.cli}, 12: {PID: 12, PPID: 8, Path: c.app}}
		if c.above != nil {
			procs[8] = c.above
		}
		if got := windowsAppCaller(procs, 16, `C:\Program Files`); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if windowsAppCaller(map[int]*Proc{16: {PID: 16, PPID: 12, Path: cli}}, 16, `C:\Program Files`) {
		t.Error("a caller whose parent is gone")
	}
}

func TestFoldersOfInstalledWindowsApps(t *testing.T) {
	shared := []string{`C:\Users\v`, `C:\Users\v\AppData\Local`, `C:\Program Files`}
	got := winAppDirs([]winInstall{
		{location: `C:\Users\v\AppData\Local\Google\Chrome\Application\`},
		{location: `"C:\Users\v\AppData\Local\slack"`, icon: `C:\elsewhere\x.ico`},
		{icon: `"C:\Users\v\AppData\Local\Discord\app.ico",0`},
		{location: `C:\`}, {location: `C:\Users`}, {location: `c:\users\V\appdata\local`}, {location: `C:\Program Files`}, {location: `tools`}, {},
	}, shared)
	want := []string{`c:\users\v\appdata\local\google\chrome\application`, `c:\users\v\appdata\local\slack`, `c:\users\v\appdata\local\discord`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

// A command opens a web page while the browser is closed: the browser starts below it, and stays
// the developer's. A browser that a test tool unpacked in the same profile is the command's.
func TestABrowserThatACommandOpensIsLeftAlone(t *testing.T) {
	const local = `C:\Users\v\AppData\Local\`
	roots := winRoots{apps: winAppDirs([]winInstall{{location: local + `Google\Chrome\Application`}}, []string{local})}
	w := newFakeWindows()
	files := map[int]string{}
	start := func(pid, parent int, name, file string) {
		w.start(pid, parent, uint64(pid), name)
		files[pid] = file
	}
	start(100, 40, "bash.exe", `C:\Program Files\Git\usr\bin\bash.exe`)
	start(200, 100, "chrome.exe", local+`Google\Chrome\Application\chrome.exe`)
	start(204, 200, "chrome.exe", local+`Google\Chrome\Application\chrome.exe`)
	start(300, 100, "chrome.exe", local+`ms-playwright\chromium-1200\chrome-win\chrome.exe`)
	start(304, 300, "chrome.exe", local+`ms-playwright\chromium-1200\chrome-win\chrome.exe`)
	start(400, 100, "tool.exe", `C:\Users\v\.cargo\bin\tool.exe`)
	table := w.look()
	var all []runaway.Proc
	for pid, p := range table {
		p.App = installedWindowsApp(files[pid], roots, func(string) bool { return pid != 100 && pid != 400 })
		all = append(all, p)
	}
	var in []int
	for _, p := range runaway.NewFamily(table[100], "").Observe(all) {
		in = append(in, p.PID)
	}
	slices.Sort(in)
	if !slices.Equal(in, []int{100, 300, 304, 400}) {
		t.Errorf("the command has %v", in)
	}
}
