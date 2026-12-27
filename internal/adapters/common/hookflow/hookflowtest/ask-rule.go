package hookflowtest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
)

// AskRule saves an Ask Me rule in the checkout at root for changes under dir.
// A saved rule holds an action whatever its effect. A rule from the chat only
// does so for a critical one.
func AskRule(t *testing.T, root, dir string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(localcore.RepoRuleFile))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	rules := "version: 1\nrules:\n  - label: ask-first\n    instruction: Ask before changing " + dir + "\n    check:\n      kind: path_scope\n      deny: [\"" + dir +
		"/**\"]\n    on_violation: acknowledge\n    on_timeout: allow\n    owner: me\n"
	if err := os.WriteFile(path, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
}
