package shellcmd

import "testing"

// Only a Python an administrator put in place is read as plain python3 is.
func TestSystemPython(t *testing.T) {
	for _, tc := range []struct {
		goos string
		path string
		want bool
	}{
		{"darwin", "/usr/bin/python3", true},
		{"darwin", "/Library/Developer/CommandLineTools/usr/bin/python3", true},
		{"darwin", "/Library/Frameworks/Python.framework/Versions/3.12/bin/python3.12", false}, // admin users may write it
		{"linux", "/usr/bin/python3", true},
		{"linux", "/bin/python3.11", true},
		{"windows", `C:\Program Files\Python312\python.exe`, true},
		{"windows", "C:/Program Files/Python312/python.exe", true},
		{"windows", "/c/Program Files/Python313-arm64/python.exe", true},
		{"windows", `c:\program files\python312\PYTHON.EXE`, true},

		{"windows", "/usr/bin/python3", false},
		{"darwin", "/c/Program Files/Python312/python.exe", false},
		{"windows", `C:\Users\me\AppData\Local\Programs\Python\Python312\python.exe`, false},
		{"windows", `C:\Python312\python.exe`, false},
		{"windows", `D:\Program Files\Python312\python.exe`, false},
		{"windows", `C:\PROGRA~1\Python312\python.exe`, false},
		{"windows", `C:\Program Files\Python312\..\..\Users\me\python.exe`, false},
		{"windows", `C:python.exe`, false},
		{"darwin", "/opt/homebrew/bin/python3", false},
		{"darwin", "/usr/local/bin/python3", false},
		{"linux", "/usr/local/bin/python3", false},
		{"darwin", "/usr/bin/../../tmp/python3", false},
		{"darwin", "/usr/bin//python3", false},
		{"darwin", "/USR/BIN/python3", false},
		{"darwin", "/usr/bin/python3.evil", false},
		{"darwin", "/usr/bin/python3-config", false},
		{"darwin", "/usr/bin/python3\n", false},
		{"darwin", "./python3", false},
		{"darwin", "/tmp/python3", false},
		{"plan9", "/usr/bin/python3", false},
	} {
		if got := systemPython(Call{Argv: []string{tc.path}}, tc.goos); got != tc.want {
			t.Errorf("%s %q = %v, want %v", tc.goos, tc.path, got, tc.want)
		}
	}
}

// The effect of an inline program under each interpreter path, on each system.
func TestInterpreterPathEffect(t *testing.T) {
	old := hostOS
	t.Cleanup(func() { hostOS = old })
	for _, tc := range []struct {
		goos, command string
		want          EffectKind
	}{
		{"darwin", `/usr/bin/python3 -c "open('a','w')"`, EffectWrites},
		{"linux", `/usr/bin/python3 -c "open('a','w')"`, EffectWrites},
		{"windows", `'C:\Program Files\Python312\python.exe' -c "open('a','w')"`, EffectWrites},
		{"windows", `/usr/bin/python3 -c "open('a','w')"`, EffectUnknown},
		{"windows", `'.\python.exe' -c "open('a','w')"`, EffectUnknown},
		{"windows", `'C:\Users\me\python.exe' -c "open('a','w')"`, EffectUnknown},
		{"darwin", `DEVELOPER_DIR=/tmp/x /usr/bin/python3 -c "open('a','w')"`, EffectUnknown},
		{"darwin", `/usr/bin/python3 script.py`, EffectUnknown},
	} {
		hostOS = tc.goos
		if got := Effect(Parse(tc.command, t.TempDir(), t.TempDir())); got.Kind != tc.want {
			t.Errorf("%s %s: %v (%s), want %v", tc.goos, tc.command, got.Kind, got.Reason, tc.want)
		}
	}
}
