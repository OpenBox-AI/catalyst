package constraints

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// pythonEdit is a command that runs an inline Python program which edits the
// file target names. The program's text names the OpenBox home, as a test
// fixture or a report does.
func pythonEdit(before, python, target string) string {
	return before + python + " - " + target + " <<'EOF'\n" +
		"import sys\np=sys.argv[1]; s=open(p,encoding=\"utf-8\").read()\n" +
		"s=s.replace('CASES','''\"touch ~/.openbox/rules.yaml\"''')\n" +
		"open(p,\"w\",encoding=\"utf-8\").write(s)\nEOF"
}

// systemPythonPath is a Python in a folder only an administrator can write,
// on the system the test runs on.
func systemPythonPath() string {
	if runtime.GOOS == "windows" {
		return `"/c/Program Files/Python312/python.exe"`
	}
	return "/usr/bin/python3"
}

// An inline program whose writes are read may mention the OpenBox home,
// however the command spells the interpreter and the file.
func TestSelfAckReadsPythonByItsWrites(t *testing.T) {
	userHome, home := pathsHome(t)
	repo := filepath.Join(userHome, "code", "repo")
	literal := `"` + filepath.ToSlash(filepath.Join(repo, "a_test.go")) + `"`
	inFolder, system := `"$PWD/a_test.go"`, systemPythonPath()
	for name, cmd := range map[string]string{
		"plain, literal path":             pythonEdit("", "python3", literal),
		"plain, relative path":            pythonEdit("", "python3", "a_test.go"),
		"isolated, literal path":          pythonEdit("", "python3 -I", literal),
		"plain, folder variable":          pythonEdit("", "python3", inFolder),
		"plain, braced variable":          pythonEdit("", "python3", `"${PWD}/a_test.go"`),
		"after a command that stays":      pythonEdit("git status && ", "python3", inFolder),
		"after a subshell that moves":     pythonEdit("(cd /tmp); ", "python3", inFolder),
		"system python, literal path":     pythonEdit("", system, literal),
		"system python, folder variable":  pythonEdit("", system, inFolder),
		"system python, isolated":         pythonEdit("", system+" -I", literal),
		"system python, after a variable": pythonEdit("X=1; ", system, inFolder),
	} {
		t.Run("allowed "+name, func(t *testing.T) {
			if bad, v := SelfAckViolation("Bash", bashCmd(cmd), repo, home); bad {
				t.Fatalf("refused: %s", v.Why)
			}
		})
	}

	refused := map[string]string{
		"home by variable":                 pythonEdit("", "python3", `"$HOME/.openbox/rules.yaml"`),
		"home above the folder":            pythonEdit("", "python3", `"$PWD/../../.openbox/rules.yaml"`),
		"system python, home":              pythonEdit("", system, "~/.openbox/rules.yaml"),
		"system python, home above folder": pythonEdit("", system, `"$PWD/../../.openbox/rules.yaml"`),
		"system python, redirected":        pythonEdit("DEVELOPER_DIR=/tmp/x ", system, literal),
		"system python, by export":         pythonEdit("export DEVELOPER_DIR=/tmp/x; ", system, literal),
		"system python, by env":            pythonEdit("env PYTHONPATH=/tmp/x ", system, literal),
		"system python, unread export":     pythonEdit("export $(cat .env); ", system, literal),
		"system python, sourced file":      pythonEdit(". ./env.sh; ", system, literal),
		"relative interpreter":             pythonEdit("", "./python3", literal),
		"nested interpreter":               pythonEdit("", "tools/python3", literal),
		"temporary interpreter":            pythonEdit("", "/tmp/python3", literal),
		"project interpreter":              pythonEdit("", filepath.ToSlash(filepath.Join(repo, "python3")), literal),
		"home interpreter":                 pythonEdit("", "~/bin/python3", literal),
		"climbing interpreter":             pythonEdit("", "/usr/bin/../../tmp/python3", literal),
		"backslash interpreter":            pythonEdit("", `'.\python3.exe'`, literal),
		"a target known at run time":       pythonEdit("", "python3", `"$TARGET"`),
		"timed cd, relative path":          pythonEdit("time cd ~/.openbox; ", "python3", "rules.yaml"),
		"chdir, relative path":             pythonEdit("chdir ~/.openbox; ", "python3", "rules.yaml"),
		// Bash has no chdir, and stays where it was.
		"chdir that fails":         pythonEdit("cd ~; chdir /tmp; ", "python3", ".openbox/rules.yaml"),
		"chdir that fails, a copy": "cd ~; chdir /tmp; cp x .open*/rules.yaml",
		// A function takes the place of the program it is named after.
		"system python, a function":        pythonEdit("/usr/bin/python3() { ./tool \"$@\"; }; ", system, literal),
		"system python, by read":           pythonEdit("set -a; read DEVELOPER_DIR < f; ", system, literal),
		"system python, by printf":         pythonEdit("printf -v DEVELOPER_DIR /tmp/x; ", system, literal),
		"system python, by a default":      pythonEdit(": ${DEVELOPER_DIR:=/tmp/x}; ", system, literal),
		"system python, by a split name":   pythonEdit("set -a; read DEVELOPER''_DIR < f; ", system, literal),
		"system python, by a built name":   pythonEdit("n=DEVELOPER; read ${n}_DIR < f; ", system, literal),
		"framework python":                 pythonEdit("", "/Library/Frameworks/Python.framework/Versions/3.11/bin/python3.11", literal),
		"homebrew python":                  pythonEdit("", "/opt/homebrew/bin/python3", literal),
		"folder variable, a pattern after": pythonEdit("print -v P''WD ~/.open*; ", "python3", `"$PWD/rules.yaml"`),
	}
	// Whatever may move the folder or set the variable first leaves the
	// folder variable unknown.
	for _, before := range []string{
		"cd /tmp; ", "cd sub && ", "'cd' /tmp; ", "builtin cd /tmp; ", "command cd /tmp; ", "chdir /tmp; ", "time cd /tmp; ",
		"pushd /tmp; ", "popd; ", "CDPATH=/tmp cd sub; ", "true || cd /tmp; ", "if true; then cd /tmp; fi; ",
		"f() { cd /tmp; }; f; ", "eval 'cd /tmp'; ", "trap 'cd /tmp' DEBUG; ",
		"PWD=/tmp; ", "PWD=/tmp ", "export PWD=/tmp; ", "read PWD < f; ", "printf -v PWD /tmp; ", "print -v PWD /tmp; ",
		"for PWD in /tmp; do :; done; ", "unset PWD; : ${PWD:=/tmp}; ", "x=PW; read ${x}D < f; ",
		"print -v P''WD /tmp; ", "vared P''WD; ", "strftime -s P''WD x; ", `x=PW; print -v ${x}D /tmp; `,
	} {
		refused["after "+before] = pythonEdit(before, "python3", inFolder)
	}
	for name, cmd := range refused {
		t.Run("refused "+name, func(t *testing.T) {
			if bad, _ := SelfAckViolation("Bash", bashCmd(cmd), repo, home); !bad {
				t.Fatal("allowed")
			}
		})
	}
	if bad, _ := SelfAckViolation("Bash", bashCmd(pythonEdit("", "python3", inFolder)), "", home); !bad {
		t.Error("allowed with no known folder")
	}
}

// A copy into a folder that shares the binary's name is no copy of the
// binary. Anything that takes the binary, may replace it, or reaches one of
// OpenBox's own folders is still refused.
func TestSelfAckTellsAFolderFromTheBinary(t *testing.T) {
	userHome, home := pathsHome(t)
	repo := filepath.Join(userHome, "code", "repo")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("AppData", filepath.Join(userHome, "AppData", "Roaming"))
	t.Setenv("LocalAppData", filepath.Join(userHome, "AppData", "Local"))
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(repo, "cmd", "openbox")
	for _, dir := range []string{source, filepath.Join(home, "openbox"), filepath.Join(userHome, ".config", "openbox"),
		filepath.Join(config, "openbox"), filepath.Join(cache, "openbox")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "openbox"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(config, filepath.Join(repo, "link")); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	folder := func(parts ...string) string { return "'" + filepath.ToSlash(filepath.Join(parts...)) + "/'" }
	for _, cmd := range []string{
		"cp some_test.go cmd/openbox/",
		"cp a_test.go b_test.go ./cmd/openbox/",
		"mv some_test.go cmd/openbox/",
		"cp some_test.go " + folder(source),
		`cp some_test.go "$PWD/cmd/openbox/"`,
		"cd cmd && cp ../some_test.go openbox/",
	} {
		if bad, v := SelfAckViolation("Bash", bashCmd(cmd), repo, home); bad {
			t.Errorf("%s: refused: %s", cmd, v.Why)
		}
	}
	for _, cmd := range []string{
		"cp openbox /tmp/x",
		"cp bin/openbox cmd/openbox/",
		"cp cmd/openbox/openbox.exe cmd/openbox/",
		"cp /usr/local/bin/openbox /tmp/x/",
		`cp "$(command -v openbox)" cmd/openbox/`,
		"cp -R cmd/openbox/ /tmp/x",
		"cp -t /tmp/x cmd/openbox/",
		"cp --target-directory=/tmp/x cmd/openbox/",
		"cp --target=/tmp/x cmd/openbox/",
		"cp -T /tmp/new cmd/openbox/",
		"cp cmd/openbox/",
		"cp /tmp/new /usr/local/bin/openbox",
		"cp /tmp/new cmd/openbox",
		"cp /tmp/new openbox/", // a file, not a folder
		"cp /tmp/new missing/openbox/",
		"cp /tmp/new link/openbox/", // a link into OpenBox's settings
		"ln -s /opt o; cp /tmp/new cmd/openbox/",
		"cd $X; cp /tmp/new cmd/openbox/",
		"rsync -a /tmp/new cmd/openbox/",
		"ln -s /tmp/new cmd/openbox/",
		"ln -s bin/openbox x",
		// A pattern may match the binary.
		"cp bin/open* cmd/openbox/",
		"cp bin/[o]penbox cmd/openbox/",
		"mv bin/open* cmd/openbox/",
		// The copy may run after what is written behind it.
		"f() { cp /tmp/new cmd/openbox/; }; mv cmd old; ln -s ~/.config cmd; f",
		"for i in 1 2; do cp /tmp/new cmd/openbox/; mv cmd old; ln -s ~/.config cmd; done",
		"cp /tmp/new cmd/openbox/ | ln -sfn ~/.config cmd",
		// A cd may fail and leave the command in OpenBox's settings folder.
		"cd ~/.config; cd " + filepath.ToSlash(filepath.Join(repo, "cmd")) + " x; cp /tmp/new openbox/",
		"cp /tmp/new '/Library/Application Support/OpenBox/'",
		"cp /tmp/new /opt/openbox/",
		"cp /tmp/new ~/.config/openbox/",
		"cp /tmp/new ../../.config/openbox/",
		"cd ~/.config && cp /tmp/new openbox/",
		"cp /tmp/new " + folder(config, "openbox"),
		"cp /tmp/new " + folder(home, "openbox"),
		"cd " + folder(cache) + " && cp /tmp/new openbox/",
	} {
		if bad, _ := SelfAckViolation("Bash", bashCmd(cmd), repo, home); !bad {
			t.Errorf("%s: allowed", cmd)
		}
	}
}

// The refusal of a program OpenBox could not read is marked and offers a way
// that works. A real change to OpenBox keeps its own message.
func TestSelfAckMarksAnUnreadableProgram(t *testing.T) {
	userHome, home := pathsHome(t)
	repo := filepath.Join(userHome, "code", "repo")
	_, v := SelfAckViolation("Bash", bashCmd(pythonEdit("", "./python3", "a_test.go")), repo, home)
	if !v.Unread || !strings.Contains(v.Why, "could not tell where the inline program writes") || !strings.Contains(v.Help, "file-editing tool, such as Edit") {
		t.Errorf("unreadable program: %+v", v)
	}
	_, v = SelfAckViolation("Bash", bashCmd(pythonEdit("", "python3", "~/.openbox/rules.yaml")), repo, home)
	if !v.hit() || v.Unread || v.Help != selfAckHelp {
		t.Errorf("write in the home: %+v", v)
	}
}
