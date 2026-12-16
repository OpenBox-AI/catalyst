package launchcontext

import (
	"context"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"os"
	"path/filepath"
	"testing"
)

func TestContextCopyIsImmutableAndLocal(t *testing.T) {
	original := Context{ID: "launch", Provider: "codex", Bindings: map[string]string{"native": "reference"}}
	ctx := WithContext(context.Background(), original)
	original.Bindings["native"] = "changed"
	copy, ok := FromContext(ctx)
	if !ok || copy.Reference("native") != "reference" {
		t.Fatal("caller mutation changed provenance")
	}
	copy.Bindings["native"] = "changed again"
	again, _ := FromContext(ctx)
	if again.Reference("native") != "reference" {
		t.Fatal("reader mutation changed provenance")
	}
	if _, ok = FromContext(context.Background()); ok {
		t.Fatal("ambient context inferred")
	}
}

func TestDefaultStoreUsesExplicitProviderRoot(t *testing.T) {
	root := t.TempDir()
	t.Setenv(devconfig.EnvHome, root)
	want := filepath.Join(root, "codex", "launch-contexts")
	for _, provider := range []string{"codex", "claude-code", "muse"} {
		release, err := devconfig.BindProvider(provider)
		if err != nil {
			t.Fatal(err)
		}
		s, err := DefaultStore()
		release()
		if err != nil || s.Dir != want {
			t.Fatal("ambient provider changed registry owner")
		}
		if _, err := os.Stat(want); !os.IsNotExist(err) {
			t.Fatal("resolving store created state")
		}
	}
	t.Setenv(devconfig.EnvHome, "relative")
	if _, err := DefaultStore(); err == nil {
		t.Fatal("invalid home accepted")
	}
}
