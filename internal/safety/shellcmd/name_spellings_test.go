package shellcmd

import "testing"

func TestNormalNameFoldsEverySpellingOfOneProgram(t *testing.T) {
	for in, want := range map[string]string{
		"openbox":                              "openbox",
		"OpenBox":                              "openbox",
		"OPENBOX.EXE":                          "openbox",
		"openbox.exe":                          "openbox",
		"openbox.cmd":                          "openbox",
		"openbox.bat":                          "openbox",
		"openbox.com":                          "openbox",
		"/usr/local/bin/openbox":               "openbox",
		`C:\Program Files\OpenBox\OPENBOX.EXE`: "openbox",
		"C:/Program Files/OpenBox/openbox.exe": "openbox",
		"GIT.EXE":                              "git",
		"git":                                  "git",
		"openbox-confirm":                      "openbox-confirm",
		".exe":                                 ".exe",
		"":                                     "",
	} {
		if got := NormalName(in); got != want {
			t.Errorf("NormalName(%q) = %q, want %q", in, got, want)
		}
	}
}
