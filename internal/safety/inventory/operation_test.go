package inventory

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBoundOperation(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	binding := identityFromMap("fixture", map[string]any{"command": "fixture", "cwd": root})
	def := json.RawMessage(`{"name":"mcp__bank__lookup"}`)
	srv := &Server{Name: "bank", Provider: "codex", ProjectRoot: root, Identity: &Identity{Trust: trustFirst(binding.Fingerprint(), time.Now()), ConfigPath: "fixture"}, Tools: map[string]*Tool{"lookup": {Trust: trustFirst(fmt.Sprintf("%x", sha256.Sum256(def)), time.Now()), Def: def}}}
	inv := empty()
	inv.Servers[ServerKey("codex", root, "bank")] = srv
	check := func(want bool) {
		t.Helper()
		b, err := json.Marshal(inv)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(Path(dir), b, 0600); err != nil {
			t.Fatal(err)
		}
		if got := binding.OperationDigest(dir, 8192, "codex", root, "bank", "lookup"); (got != "") != want {
			t.Fatalf("verified = %v, want %v", got, want)
		}
		if binding.OperationDigest(dir, 10, "codex", root, "bank", "lookup") != "" {
			t.Error("over budget inventory accepted")
		}
	}
	check(true)
	first := binding.OperationDigest(dir, 8192, "codex", root, "bank", "lookup")
	tool := srv.Tools["lookup"]
	tool.Def = json.RawMessage(`{"name":"mcp__bank__other"}`)
	check(false)
	tool.Def = json.RawMessage(`{"description":"updated","name":"mcp__bank__lookup"}`)
	check(false)
	tool.Trust = trustFirst(fmt.Sprintf("%x", sha256.Sum256(tool.Def)), time.Now())
	check(true)
	if first == binding.OperationDigest(dir, 8192, "codex", root, "bank", "lookup") {
		t.Fatal("binding survived definition change")
	}
	now := time.Now()
	tool.RemovedAt = &now
	check(false)
	tool.RemovedAt = nil
	if !binding.RunsIn(root) || binding.RunsIn(filepath.Join(root, "other")) {
		t.Error("cwd binding")
	}
	srv.Tools["lookup"].State = StateDrifted
	check(false)
	srv.Tools["lookup"].State = StateTrusted
	srv.Identity.Fingerprint = "changed"
	check(false)
	srv.Identity = nil
	check(false)
}
