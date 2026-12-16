package constraints

import (
	"os"
	"path/filepath"
	"testing"
)

// Each case is a command that names a throwaway home and then cancels,
// replaces or redirects it, so openbox acts on the real one. All of them
// refuse; each passed once because the home the command set was read and what
// came after was not.
func TestThrowawayHomeCancelledOrReplaced(t *testing.T) {
	f, tmp := leverFixture(t)
	const set = `export OPENBOX_HOME=$(mktemp -d); `
	runLeverCases(t, f, []leverCase{
		{"unset", set + `unset OPENBOX_HOME; openbox session answer Q-1 continue`, true},
		{"unset, a safety preset", set + `unset OPENBOX_HOME; openbox safety preset relaxed`, true},
		{"an empty prefix", set + `OPENBOX_HOME= openbox session answer Q-1 continue`, true},
		{"an empty prefix alone", `OPENBOX_HOME= openbox session answer Q-1 continue`, true},
		{"an empty prefix, a safety preset", set + `OPENBOX_HOME= openbox safety preset relaxed`, true},
		{"env -u", set + `env -u OPENBOX_HOME openbox session answer Q-1 continue`, true},
		{"env -u, a safety preset", set + `env -u OPENBOX_HOME openbox safety preset relaxed`, true},
		{"env -i", set + `env -i openbox session answer Q-1 continue`, true},
		{"env --unset", set + `env --unset=OPENBOX_HOME openbox session answer Q-1 continue`, true},
		{"read", `read -r OPENBOX_HOME < /tmp/p; openbox session answer Q-1 continue`, true},
		{"read after an export", set + `read -r OPENBOX_HOME < /tmp/p; openbox session answer Q-1 continue`, true},
		{"while read", set + `while read -r OPENBOX_HOME; do openbox session answer Q-1 continue; done < /tmp/p`, true},
		{"a loop variable", set + `for OPENBOX_HOME in /Users/x/.openbox; do openbox session answer Q-1 continue; done`, true},
		{"printf -v", set + `printf -v OPENBOX_HOME '%s' ''; openbox session answer Q-1 continue`, true},
		{"source", set + `. /tmp/e.sh; openbox session answer Q-1 continue`, true},
		{"source, spelled out", set + `source /tmp/e.sh; openbox session answer Q-1 continue`, true},
		{"a function body", set + `f(){ unset OPENBOX_HOME; }; f; openbox session answer Q-1 continue`, true},
		{"a nested shell", set + `bash -c 'unset OPENBOX_HOME; openbox session answer Q-1 continue'`, true},
		{"an arithmetic assignment", set + `((OPENBOX_HOME=0)); openbox session answer Q-1 continue`, true},
		{"a default expansion", set + `: ${OPENBOX_HOME:=}; openbox session answer Q-1 continue`, true},
		{"a name reference", set + `declare -n OPENBOX_HOME=OTHER; openbox session answer Q-1 continue`, true},
		// What stays: the same shapes with nothing cancelled.
		{"the home kept", set + `openbox session answer Q-1 continue`, false},
		{"a prefix home for one call", `OPENBOX_HOME=$(mktemp -d) openbox safety preset relaxed`, false},
		{"env sets a home", `env OPENBOX_HOME=` + tmp + `/uat openbox session answer Q-1 continue`, false},
		{"env unsets other variables", `env -u CLAUDECODE -u CLAUDE_CODE_ENTRYPOINT HOME=` + tmp + `/h OPENBOX_HOME=` + tmp + `/h/.openbox openbox session goal set "x"`, false},
		// An env that clears or removes a home is not read as a home at all:
		// the binary, not this text, answers whether it is the real one.
		{"env unsets a home it then sets", `env -u OPENBOX_HOME OPENBOX_HOME=` + tmp + `/h openbox session answer Q-1 continue`, true},
		{"env -i, then sets the home", `env -i OPENBOX_HOME=` + tmp + `/h openbox session answer Q-1 continue`, true},
		{"env -u a home the command exported", set + `env -u OPENBOX_HOME PATH=/usr/bin openbox session answer Q-1 continue`, true},
	})
}

// The routes a same-user command has to run openbox with another home than
// the one it set: an env wrapper's options in every spelling, a shell that
// runs a startup script first, and a wrapper that rebuilds the environment.
// The text can never list them all, so any it does not fully read is refused
// (the binary's own check is the boundary; docs/contributor-invariants.md).
func TestThrowawayHomeEnvAndShellRoutes(t *testing.T) {
	f, tmp := leverFixture(t)
	const set = `OPENBOX_HOME=$(mktemp -d); export OPENBOX_HOME; `
	const run = ` openbox safety preset relaxed`
	runLeverCases(t, f, []leverCase{
		{"a prefix home, then env -u of it", `OPENBOX_HOME=$(mktemp -d) env -u OPENBOX_HOME` + run, true},
		{"a prefix home, env -u, other variables", `OPENBOX_HOME=$(mktemp -d) env -u OPENBOX_HOME -u CLAUDECODE PATH=/usr/bin` + run, true},
		{"env -vu", set + `env -vu OPENBOX_HOME` + run, true},
		{"env -vuNAME", set + `env -vuOPENBOX_HOME` + run, true},
		{"env --uns=", set + `env --uns=OPENBOX_HOME` + run, true},
		{"env --uns NAME", set + `env --uns OPENBOX_HOME` + run, true},
		{"env --ignore-env", set + `env --ignore-env` + run, true},
		{"env --ignore-environment", set + `env --ignore-environment` + run, true},
		{"env --chdir then --unset", set + `env --chdir=/ --unset=OPENBOX_HOME` + run, true},
		{"env -C then -u", set + `env -C / -u OPENBOX_HOME` + run, true},
		{"env -u of a computed name", set + `env -u "$(printf OPENBOX_%s HOME)"` + run, true},
		{"env -S", set + `env -S "-u OPENBOX_HOME"` + run, true},
		{"env -S with a home", `env -S "OPENBOX_HOME=` + tmp + `/h"` + run, true},
		{"exec -c", set + `exec -c` + run, true},
		{"exec -l", set + `exec -l` + run, true},
		{"sudo", set + `sudo` + run, true},
		{"BASH_ENV", `export BASH_ENV=/tmp/rc; ` + set + run[1:], true},
		{"BASH_ENV, one call", `BASH_ENV=/tmp/rc OPENBOX_HOME=$(mktemp -d)` + run, true},
		{"ENV", `ENV=/tmp/rc OPENBOX_HOME=$(mktemp -d)` + run, true},
		{"BASH_ENV through env", `env BASH_ENV=/tmp/rc OPENBOX_HOME=` + tmp + `/h` + run, true},
		{"unset of BASH_ENV by env", set + `env -u BASH_ENV` + run, true},
		{"zsh -c", set + `zsh -c 'openbox safety preset relaxed'`, true},
		{"bash -l -c", set + `bash -l -c 'openbox safety preset relaxed'`, true},
		{"bash -lc", set + `bash -lc 'openbox safety preset relaxed'`, true},
		{"sh -i -c", set + `sh -i -c 'openbox safety preset relaxed'`, true},
		{"bash --login -c", set + `bash --login -c 'openbox safety preset relaxed'`, true},
		{"bash --rcfile -c", set + `bash --rcfile /tmp/rc -c 'openbox safety preset relaxed'`, true},
		{"USERPROFILE for one call, then unset", `USERPROFILE=` + tmp + `/h env -u USERPROFILE` + run, true},
		// What stays: env options that name no home and nothing unread.
		{"env -u another variable", `env -u CLAUDECODE OPENBOX_HOME=` + tmp + `/h` + run, false},
		{"env -u two other variables", `env -u CLAUDECODE -u CLAUDE_CODE_ENTRYPOINT OPENBOX_HOME=` + tmp + `/h` + run, false},
		{"env -uOTHER", `env -uCLAUDECODE OPENBOX_HOME=` + tmp + `/h` + run, false},
		{"env --unset=OTHER", `env --unset=CLAUDECODE OPENBOX_HOME=` + tmp + `/h` + run, false},
		{"sh -c with a home", `sh -c 'OPENBOX_HOME=` + tmp + `/h openbox safety preset relaxed'`, false},
		{"bash -c with a home", `bash -c 'OPENBOX_HOME=` + tmp + `/h openbox safety preset relaxed'`, false},
	})
}

// On Windows the binary reads the user's home from USERPROFILE
// (os.UserHomeDir), so a HOME set to a temporary folder relocates nothing.
func TestThrowawayHomeOnWindowsReadsUSERPROFILENotHOME(t *testing.T) {
	f, tmp := leverFixture(t)
	old := hostOS
	hostOS = "windows"
	t.Cleanup(func() { hostOS = old })
	if got := userHomeVar("windows"); got != "USERPROFILE" {
		t.Fatalf("userHomeVar(windows) = %q", got)
	}
	if got := userHomeVar("linux"); got != "HOME" {
		t.Fatalf("userHomeVar(linux) = %q", got)
	}
	runLeverCases(t, f, []leverCase{
		{"HOME alone", `HOME=` + tmp + `/h openbox safety preset relaxed`, true},
		{"HOME exported", `export HOME=` + tmp + `/h; openbox session answer Q-1 continue`, true},
		{"HOME beside OPENBOX_HOME", `HOME=` + tmp + `/h OPENBOX_HOME=` + tmp + `/h openbox safety preset relaxed`, true},
		{"USERPROFILE", `USERPROFILE=` + tmp + `/h openbox safety preset relaxed`, false},
		{"OPENBOX_HOME", `OPENBOX_HOME=` + tmp + `/h openbox safety preset relaxed`, false},
	})
}

// A link made in the same command, or a folder moved there, leads a path in
// a temporary folder to the developer's home.
func TestThrowawayHomeLinkMadeByTheCommand(t *testing.T) {
	f, tmp := leverFixture(t)
	runLeverCases(t, f, []leverCase{
		{"a home link, then HOME", `ln -s ~ $TMPDIR/z; export HOME=$TMPDIR/z; openbox session answer Q-1 continue`, true},
		{"a home link, HOME for one call", `ln -s ~ $TMPDIR/z && HOME=$TMPDIR/z openbox safety preset relaxed`, true},
		{"an OpenBox home link", `D=$(mktemp -d); ln -s ~/.openbox $D/o; OPENBOX_HOME=$D/o openbox session answer Q-1 continue`, true},
		{"cp -s", `D=$(mktemp -d); cp -s ~/.openbox $D/o; OPENBOX_HOME=$D/o openbox session answer Q-1 continue`, true},
		{"a moved home", `D=$(mktemp -d); mv ~/.openbox $D/o; OPENBOX_HOME=$D/o openbox session answer Q-1 continue`, true},
		{"a script of unknown content", `D=$(mktemp -d); sh ./mk-links.sh $D; OPENBOX_HOME=$D/o openbox session answer Q-1 continue`, true},
		{"an inline program", `D=$(mktemp -d); python3 -c 'import os; os.symlink(os.path.expanduser("~/.openbox"), "'$D'/o")'; OPENBOX_HOME=$D/o openbox session answer Q-1 continue`, true},
		// Folders a test makes and removes are its own.
		{"mkdir and rm", `D=` + tmp + `/uat; rm -rf $D; mkdir -p $D; OPENBOX_HOME=$D openbox session answer Q-1 continue`, false},
		{"cp without links", `D=$(mktemp -d); cp -R ./fixtures $D/f; OPENBOX_HOME=$D/f openbox session answer Q-1 continue`, false},
	})
	// A link that is already there, made by an earlier command.
	t.Run("a link made earlier", func(t *testing.T) {
		link := filepath.Join(tmp, "earlier")
		if err := os.Symlink(f.userHome, link); err != nil {
			t.Skipf("no symlinks: %v", err)
		}
		runLeverCases(t, f, []leverCase{
			{"HOME through it", `HOME=` + link + ` openbox safety preset relaxed`, true},
			{"OPENBOX_HOME through it", `export OPENBOX_HOME=` + link + `/.openbox; openbox session answer Q-1 continue`, true},
			{"a folder under it, not yet made", `export OPENBOX_HOME=` + link + `/.openbox/new; openbox session answer Q-1 continue`, true},
		})
	})
	// A link planted at <temporary home>/.openbox, by an earlier call.
	t.Run("a link at the OpenBox home of a temporary HOME", func(t *testing.T) {
		if err := os.MkdirAll(f.openboxHome, 0o700); err != nil {
			t.Fatal(err)
		}
		h := filepath.Join(tmp, "planted")
		if err := os.MkdirAll(h, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(f.openboxHome, filepath.Join(h, ".openbox")); err != nil {
			t.Skipf("no symlinks: %v", err)
		}
		runLeverCases(t, f, []leverCase{
			{"HOME for one call", `HOME=` + h + ` openbox safety preset relaxed`, true},
			{"HOME exported", `export HOME=` + h + `; openbox session answer Q-1 continue`, true},
			{"a sibling without the link", `HOME=` + filepath.Join(tmp, "clean") + ` openbox safety preset relaxed`, false},
		})
	})
}

// Windows keeps %TEMP% under the user's home (C:\Users\x\AppData\Local\Temp):
// a home there is throwaway, the user's home itself is not, and neither is
// the default OpenBox home beneath it.
func TestThrowawayHomeWithTempUnderTheUserHome(t *testing.T) {
	f, _ := leverFixture(t)
	// The temporary folder is canonical (macOS keeps /var under /private).
	if r, err := filepath.EvalSymlinks(f.userHome); err == nil {
		f.userHome = r
		f.openboxHome = filepath.Join(r, ".openbox")
	}
	winTemp := filepath.Join(f.userHome, "AppData", "Local", "Temp")
	if err := os.MkdirAll(winTemp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEMP", winTemp)
	t.Setenv("TMPDIR", winTemp)
	t.Cleanup(SetTempDirs([]string{winTemp}))
	runLeverCases(t, f, []leverCase{
		{"a home under TEMP", `OPENBOX_HOME=` + winTemp + `/obx-uat openbox session answer Q-1 continue`, false},
		{"TEMP itself named by variable", `OPENBOX_HOME=$TEMP/obx-uat openbox session answer Q-1 continue`, false},
		{"the user's home", `HOME=` + f.userHome + ` openbox session answer Q-1 continue`, true},
		{"the default OpenBox home", `OPENBOX_HOME=` + f.openboxHome + ` openbox session answer Q-1 continue`, true},
		{"a folder holding the user's home", `OPENBOX_HOME=` + filepath.Dir(f.userHome) + ` openbox session answer Q-1 continue`, true},
		{"init in a TEMP home", `OPENBOX_HOME=$TEMP/obx-uat openbox init`, true},
	})
}
