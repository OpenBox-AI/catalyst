package lms

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestActionJudgeSelectionUsesIsolatedDevelopmentProfile(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(devconfig.SetManagedRootForTest(filepath.Join(root, "engine")))
	profile := filepath.Join(root, "profile")
	managed := filepath.Join(root, "managed.json")
	if err := os.WriteFile(managed, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvHome, profile)
	t.Setenv(devconfig.EnvManagedConfig, managed)
	cfg := InferenceConfig{
		Agents:  map[string]Selection{Claude: {Provider: Codex, Model: "selected", Effort: "high"}},
		Default: Selection{Provider: Claude, Model: "global", Effort: "low"},
	}
	if err := SaveInference(cfg); err != nil {
		t.Fatal(err)
	}
	assertDefaultJev(t)
	cfg.ActionJudge = json.RawMessage(`{"adapter":"jev-style","endpoint":"http://127.0.0.1:17873/v1/score"}`)
	if err := SaveInference(cfg); err != nil {
		t.Fatal(err)
	}
	selected := ResolveActionJudge(Claude)
	if selected.Adapter != jevStyleJudge || selected.Checker.Model != jevStyleModel || NewActionJudge(selected, nil) == nil {
		t.Fatalf("could not select Jev in isolated development profile: %+v", selected)
	}
	if got := ResolveChecker(t.Context(), Claude); got != cfg.Agents[Claude] {
		t.Fatalf("action judge changed the normal session checker: %+v", got)
	}
	if got := ResolveDefault(t.Context()); got != cfg.Default {
		t.Fatalf("action judge changed the product default: %+v", got)
	}
	loaded, err := LoadInference()
	if err != nil || SaveInference(loaded) != nil || ResolveActionJudge(Claude) != selected {
		t.Fatalf("general inference settings write lost Jev configuration: %v", err)
	}
	cfg.ActionJudge = json.RawMessage(`{"adapter":"jev-style","endpoint":"http://127.0.0.1:17874/v1/score"}`)
	if err := SaveInference(cfg); err != nil {
		t.Fatal(err)
	}
	if got := ResolveActionJudge(Claude); got == selected || NewActionJudge(got, nil) == nil {
		t.Fatalf("an endpoint change did not invalidate the old selection: %+v", got)
	}

	t.Run("no managed override", func(t *testing.T) {
		t.Setenv(devconfig.EnvManagedConfig, "")
		assertDefaultJev(t)
	})
	t.Run("release build", func(t *testing.T) {
		channel := devconfig.BuildChannel
		devconfig.BuildChannel = devconfig.ReleaseChannel
		t.Cleanup(func() { devconfig.BuildChannel = channel })
		for _, raw := range []json.RawMessage{cfg.ActionJudge, json.RawMessage(`false`)} {
			releaseConfig := cfg
			releaseConfig.ActionJudge = raw
			if err := SaveInference(releaseConfig); err != nil {
				t.Fatal(err)
			}
			assertDefaultJev(t)
		}
		if err := SaveInference(cfg); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("default and real homes", func(t *testing.T) {
		accountHome := filepath.Join(root, "account")
		t.Setenv("HOME", accountHome)
		t.Setenv("USERPROFILE", accountHome)
		t.Setenv(devconfig.EnvHome, "")
		if err := SaveInference(cfg); err != nil {
			t.Fatal(err)
		}
		assertDefaultJev(t)
		t.Setenv(devconfig.EnvHome, filepath.Join(accountHome, ".openbox"))
		assertDefaultJev(t)
	})
	t.Run("legacy coding agent selection still evaluates with Jev", func(t *testing.T) {
		switched := cfg
		switched.ActionJudge = json.RawMessage(`{"adapter":"coding-agent"}`)
		if err := SaveInference(switched); err != nil {
			t.Fatal(err)
		}
		assertDefaultJev(t)
	})
	for _, raw := range []string{`{"adapter":"other"}`, `{"adapter":"jev-style","endpoint":"http://remote.example:80/v1/score"}`, `false`} {
		cfg.ActionJudge = json.RawMessage(raw)
		if err := SaveInference(cfg); err != nil {
			t.Fatal(err)
		}
		if s := ResolveActionJudge(Claude); NewActionJudge(s, nil) != nil || s.Checker.Reason == "" {
			t.Fatalf("invalid settings selected a judge: %+v", s)
		}
		if got := ResolveChecker(t.Context(), Claude); got != cfg.Agents[Claude] {
			t.Fatalf("invalid action judge settings changed the normal checker: %+v", got)
		}
	}
}

func assertDefaultJev(t *testing.T) {
	t.Helper()
	if s := ResolveActionJudge(Claude); s.Adapter != jevStyleJudge || s.Checker.Model != jevStyleModel || s.endpoint != "" {
		t.Fatalf("expected the protected Jev default: %+v", s)
	}
}
