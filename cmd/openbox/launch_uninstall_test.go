package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func TestTimelineLaunchUninstallRemovesRegistryOnly(t *testing.T) {
	isolateHome(t)
	store, err := launchcontext.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := store.Create(sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	neighbor := filepath.Join(filepath.Dir(store.Dir), "user-owned.txt")
	if err := os.WriteFile(neighbor, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(nil)
	inv := a.uninstallInventory(os.Getenv("HOME"))
	state := &uninstallState{}
	a.removeArtifacts(state, inv)
	if _, err := store.Resolve(token); err == nil {
		t.Fatal("uninstall retained launch capability")
	}
	if _, err := os.Stat(store.Dir); !os.IsNotExist(err) {
		t.Fatalf("registry remains: %v", err)
	}
	if raw, err := os.ReadFile(neighbor); err != nil || string(raw) != "keep" {
		t.Fatal("neighbor was removed")
	}
}
