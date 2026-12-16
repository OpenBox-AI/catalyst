package rulelock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
)

// The content hashes and lock keys the backend computes for the same rule
// files (src/modules/constraint/policy/__fixtures__/text-rules there): both
// sides must agree byte for byte, or a repository's committed rules and
// lockfile would read differently on the server.
func TestContentHashAndLockKeyVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "content-hash-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Files []struct {
			Name  string `json:"name"`
			File  string `json:"file"`
			Rules []struct {
				ID   string `json:"id"`
				Hash string `json:"hash"`
			} `json:"rules"`
		} `json:"files"`
		LockKeys []struct {
			Text, Model, Key string
			Paths            []string
			PromptVersion    string `json:"prompt_version"`
		} `json:"lock_keys"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, f := range v.Files {
		rules, err := rulefile.Parse([]byte(f.File))
		if err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		if len(rules) != len(f.Rules) {
			t.Fatalf("%s: %d rules, want %d", f.Name, len(rules), len(f.Rules))
		}
		for i, r := range rules {
			if r.Label != f.Rules[i].ID || r.Hash != f.Rules[i].Hash {
				t.Errorf("%s: %s %s, want %s %s", f.Name, r.Label, r.Hash, f.Rules[i].ID, f.Rules[i].Hash)
			}
		}
	}
	for _, k := range v.LockKeys {
		if got := Key(k.Text, k.Paths, k.Model, k.PromptVersion); got != k.Key {
			t.Errorf("Key(%q) = %s, want %s", k.Text, got, k.Key)
		}
	}
}
