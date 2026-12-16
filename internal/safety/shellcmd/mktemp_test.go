package shellcmd

import (
	"path/filepath"
	"strings"
	"testing"
)

// A variable assigned from mktemp is a path under the directory mktemp
// creates in; a ${name%suffix} trim of a known value stays known; $TMPDIR
// resolves only inside a mktemp template, and anything that is not certain
// stays unreadable.
func TestMktempAndTrimBindings(t *testing.T) {
	t.Setenv("TMPDIR", "/var/folders/xx/T")
	cases := []struct {
		cmd, want string // want: the last write's path, or "" for unreadable
	}{
		{"d=$(mktemp -d)\necho x > \"$d/probe.sh\"", "/var/folders/xx/T/tmp.XXXXXXXXXX/probe.sh"},
		{"d=\"$(mktemp -d -t openbox-uat)\"\necho x > \"$d/a\"", "/var/folders/xx/T/openbox-uat.XXXXXXXX/a"},
		{"d=$(mktemp -d \"${TMPDIR:-/tmp}/review.XXXXXX\")\ngit diff > \"$d/local.patch\"", "/var/folders/xx/T/review.XXXXXX/local.patch"},
		{"d=$(mktemp -d /tmp/doc.XXXXXX)\necho x > \"$d/a\"", "/tmp/doc.XXXXXX/a"},
		{"d=$(mktemp -d work.XXXX)\necho x > \"$d/a\"", "/repo/work.XXXX/a"},
		{"t=/tmp/r/tree\nr=\"${t%/tree}\"\necho x > \"$r/a\"", "/tmp/r/a"},
		{"t=/tmp/r/tree\nr=\"${t#/tmp/}\"\necho x > \"/$r/a\"", "/r/tree/a"},
		// Not certain: a computed template, a glob pattern, $TMPDIR outside
		// a mktemp, a script that set TMPDIR itself.
		{"d=$(mktemp -d \"$(pwd)/x.XXXX\")\necho x > \"$d/a\"", ""},
		{"t=/tmp/r/tree\nr=\"${t%/*}\"\necho x > \"$r/a\"", ""},
		{"echo x > \"$TMPDIR/a\"", ""},
		{"TMPDIR=$(pwd)\nd=$(mktemp -d)\necho x > \"$d/a\"", ""},
		// -p and --tmpdir place the directory where they say.
		{"d=$(mktemp -d -p /home/u)\necho x > \"$d/a\"", "/home/u/tmp.XXXXXXXXXX/a"},
		{"d=$(mktemp -d --tmpdir=/home/u)\necho x > \"$d/a\"", "/home/u/tmp.XXXXXXXXXX/a"},
	}
	for _, tc := range cases {
		e := Effect(Parse(tc.cmd, "/repo", "/home/u"))
		var got string
		if n := len(e.Changes); n > 0 {
			got = filepath.ToSlash(e.Changes[n-1].Path)
		}
		switch {
		case tc.want == "" && got != "" && !e.Unreadable():
			t.Errorf("%q: resolved to %q, want unreadable", tc.cmd, got)
		case tc.want != "" && !strings.HasPrefix(got, tc.want):
			t.Errorf("%q: last write %q, want %q (changes %+v)", tc.cmd, got, tc.want, e.Changes)
		}
	}
}

// mktemp itself creates its file in the temporary directory, which adds no
// change; a bare template is a write in the working directory.
func TestMktempEffect(t *testing.T) {
	if e := Effect(Parse("mktemp -d", "/repo", "/home/u")); len(e.Changes) != 0 || e.Kind != EffectWrites {
		t.Fatalf("mktemp -d = %+v", e)
	}
	e := Effect(Parse("mktemp work.XXXX", "/repo", "/home/u"))
	if len(e.Changes) != 1 || filepath.ToSlash(e.Changes[0].Path) != "/repo/work.XXXX" {
		t.Fatalf("mktemp with a bare template = %+v", e)
	}
}

// With no TMPDIR, mktemp's directory is the platform's: /tmp on POSIX, and
// on Windows the one GetTempPath (os.TempDir) gives: TMP, then TEMP, then
// USERPROFILE; none of them leaves it unknown.
func TestMktempDefaultTempDir(t *testing.T) {
	lookup := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tc := range []struct {
		goos string
		vars map[string]string
		want string
	}{
		{"darwin", map[string]string{"TMP": `C:\x`}, "/tmp"},
		{"linux", nil, "/tmp"},
		{"windows", map[string]string{"TMP": `C:\Users\dev\AppData\Local\Temp`, "TEMP": `D:\temp`}, `C:\Users\dev\AppData\Local\Temp`},
		{"windows", map[string]string{"TEMP": `D:\temp`, "USERPROFILE": `C:\Users\dev`}, `D:\temp`},
		// The profile folder is never the temp folder: only TMP, TEMP and
		// %LOCALAPPDATA%\Temp; otherwise the target is unresolved.
		{"windows", map[string]string{"TEMP": `D:\temp`, "USERPROFILE": `C:\Users\dev`}, `D:\temp`},
		{"windows", map[string]string{"USERPROFILE": `C:\Users\dev`, "LOCALAPPDATA": `C:\Users\dev\AppData\Local`}, `C:\Users\dev\AppData\Local\Temp`},
		{"windows", map[string]string{"USERPROFILE": `C:\Users\dev`}, ""},
		{"windows", nil, ""},
	} {
		if got := defaultTempDir(tc.goos, lookup(tc.vars)); got != tc.want {
			t.Errorf("%s %v: %q, want %q", tc.goos, tc.vars, got, tc.want)
		}
	}
}
