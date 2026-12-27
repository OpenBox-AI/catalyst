package sysinfo

import (
	"encoding/base64"
	"encoding/binary"
	"slices"
	"testing"
	"unicode/utf16"
)

func TestSplitWindowsCommand(t *testing.T) {
	for line, want := range map[string][]string{
		``:                                     nil,
		`node`:                                 {"node"},
		`"C:\Program Files\a.exe" b  "c d"`:    {`C:\Program Files\a.exe`, "b", "c d"},
		`a.exe "say \"hi\"" C:\x\ "C:\y z\\"`:  {"a.exe", `say "hi"`, `C:\x\`, `C:\y z\`},
		`a.exe "" x"y z"w "two ""in"" quotes"`: {"a.exe", "", "xy zw", `two "in" quotes`},
	} {
		if got := SplitWindowsCommand(line); !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", line, got, want)
		}
	}
}

func TestWindowsShellsShowTheirCommand(t *testing.T) {
	u := utf16.Encode([]rune("node flood.js"))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	for line, want := range map[string]string{
		`"C:\Program Files\Git\bin\bash.exe" -c "eval 'node flood.js' < /dev/null"`:                                                      `eval 'node flood.js' < /dev/null`,
		`powershell.exe -NoProfile -Command node flood.js`:                                                                               "node flood.js",
		`pwsh -NoProfile -Command "[Console]::OutputEncoding=[System.Text.Encoding]::UTF8;` + "\n" + `node flood.js"`:                    "node flood.js",
		`"C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -EncodedCommand ` + base64.StdEncoding.EncodeToString(b): "node flood.js",
		`C:\Windows\system32\cmd.exe /d /s /c "node flood.js"`:                                                                           "node flood.js",
	} {
		argv := WindowsShellArgv(line)
		if len(argv) == 0 || argv[len(argv)-1] != want {
			t.Errorf("%s\n got %q", line, argv)
		}
	}
}
