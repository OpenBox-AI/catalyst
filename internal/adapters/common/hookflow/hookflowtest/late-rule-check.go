package hookflowtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// unclearEdit is a command whose files Catalyst cannot tell beforehand.
const unclearEdit = `sed -i s/1/2/ "$(cat target)"`

// RunLateRuleCheck plays a rule about files against commands that say nothing
// of the files they change. They run, the files are checked, and a commit
// waits until the files follow the rule.
func (h SessionHistory) RunLateRuleCheck(t *testing.T) {
	t.Helper()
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
	const original = "generated = 1\n"
	write(".gitignore", ".openbox/\nbuild/\n")
	write("gen/a.py", original)
	write("app.py", "a = 1\n")
	git("init", "-q")
	git("add", ".gitignore", "gen", "app.py")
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
	if out := call("break", unclearEdit, false, func() { write("gen/a.py", "generated = 2\n") }); !strings.Contains(out, "gen/a.py") || !strings.Contains(out, "broke rule") {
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
