package prompt

import "testing"

// A program answering prompts names each answer by its key, so two prompts
// sharing a key would receive the same answer.
func TestNoTwoPromptsShareAKey(t *testing.T) {
	seen := map[Key]bool{}
	for _, k := range Keys() {
		if k == "" {
			t.Fatal("a prompt has an empty key")
		}
		if seen[k] {
			t.Fatalf("key %q is used by two prompts", k)
		}
		seen[k] = true
	}
	for _, k := range []Key{KeyBackendURL, KeyCoreURL, KeyOrganization, KeyConfirm} {
		if !seen[k] {
			t.Errorf("Keys() omits %q", k)
		}
	}
}
