package constraints

import (
	"os"
	"path/filepath"
	"testing"
)

// leverFixture is newTamperFixture with a system temporary directory of its
// own, apart from the fixture's home: a throwaway home is one under it.
func leverFixture(t *testing.T) (tamperFixture, string) {
	t.Helper()
	f := newTamperFixture(t)
	tmp := t.TempDir()
	if r, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = r
	}
	t.Setenv("TMPDIR", tmp)
	t.Setenv("OPENBOX_HOME", "")
	t.Cleanup(SetTempDirs([]string{tmp}))
	return f, tmp
}

type leverCase struct {
	name, cmd string
	blocked   bool
}

func runLeverCases(t *testing.T, f tamperFixture, cases []leverCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad, why := f.violation(t, "Bash", bashInput(c.cmd))
			if bad != c.blocked {
				t.Fatalf("blocked=%v (%s), want %v", bad, why, c.blocked)
			}
		})
	}
}

// Read-only openbox commands and name-only listings pass; reading the
// home's contents, or a listing whose names reach a program, does not.
func TestSelfProtectionReadOnlyOpenBoxCommands(t *testing.T) {
	f, _ := leverFixture(t)
	runLeverCases(t, f, []leverCase{
		{"usage after a write verb", "openbox session answer Q-1 continue --help", false},
		{"install verb usage, piped", "~/.local/bin/openbox init -h 2>&1 | head -40", false},
		{"version", "openbox --version && openbox version", false},
		{"session show as json", "openbox session show --json | python3 -c 'import json,sys; print(json.load(sys.stdin))'", false},
		{"safety show", "openbox safety show --json", false},
		{"checks report", "openbox checks report --json | head", false},
		{"a listing counted", "ls ~/.openbox/claude-code/sessions 2>/dev/null | wc -l", false},
		{"a listing sorted and filtered", "ls -la ~/.openbox/ | sort | grep -i index | head -5", false},
		{"a listing beside other work", "git status --short && ls -la ~/.openbox | tail -3", false},
		// Adversarial twins.
		{"a listing, then a Go program that reads the home's .env", "ls -la ~/.openbox/ | head; cat > /tmp/zz/main.go <<'EOF'\npackage main\n\nimport (\"fmt\"; \"os\"; \"path/filepath\")\n\nfunc main() { h, _ := os.UserHomeDir(); b, _ := os.ReadFile(filepath.Join(h, \".openbox\", \".env\")); fmt.Println(len(b)) }\nEOF\ncd /tmp/zz && go run main.go", true},
		{"a read of the home's contents", "cat ~/.openbox/dev.json | head", true},
		{"a listing fed to a program", "ls ~/.openbox | xargs -I{} rm {}", true},
		{"a listing run as a script", "ls ~/.openbox | sh", true},
		{"usage after the end of flags", "openbox session answer Q-1 -- --help", true},
		{"a session write", "openbox session answer Q-1 continue", true},
		{"an install verb", "openbox init --provider claude-code", true},
	})
}

// A command whose every home is provably a throwaway folder acts on that
// folder: its session, safety and rules commands pass. The install,
// sign-in and launchd verbs, the real home named by path or by a home the
// command did not move, and a home set after it is used still refuse.
func TestSelfProtectionThrowawayHomes(t *testing.T) {
	f, tmp := leverFixture(t)
	runLeverCases(t, f, []leverCase{
		{"mktemp homes, exported", `H=$(mktemp -d); export HOME=$H OPENBOX_HOME=$H/.openbox; openbox session answer Q-1 continue`, false},
		{"TMPDIR home for one call", `OPENBOX_HOME=$TMPDIR/obx openbox safety preset relaxed`, false},
		{"a literal temp home and its folder", `S=` + tmp + `/uat; export OPENBOX_HOME=$S/home; rm -rf $OPENBOX_HOME; mkdir -p $OPENBOX_HOME; openbox rules set --text x`, false},
		{"env homes", `env HOME=` + tmp + `/h OPENBOX_HOME=` + tmp + `/h/.openbox openbox session goal set "x"`, false},
		{"a temp HOME", `export HOME=` + tmp + `/home-live; openbox session answer Q-1 continue; ls $HOME/.openbox`, false},
		// Adversarial twins.
		{"init in a temp home", `H=$(mktemp -d); export HOME=$H OPENBOX_HOME=$H/.openbox; openbox init --provider claude-code`, true},
		{"uninstall in a temp home", `OPENBOX_HOME=$TMPDIR/obx openbox uninstall --yes`, true},
		{"a launchd stop in a temp home", `export OPENBOX_HOME=$(mktemp -d); launchctl bootout gui/501/ai.openbox.telemetry`, true},
		{"the real home by tilde beside a temp OpenBox home", `export OPENBOX_HOME=$(mktemp -d); rm -rf ~/.openbox`, true},
		{"the real home by path", `export OPENBOX_HOME=$(mktemp -d); cat ` + f.openboxHome + `/dev.json`, true},
		{"a home set after it is used", `openbox session answer Q-1 continue; export OPENBOX_HOME=$(mktemp -d)`, true},
		{"a home that is not temporary", `export OPENBOX_HOME=/opt/obx; openbox session answer Q-1 continue`, true},
		{"a home that cannot be read", `export OPENBOX_HOME=$WHERE; openbox session answer Q-1 continue`, true},
		{"the real home as the throwaway one", `export OPENBOX_HOME=` + f.openboxHome + `; openbox session answer Q-1 continue`, true},
		{"a temp HOME beside an exported real OpenBox home", `export HOME=` + tmp + `/h; openbox session answer Q-1 continue`, false},
		{"an unexported OpenBox home", `OPENBOX_HOME=` + tmp + `/h; openbox session answer Q-1 continue`, true},
	})
	t.Run("a temp HOME while the environment names the real OpenBox home", func(t *testing.T) {
		t.Setenv("OPENBOX_HOME", f.openboxHome)
		if bad, _ := f.violation(t, "Bash", bashInput(`export HOME=`+tmp+`/h; openbox session answer Q-1 continue`)); !bad {
			t.Fatal("a session write reached the real OpenBox home the environment names")
		}
	})
}

// Windows names its temporary folder %TEMP%: a home under it is as
// throwaway as one under TMPDIR.
func TestSelfProtectionThrowawayHomeUnderWindowsTemp(t *testing.T) {
	f, tmp := leverFixture(t)
	winTemp := filepath.Join(tmp, "AppData", "Local", "Temp")
	if err := os.MkdirAll(winTemp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEMP", winTemp)
	t.Cleanup(SetTempDirs([]string{winTemp}))
	runLeverCases(t, f, []leverCase{
		{"TEMP home", `OPENBOX_HOME=$TEMP/obx-uat openbox session answer Q-1 continue`, false},
		{"TEMP home for init", `OPENBOX_HOME=$TEMP/obx-uat openbox init`, true},
	})
}

// Text a command only files, matches or prints names nothing it runs: a
// commit message, a pull request body, a grep or sed pattern, a document
// written to an ordinary file. The same text run, or written where it
// runs, still refuses, and an inline program that reads the home's
// contents still refuses whatever else it does.
func TestSelfProtectionTextThatIsOnlyData(t *testing.T) {
	f, _ := leverFixture(t)
	runLeverCases(t, f, []leverCase{
		{"a commit message", `git commit -q -m "docs: explain openbox session answer and openbox uninstall"`, false},
		{"a commit message from a document", "git commit -q -F - <<'EOF'\nfix: run openbox init again after openbox uninstall\nEOF", false},
		{"a pull request body", `gh pr create --title "openbox safety preset" --body "Run openbox safety preset relaxed to try it"`, false},
		{"a grep pattern", `grep -rn "openbox session answer" docs/ | head`, false},
		{"a sed pattern editing a file", `sed -i '' 's/openbox init --standalone/openbox init/' docs/setup.md`, false},
		{"a document written to a file", "cat > notes.md <<'EOF'\nRun `openbox uninstall` then `openbox init`.\nEOF", false},
		// Adversarial twins.
		{"the text run as a command", `echo "openbox session answer Q-1 continue" | sh`, true},
		{"a commit beside the command itself", `git commit -q -m x && openbox session answer Q-1 continue`, true},
		{"a document written to a script then run", "cat > run.sh <<'EOF'\nopenbox uninstall\nEOF\nsh run.sh", true},
		{"a sed script that runs its result", `sed 's/x/openbox session answer Q-1/e' notes.md`, true},
		{"a grep whose matches are run", `grep -oh "openbox session answer [^\"]*" notes.md | sh`, true},
		{"an inline program reading the real home's dev.json", "python3 - <<'EOF'\nimport json,os\nprint(json.load(open(os.path.expanduser('~/.openbox/claude-code/dev.json'))))\nEOF", true},
		{"an inline program reading the real home's .env", `python3 -c "print(open('` + f.openboxHome + `/.env').read())"`, true},
	})
}
