package devconfig

import "testing"

// A machine policy's path is expanded only with the machine's own folders:
// a variable the developer's environment could set, or a malformed
// reference, refuses the path rather than taking it from this process.
func TestExpandMachinePathUsesOnlyMachineFolders(t *testing.T) {
	vars := map[string]string{
		"ProgramData":  `C:\ProgramData`,
		"ProgramFiles": `C:\Program Files`,
		"SystemDrive":  `C:`,
	}
	for _, tc := range []struct{ raw, want string }{
		{`%ProgramData%\OpenAI\Codex\requirements.toml`, `C:\ProgramData\OpenAI\Codex\requirements.toml`},
		{`%PROGRAMDATA%\corp\requirements.toml`, `C:\ProgramData\corp\requirements.toml`},
		{`%SystemDrive%\Policies\%ProgramFiles%`, `C:\Policies\C:\Program Files`},
		{`D:\Policies\codex\requirements.toml`, `D:\Policies\codex\requirements.toml`},
		{`%USERPROFILE%\codex\requirements.toml`, ""},
		{`%APPDATA%\codex.toml`, ""},
		{`%TEMP%\x`, ""},
		{`%ProgramData\codex.toml`, ""},
		{`C:\100%\codex.toml`, ""},
		{`%%\codex.toml`, ""},
	} {
		if got := expandMachinePath(tc.raw, vars); got != tc.want {
			t.Errorf("expandMachinePath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	// A folder Windows did not report is no expansion either.
	if got := expandMachinePath(`%ProgramData%\x`, map[string]string{"ProgramData": ""}); got != "" {
		t.Errorf("an empty folder expanded to %q", got)
	}
}
