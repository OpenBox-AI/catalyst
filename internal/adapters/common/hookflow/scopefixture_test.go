package hookflow

// Shared by the rule scope tests. The public source has this file and only some
// of those tests, so keep helpers here that a published test uses.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
)

// scopeFixture is a checkout with a migrations folder a rule is about.
func scopeFixture(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"migrations/001.sql", "docs/guide.md", "src/app.ts", "archive/old.sql", "secrets/key.txt"} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("one\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return root
}

func scopeCall(t *testing.T, root, provider, tool string, input any) PerCallInput {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return PerCallInput{Scope: constraints.Scope{Provider: provider, SessionID: "s", Checkout: root}, Cwd: root, Tool: tool, Input: raw}
}

// scopeSkip is whether the action is proven to be outside the given parts,
// their paths included.
func scopeSkip(t *testing.T, in PerCallInput, about ...string) (string, *catalystClasses) {
	t.Helper()
	subject, err := rulechoice.ParseSubject(about)
	if err != nil {
		t.Fatal(err)
	}
	frame := perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)))
	c := &catalystClasses{in: in}
	facts, ok := c.scopeFacts(frame, catalystInspectionEvidence(frame, in))
	if !ok || !facts.excludes(*subject) {
		return "", c
	}
	c.bindScope(frame.call.Root, facts)
	return outsideSubjectNote, c
}
