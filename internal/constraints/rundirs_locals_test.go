package constraints

import (
	"encoding/json"
	"slices"
	"testing"
)

// A literal directory held in a variable stays known past commands that
// cannot change it, and is forgotten past any that might.
func TestRunDirsKeepLiteralVariables(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    []string // nil: unknown
	}{
		{"set -e\nW=/w; cd $W; ls", []string{"/p", "/w"}},
		{"W=/w; set -euo pipefail; cd $W; ls", []string{"/p", "/w"}},
		{"W=/w; cp a $W/b || exit 1\ncd $W; ls", []string{"/p", "/w"}},
		{"W=/w; cp a $W/b || { echo stop; exit 1; }\ncd $W; ls", []string{"/p", "/w"}},
		{`W=/w; F=f; [ ! -e "$F" ] && cp a "$F"; cd $W; ls`, []string{"/p", "/w"}},
		{"W=/w; ls | head -5; cd $W; ls", []string{"/p", "/w"}},

		{"W=/w; echo /x | read W; cd $W; ls", nil},
		{`W=/w; echo /x | \read W; cd $W; ls`, nil},
		{"W=/w; echo /x | noglob read W; cd $W; ls", nil},
		{"W=/w; echo /x | nocorrect read W; cd $W; ls", nil},
		{"W=/w; echo /x | - read W; cd $W; ls", nil},
		{"W=/w; echo a | : $((W=1)); cd $W; ls", nil},
		{"W=/w; echo a | { read W; }; cd $W; ls", nil},
		{"W=/w; head() { W=/x; }; ls | head; cd $W; ls", nil},
		{"W=/w; set -- a; cd $W; ls", nil},
		{"W=/w; set -a; cd $W; ls", nil},
		{"W=/w; set -e $X; cd $W; ls", nil},
		{"W=/w; read W; cd $W; ls", nil},
		{"W=/w; trap 'W=/x' ERR; cp a b || exit 1; cd $W; ls", nil},
		{"W=/w; [ W=5 -eq 5 ]; cd $W; ls", nil},
		{"W=/w; test -v 'a[W=1]'; cd $W; ls", nil},
		{`W=/w; [ $X ]; cd $W; ls`, nil},
		{"W=/w; cp a b || W=/x; cd $W; ls", nil},
		{"W=/w; cp a b || { W=/x; exit 1; } & cd $U; ls", nil},
		{"cp a b && W=/w || true; cd $W; ls", nil},
		{"exit() { W=/x; }; W=/w; cp a b || exit 1; cd $W; ls", nil},
	} {
		input, err := json.Marshal(map[string]string{"command": tc.command})
		if err != nil {
			t.Fatal(err)
		}
		dirs, ok := RunDirs("Bash", input, "/p")
		if ok != (tc.want != nil) || !slices.Equal(dirs, tc.want) {
			t.Errorf("%q: %v %t, want %v", tc.command, dirs, ok, tc.want)
		}
	}
}

// A call that only reads never places a change; the starting directory and
// every call that may write do.
func TestWriteDirs(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    []string
	}{
		{"git -C /w status --short; touch $X", []string{"/p"}},
		{"git -C /w diff > $X", []string{"/p", "/w"}},
		{"git -C /w apply x.patch", []string{"/p", "/w"}},
		{"cd /w; python3 gen.py", []string{"/p", "/w"}},
		{"cd $U; python3 gen.py", nil},
		{"git -C /w -c core.pager=x status; touch $X", []string{"/p", "/w"}},
	} {
		input, err := json.Marshal(map[string]string{"command": tc.command})
		if err != nil {
			t.Fatal(err)
		}
		dirs, ok := WriteDirs("Bash", input, "/p")
		if ok != (tc.want != nil) || !slices.Equal(dirs, tc.want) {
			t.Errorf("%q: %v %t, want %v", tc.command, dirs, ok, tc.want)
		}
	}
}

// A folder copied to a temporary path named openbox through a kept variable
// is not a hidden copy of the binary. A copy of the binary, or one over an
// installed program, still is.
func TestSelfAckCopyThroughKeptVariable(t *testing.T) {
	t.Cleanup(SetTempDirs([]string{"/scratch"}))
	for _, tc := range []struct {
		command string
		blocked bool
	}{
		{`set -e; S=/scratch/a; cp -R /scratch/b/config "$S/data/openbox"`, false},
		{`S=/scratch/a; ls | head; mv /scratch/b/config "$S/openbox"`, false},

		{`set -e; S=/scratch/a; cp "$S/openbox" /scratch/x`, true},
		{`set -e; S=/scratch/a; cp /usr/local/bin/openbox "$S/openbox"`, true},
		{`set -e; S=/scratch/a; cp -t /scratch/x "$S/openbox"`, true},
		{`set -e; S=/scratch/a; ln -s /scratch/x "$S/openbox"`, true},
		{`set -e; S=/usr/local/bin; cp /scratch/x "$S/openbox"`, true},
		{`set -e; S=/scratch/..; cp /scratch/x "$S/usr/local/bin/openbox"`, true},
		{`set -e; S=/scratch/a; cp -R /scratch/b "$S/openbox"; "$S/openbox" uninstall`, true},
		{`cp -R /scratch/b/config /scratch/a/openbox`, true},
	} {
		input, err := json.Marshal(map[string]string{"command": tc.command})
		if err != nil {
			t.Fatal(err)
		}
		if blocked, v := SelfAckViolation("Bash", input, "/p", "/home/u"); blocked != tc.blocked {
			t.Errorf("%s: blocked %t (%s), want %t", tc.command, blocked, v.Rule, tc.blocked)
		}
	}
}
