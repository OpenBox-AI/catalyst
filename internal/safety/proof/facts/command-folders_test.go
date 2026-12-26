package facts

import (
	"slices"
	"testing"
)

func TestCommandFolders(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		dirs []string
	}{
		{"cd src && git status", []string{"/repo/src"}},
		{"cd src; git status", []string{"/repo", "/repo/src"}},
		// The bounded reader conservatively retains both outcomes for OR.
		{"cd src || git status", []string{"/repo", "/repo/src"}},
		{"(cd src); git status", []string{"/repo"}},
		{"cd $D; git status", nil},
		{"cd a && cd b && git status", []string{"/repo/a/b"}},
	} {
		f := Analyze(Input{Tool: "Bash", Command: tc.cmd, CWD: "/repo"})
		i := len(f.Commands) - 1
		got, ok := f.CommandFolders(i)
		if ok != (tc.dirs != nil) || !slices.Equal(got, tc.dirs) {
			t.Errorf("%s: got %v %t status %s", tc.cmd, got, ok, f.Parse.Status)
		}
		if ok {
			got[0] = "changed"
			again, _ := f.CommandFolders(i)
			if !slices.Equal(again, tc.dirs) {
				t.Error("mutable view")
			}
		}
		if _, ok := f.CommandFolders(i + 1); ok {
			t.Error("missing command")
		}
	}
}
