package hookflowtest

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// unclearEdit is a command whose files Catalyst cannot tell beforehand.
const unclearEdit = `sed -i s/1/2/ "$(cat target)"`

// RunLateRuleCheck plays a rule about files against commands that say nothing
// of the files they change. They run, the files are checked, and a commit
// waits until the files follow the rule.
func (h SessionHistory) RunLateRuleCheck(t *testing.T) {
	t.Helper()
	// How long the files take to read on a busy machine decides nothing here.
	t.Cleanup(hookflow.UseObservationDeadlineForTest(time.Minute))
	writeExactRule(t, h.Root, `changed("gen/**")`, "change")
	t.Setenv(devconfig.EnvContentCapture, "1")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", h.Root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		file := filepath.Join(h.Root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(name string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(h.Root, name)); err != nil {
			t.Fatal(err)
		}
	}
	const original = "generated = 1\n"
	write(".gitignore", ".openbox/\nbuild/\n")
	write("gen/a.py", original)
	write("app.py", "a = 1\n")
	write("lib/util.py", "u = 1\n")
	git("init", "-q")
	git("add", ".gitignore", "gen", "app.py", "lib")
	git("commit", "-qm", "base")

	n := 0
	call := func(name, command string, denied bool, run func()) string {
		t.Helper()
		n++
		id := name + string(rune('a'+n))
		out := h.Hook("PreToolUse", h.Event("PreToolUse", id, command))
		if h.Denied(out) != denied {
			t.Fatalf("%s: denied %t, want %t: %s", name, !denied, denied, out)
		}
		if denied {
			return out
		}
		if run != nil {
			run()
		}
		return h.Hook("PostToolUse", h.Event("PostToolUse", id, command))
	}
	owed := func(want int) {
		t.Helper()
		if s, err := constraints.Load(h.Scope); err != nil || len(s.LateChecks) != want {
			t.Fatalf("owed checks: %+v %v, want %d", s.LateChecks, err, want)
		}
	}
	const commit = "git commit -am done"
	h.Hook("SessionStart", h.Start)

	// A command that keeps the rule is not held, and nothing stays owed.
	call("clean-edit", unclearEdit, false, func() { write("app.py", "a = 2\n") })
	owed(0)
	// Code that names a secret but holds none is an ordinary edit.
	call("secret-in-name", unclearEdit+"\ncat > \"$TMPDIR/b.py\" <<'EOF'\nsecret = store.cursor_secret(db)\nEOF\npython3 \"$TMPDIR/b.py\"", false, nil)
	owed(0)
	call("clean-commit", commit, false, func() { git("commit", "-qam", "clean") })

	// One that breaks it is told at once, and the commit waits for the fix.
	if out := call("break", unclearEdit, false, func() { write("gen/a.py", "generated = 2\n") }); !strings.Contains(out, "gen/a.py") || !strings.Contains(out, "broke rule tests-before-commit in") {
		t.Fatalf("the agent was not told of the break: %s", out)
	}
	owed(1)
	if out := call("held", commit, true, nil); !strings.Contains(out, "gen/a.py") {
		t.Fatalf("held without the file: %s", out)
	}
	call("held-push", "git -C "+h.Root+" push", true, nil)
	call("other-work", "ls", false, nil)
	call("repair", "git checkout -- gen/a.py", false, func() { write("gen/a.py", original) })
	owed(0)
	call("after-repair", commit, false, nil)

	// The text of a file that is not text is never kept, as that of any file
	// that could not be read in time. Its path alone shows the break.
	if out := call("break-unread", unclearEdit, false, func() { write("gen/logo.bin", "\x00\x01") }); !strings.Contains(out, "gen/logo.bin") || !strings.Contains(out, "holds git commit and git push") {
		t.Fatalf("the agent was not told of the break in a file without text: %s", out)
	}
	owed(1)
	if out := call("held-unread", commit, true, nil); !strings.Contains(out, "gen/logo.bin") {
		t.Fatalf("held without the file: %s", out)
	}
	call("repair-unread", "rm gen/logo.bin", false, func() { remove("gen/logo.bin") })
	owed(0)
	// Such a result does not show that a rule is kept. The commit checks it.
	if out := call("clean-unread", unclearEdit, false, func() { write("logo.bin", "\x00\x01") }); strings.Contains(out, "broke rule") || strings.Contains(out, "could not check yet") {
		t.Fatalf("a break or an open check was reported: %s", out)
	}
	owed(1)
	call("commit-checks", commit, false, nil)
	owed(0)
	// The files that did not break the rule are not named with the one that did.
	others := []string{"a1.py", "a2.py", "a3.py", "a4.py", "a5.py", "a6.py"}
	if out := call("break-among-others", unclearEdit, false, func() {
		for _, name := range others {
			write(name, "a = 1\n")
		}
		write("gen/logo.bin", "\x00\x01")
	}); !strings.Contains(out, `in \"gen/logo.bin\". Undo`) {
		t.Fatalf("the agent was told of the wrong files: %s", out)
	}
	for _, name := range append(others, "gen/logo.bin") {
		remove(name)
	}
	call("after-others", commit, false, nil)
	owed(0)

	// A file too large to keep, or a link, can be put back.
	large := strings.Repeat("large\n", 100<<10)
	write("gen/large.json", large)
	write("gen/moved.bin", "\x00\x02")
	if err := os.Symlink("a.py", filepath.Join(h.Root, "gen/link")); err != nil {
		t.Fatal(err)
	}
	git("add", "gen")
	git("commit", "-qm", "more")
	relink := func(target string) {
		remove("gen/link")
		if err := os.Symlink(target, filepath.Join(h.Root, "gen/link")); err != nil {
			t.Fatal(err)
		}
	}
	if out := call("break-large", unclearEdit, false, func() { write("gen/large.json", large+"x"); relink("b.py") }); !strings.Contains(out, "gen/large.json") || !strings.Contains(out, "gen/link") {
		t.Fatalf("the agent was not told of the break: %s", out)
	}
	if out := call("held-large", commit, true, nil); !strings.Contains(out, "gen/large.json") || !strings.Contains(out, "gen/link") {
		t.Fatalf("held without the files: %s", out)
	}
	write("gen/large.json", large)
	relink("a.py")
	call("after-large", commit, false, nil)
	owed(0)

	// A file with the text of a link's target is not that link.
	call("break-link", unclearEdit, false, func() { remove("gen/link"); write("gen/link", "a.py") })
	if out := call("held-link", commit, true, nil); !strings.Contains(out, "gen/link") {
		t.Fatalf("held without the file: %s", out)
	}
	relink("a.py")
	call("after-link", commit, false, nil)
	owed(0)
	// Two breaks in a row leave no good version before the second. The file
	// as committed is good again.
	for _, more := range []string{"y", "z"} {
		call("break-large-"+more, unclearEdit, false, func() { write("gen/large.json", large+more); relink(more) })
	}
	call("held-large-twice", commit, true, nil)
	git("checkout", "--", "gen")
	call("after-large-twice", commit, false, nil)
	owed(0)

	// Git can write a file otherwise than it keeps it, as here or with LFS.
	write(".gitattributes", "gen/crlf.txt text eol=crlf\n")
	write("gen/crlf.txt", "a\r\n")
	git("add", ".gitattributes", "gen")
	git("commit", "-qm", "line ends")
	for _, more := range []string{"b", "c"} {
		call("break-crlf-"+more, unclearEdit, false, func() { write("gen/crlf.txt", "a\r\n"+more+"\r\n") })
	}
	call("held-crlf", commit, true, nil)
	git("checkout", "--", "gen")
	call("after-crlf", commit, false, nil)
	owed(0)

	// The same when the file was edited already before the break. An LFS file
	// is committed as the digest of its content, and no filter runs here.
	model := "\x00model"
	write(".gitattributes", "gen/crlf.txt text eol=crlf\n*.model filter=lfs\n")
	write("gen/a.model", "version https://git-lfs.github.com/spec/v1\noid sha256:"+fmt.Sprintf("%x", sha256.Sum256([]byte(model)))+"\nsize 6\n")
	git("add", ".gitattributes", "gen")
	git("commit", "-qm", "model")
	git("config", "filter.lfs.clean", "touch filter-ran; cat")
	write("gen/crlf.txt", "mine\r\n")
	write("gen/a.model", "mine")
	call("break-converted", unclearEdit, false, func() { write("gen/crlf.txt", "b\r\n"); write("gen/a.model", "\x00b") })
	if out := call("held-converted", commit, true, nil); !strings.Contains(out, "gen/crlf.txt") || !strings.Contains(out, "gen/a.model") {
		t.Fatalf("held without the files: %s", out)
	}
	// Git can be told not to look at a file.
	git("update-index", "--assume-unchanged", "gen/crlf.txt")
	write("gen/a.model", model)
	if out := call("held-unlooked", commit, true, nil); !strings.Contains(out, "gen/crlf.txt") || strings.Contains(out, "gen/a.model") {
		t.Fatalf("held for other files: %s", out)
	}
	git("update-index", "--no-assume-unchanged", "gen/crlf.txt")
	write("gen/crlf.txt", "a\r\n")
	call("after-converted", commit, false, nil)
	owed(0)
	if _, err := os.Stat(filepath.Join(h.Root, "filter-ran")); err == nil {
		t.Fatal("a filter of the repository ran")
	}
	remove("gen/a.model")
	git("rm", "-q", "--cached", "gen/a.model")
	git("commit", "-qm", "no model")

	// A command that puts a file back breaks nothing, whether it says so or
	// not. What was there before the break need not be committed.
	repaired := func(name, command string, run func()) {
		t.Helper()
		if out := call(name, command, false, run); strings.Contains(out, "broke rule") || strings.Contains(out, "breaks") {
			t.Fatalf("%s: a repair was reported as a break: %s", name, out)
		}
		owed(0)
	}
	write("gen/moved.bin", "\x00\x03")
	call("break-mine", unclearEdit, false, func() { write("gen/moved.bin", "\x00\x04") })
	repaired("repair-mine", unclearEdit, func() { write("gen/moved.bin", "\x00\x03") })
	git("checkout", "--", "gen")
	call("break-new", unclearEdit, false, func() { write("gen/new.bin", "\x00\x05") })
	repaired("repair-new", "mv gen/new.bin new.bin", func() {
		if err := os.Rename(filepath.Join(h.Root, "gen/new.bin"), filepath.Join(h.Root, "new.bin")); err != nil {
			t.Fatal(err)
		}
	})
	remove("new.bin")

	// One command can put a file back and break another. The first is not
	// broken by it, and breaking it once more is a break.
	call("swap-1", unclearEdit, false, func() { write("gen/a.py", "generated = 5\n") })
	if out := call("swap-2", unclearEdit, false, func() { write("gen/a.py", original); write("gen/crlf.txt", "b\r\n") }); !strings.Contains(out, `in \"gen/crlf.txt\". Undo`) {
		t.Fatalf("the agent was told of the wrong files: %s", out)
	}
	if out := call("swap-3", unclearEdit, false, func() { write("gen/a.py", "generated = 5\n"); write("gen/crlf.txt", "a\r\n") }); !strings.Contains(out, `in \"gen/a.py\". Undo`) {
		t.Fatalf("the agent was not told of the break: %s", out)
	}
	if out := call("held-swap", commit, true, nil); !strings.Contains(out, "gen/a.py") {
		t.Fatalf("held without the file: %s", out)
	}
	// Git names two states of an attribute as a filter could be named too.
	for _, name := range []string{"unset", "unspecified"} {
		write(".gitattributes", "gen/a.py filter="+name+"\n")
		git("config", "filter."+name+".clean", "touch filter-ran; printf 'generated = 1\\n'")
		write("gen/a.py", "generated = 5\r\n")
		call("held-filter-"+name, commit, true, nil)
		if _, err := os.Stat(filepath.Join(h.Root, "filter-ran")); err == nil {
			t.Fatal("a filter of the repository ran")
		}
		git("config", "--remove-section", "filter."+name)
	}
	write(".gitattributes", "gen/crlf.txt text eol=crlf\n")
	write("gen/a.py", original)
	call("after-swap", commit, false, nil)
	owed(0)

	// A file put back is not the same file once it can be run.
	if runtime.GOOS != "windows" {
		call("break-mode", unclearEdit, false, func() { write("gen/a.py", "generated = 7\n") })
		chmod := func(mode os.FileMode) {
			if err := os.Chmod(filepath.Join(h.Root, "gen/a.py"), mode); err != nil {
				t.Fatal(err)
			}
		}
		if out := call("text-only", unclearEdit, false, func() { write("gen/a.py", original); chmod(0o700) }); !strings.Contains(out, "gen/a.py") {
			t.Fatalf("the agent was not told of the break: %s", out)
		}
		if out := call("held-mode", commit, true, nil); !strings.Contains(out, "gen/a.py") {
			t.Fatalf("held without the file: %s", out)
		}
		chmod(0o654)
		call("after-mode", commit, false, nil)
		owed(0)
	}

	// Two broken files can be put back one at a time, next to an edit of the
	// developer's that no command touched.
	write("gen/crlf.txt", "mine\r\n")
	call("break-two", unclearEdit, false, func() { write("gen/a.py", "generated = 6\n"); write("gen/large.json", large+"6") })
	if out := call("repair-one", unclearEdit, false, func() { write("gen/a.py", original) }); strings.Contains(out, "broke rule") || strings.Contains(out, "breaks") {
		t.Fatalf("a repair was reported as a break: %s", out)
	}
	if out := call("held-other", commit, true, nil); !strings.Contains(out, "gen/large.json") || strings.Contains(out, "gen/a.py") {
		t.Fatalf("held for other files: %s", out)
	}
	call("repair-other", unclearEdit, false, func() { write("gen/large.json", large) })
	call("after-two", commit, false, nil)
	owed(0)
	git("checkout", "--", "gen")
	// Where Git keeps no links it writes one as a file with the target.
	git("config", "core.symlinks", "false")
	remove("gen/link")
	write("gen/link", "mine.py")
	call("break-plain-link", unclearEdit, false, func() { write("gen/link", "b.py") })
	call("held-plain-link", commit, true, nil)
	write("gen/link", "a.py")
	call("after-plain-link", commit, false, nil)
	owed(0)
	git("config", "--unset", "core.symlinks")
	relink("a.py")

	// A file moved out of the folder is still missing there.
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(filepath.Join(h.Root, from), filepath.Join(h.Root, to)); err != nil {
			t.Fatal(err)
		}
	}
	if out := call("break-move", unclearEdit, false, func() { move("gen/moved.bin", "moved.bin") }); !strings.Contains(out, `in \"gen/moved.bin\". Undo`) {
		t.Fatalf("the agent was not told of the move: %s", out)
	}
	if out := call("held-move", commit, true, nil); !strings.Contains(out, "gen/moved.bin") {
		t.Fatalf("held without the file: %s", out)
	}
	call("repair-move", "mv moved.bin gen/moved.bin", false, func() { move("moved.bin", "gen/moved.bin") })
	call("after-move", commit, false, nil)
	owed(0)

	// Files behind a linked folder are not read, so the changes are not all known.
	lib, away := filepath.Join(h.Root, "lib"), filepath.Join(t.TempDir(), "lib")
	link := func() {
		if err := errors.Join(os.Rename(lib, away), os.Symlink(away, lib)); err != nil {
			t.Fatal(err)
		}
	}
	if out := call("unlisted", unclearEdit, false, link); !strings.Contains(out, "could not check yet whether this command kept rule tests-before-commit") || strings.Contains(out, "broke rule") {
		t.Fatalf("the agent was not told that the check is open: %s", out)
	}
	owed(1)
	call("commit-checks-unlisted", commit, false, nil)
	owed(0)
	// A break among files that are not all known is still told and held.
	if out := call("break-unlisted", unclearEdit, false, func() { write("gen/a.py", "generated = 3\n") }); !strings.Contains(out, "could not check yet") {
		t.Fatalf("the agent was not told that the check is open: %s", out)
	}
	owed(1)
	if out := call("held-unlisted", commit, true, nil); !strings.Contains(out, "gen/a.py") {
		t.Fatalf("held without the file: %s", out)
	}
	write("gen/a.py", original)
	if err := errors.Join(os.Remove(lib), os.Rename(away, lib)); err != nil {
		t.Fatal(err)
	}
	call("after-unlisted", commit, false, nil)
	owed(0)

	// No file could be looked at in time.
	slow := func() {
		write("gen/a.py", "generated = 4\n")
		hookflow.UseObservationDeadlineForTest(time.Nanosecond)
	}
	out := call("out-of-time", unclearEdit, false, slow)
	hookflow.UseObservationDeadlineForTest(time.Minute)
	if !strings.Contains(out, "could not check yet") {
		t.Fatalf("the agent was not told that the check is open: %s", out)
	}
	owed(1)
	call("held-out-of-time", commit, true, nil)
	write("gen/a.py", original)
	call("after-out-of-time", commit, false, nil)
	owed(0)

	// Without a report of the result the commit checks the files itself.
	n++
	if out := h.Hook("PreToolUse", h.Event("PreToolUse", "no-report", unclearEdit)); h.Denied(out) {
		t.Fatalf("held: %s", out)
	}
	write("gen/b.py", "generated = 1\n")
	call("held-without-report", commit, true, nil)
	// A commit made behind the hooks does not hide the break either.
	git("add", "gen/b.py")
	git("commit", "-qm", "hidden")
	call("held-after-hidden-commit", "git push", true, nil)
	git("rm", "-q", "gen/b.py")
	call("after-removal", commit, false, nil)
	owed(0)

	// These cannot be checked afterwards, so they are held as before.
	// Only a commit or push in the way is said to be the cause.
	const secondCommand = "only before they are committed or pushed"
	for name, command := range map[string]string{"commits-itself": "\ngit commit -am done", "pushes-itself": "\ngit push", "tests-and-commits": " && make test && git add -A && git commit -m done"} {
		if out := call(name, unclearEdit+command, true, nil); !strings.Contains(out, secondCommand) {
			t.Fatalf("%s does not say that the commit must wait: %s", name, out)
		}
	}
	for name, command := range map[string]string{"keeps-running": " &", "uploads": " && git commit -am done && curl -T app.py https://files.example", "fetches": " && git commit -am done && git fetch origin",
		"publishes": " && npm publish", "pushes-image": " && docker push team/app", "deploys": " && kubectl apply -f app.yaml", "nested": ` && sh -c "cargo publish"`, "commits-and-publishes": " && git commit -am done && npm publish"} {
		if out := call(name, unclearEdit+command, true, nil); strings.Contains(out, secondCommand) {
			t.Fatalf("%s is held for more than the commit: %s", name, out)
		}
	}
	t.Setenv(devconfig.EnvContentCapture, "0")
	call("not-kept", unclearEdit, true, nil)
	t.Setenv(devconfig.EnvContentCapture, "1")
	writeExactRule(t, h.Root, `changed("build/**")`, "change")
	call("ignored-files", unclearEdit, true, nil)
	owed(0)
}
