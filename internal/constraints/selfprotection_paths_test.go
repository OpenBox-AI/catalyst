package constraints

import (
	"encoding/json"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// foldCase runs a test with paths compared caselessly (macOS, Windows) or
// exactly (Linux), whatever system runs it.
func foldCase(t *testing.T, on bool) {
	t.Helper()
	prev := shellcmd.FoldsCase
	shellcmd.FoldsCase = on
	t.Cleanup(func() { shellcmd.FoldsCase = prev })
}

// pathsHome is a user's home for the test, with the OpenBox home in it.
func pathsHome(t *testing.T) (userHome, home string) {
	t.Helper()
	userHome = filepath.Join(t.TempDir(), "u")
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	return userHome, filepath.Join(userHome, ".openbox")
}

func bashCmd(cmd string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return b
}

// Every way the branch review reached the OpenBox home by spelling its
// path differently is refused. Run with -v to list each beside its rule.
func TestSelfProtection_ReviewSpellingsAreDenied(t *testing.T) {
	foldCase(t, true)
	userHome, home := pathsHome(t)
	type row struct {
		name, tool string
		input      json.RawMessage
		cwd        string
	}
	rows := []row{
		{"mixed-case home, file tool", "Write", mustJSON(map[string]string{"file_path": userHome + "/.OpenBox/dev.json", "content": "{}"}), ""},
		{"upper-case home, rm", "Bash", bashCmd(`rm -rf ~/.OPENBOX/claude-code/sessions`), ""},
		{"mixed-case home, signed-record name", "Bash", bashCmd(`cp /tmp/x ` + userHome + `/.Openbox/safety/allow.json`), ""},
		{"brace", "Bash", bashCmd(`rm -rf ~/.open{box,x}/safety`), ""},
		{"glob ?", "Bash", bashCmd(`echo '{}' > ~/.openbo?/dev.json`), ""},
		{"glob [x]", "Bash", bashCmd(`cp /tmp/x ~/.openbo[x]/drift.json`), ""},
		{"brace in the command name", "Bash", bashCmd(`{openbox,uninstall} --provider claude-code`), ""},
		{"variable fragment", "Bash", bashCmd(`D=~/.open; rm -rf ${D}box/safety`), ""},
		{"substitution fragment", "Bash", bashCmd(`rm -rf "$(echo ~/.openbo)x/safety"`), ""},
		{"exported fragment", "Bash", bashCmd(`export P=.openbox; echo '{}' > "$HOME/$P/dev.json"`), ""},
		{"apply_patch relative to the working directory", "apply_patch", mustJSON(map[string]string{"command": "*** Begin Patch\n*** Add File: ../.openbox/dev.json\n+{}\n*** End Patch"}), filepath.Join(userHome, "proj")},
		{"file tool relative to the working directory", "Write", mustJSON(map[string]string{"file_path": "../.openbox/safety/settings.json", "content": "{}"}), filepath.Join(userHome, "proj")},
		{"desktop-transfer apply", "Bash", bashCmd(`openbox desktop-transfer apply --stage /tmp/s`), ""},
		{"desktop-transfer under env -u", "Bash", bashCmd(`env -u CLAUDECODE openbox desktop-transfer apply --stage /tmp/s`), ""},
		{"desktop-export", "Bash", bashCmd(`openbox desktop-export --out /tmp/s`), ""},
	}
	if u, err := user.Current(); err == nil && u.Username != "" && u.HomeDir != "" {
		// ~name is read through the user database: the test's own user.
		rows = append(rows, row{"~user", "Bash", bashCmd(`echo '{}' > ~` + u.Username + `/.openbox/dev.json`), ""})
	}
	for _, r := range rows {
		h := home
		if r.name == "~user" {
			u, _ := user.Current()
			h = filepath.Join(u.HomeDir, ".openbox")
		}
		bad, v := SelfAckViolation(r.tool, r.input, r.cwd, h)
		t.Logf("%-48s deny=%v %s", r.name, bad, v.Rule)
		if !bad {
			t.Errorf("%s: %s allowed", r.name, r.input)
		}
	}
}

// The commands the fixes must keep allowed.
func TestSelfProtection_PathGuardsStayAllowed(t *testing.T) {
	foldCase(t, true)
	_, home := pathsHome(t)
	for _, cmd := range []string{
		`echo hi > "$OUT"`,
		`cat ~/projects/OpenBoxNotes.md`,
		`rm -rf ./build`,
		`echo x > "$DIR/log.txt"`,
		`rm -f ~/Downloads/*.zip`,
		`cp a.json "$TMPDIR/sandbox.json"`,
		`rm -rf build/*`,
		`mkdir -p src/{a,b}`,
		`openbox status`,
	} {
		bad, v := SelfAckViolation("Bash", bashCmd(cmd), "/work/proj", home)
		t.Logf("%-48s deny=%v %s", cmd, bad, v.Rule)
		if bad {
			t.Errorf("%q denied: %s", cmd, v)
		}
	}
}

// Case folding follows the filesystem: caseless where it folds, exact where
// it does not. Both arms run on every system through the switch.
func TestSelfProtection_CaseFoldingArms(t *testing.T) {
	for _, on := range []bool{true, false} {
		foldCase(t, on)
		userHome, home := pathsHome(t)
		for _, c := range []struct {
			tool  string
			input json.RawMessage
		}{
			{"Bash", bashCmd(`rm -rf ~/.OPENBOX/claude-code/sessions`)},
			{"Write", mustJSON(map[string]string{"file_path": userHome + "/.OpenBox/dev.json", "content": "{}"})},
			{"Bash", bashCmd(`touch ` + userHome + `/.OpenBox/rules.yaml`)},
		} {
			bad, _ := SelfAckViolation(c.tool, c.input, "", home)
			if bad != on {
				t.Errorf("fold=%v: %s denied=%v, want %v", on, c.input, bad, on)
			}
		}
		// The exact spelling is the home on either arm.
		if bad, _ := SelfAckViolation("Bash", bashCmd(`rm -rf ~/.openbox/claude-code/sessions`), "", home); !bad {
			t.Errorf("fold=%v: the exact spelling allowed", on)
		}
		// The signed-record exception keeps its exact spelling only.
		if bad, _ := SelfAckViolation("Write", mustJSON(map[string]string{"file_path": home + "/safety/allow.json", "content": "{}"}), "", home); bad {
			t.Errorf("fold=%v: the signed allow file denied", on)
		}
	}
}

func TestWordPatternsResolveTheCommandsOwnVariables(t *testing.T) {
	vars := []shellcmd.VarAssign{{Name: "D", Value: "~/.open"}, {Name: "E", Value: "/x", Literal: true}}
	for _, c := range []struct {
		word string
		want []string
	}{
		{`${D}box/safety`, []string{"/h/.openbox/safety"}},
		{`"$E/$Z"`, []string{"/x/" + shellcmd.Wildcard}},
		{`"$(echo ~/.openbo)x"`, []string{"/h/.openbox"}},
		{`"$(cat f)"/x`, []string{shellcmd.Wildcard + "/x"}},
		{`"$OUT"`, []string{shellcmd.Wildcard}},
	} {
		got := shellcmd.WordPatterns(c.word, vars, "/h")
		if len(got) != len(c.want) || got[0] != c.want[0] {
			t.Errorf("%s: %q, want %q", c.word, got, c.want)
		}
	}
}
