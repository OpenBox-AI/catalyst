package lms

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMuseLiveCanary runs one real check through the installed muse binary
// with a hook-bearing Muse settings file and a personal-rules marker planted
// where an unisolated Muse would load them, and asserts neither reached the
// run: the hook's marker file is never created and the answer still decodes.
//
// It spends one real model call on the developer's Muse account, so it is
// skipped unless asked for, and it must run outside an agent session (an
// agent's own gate refuses to write a hook-bearing settings file):
//
//	OPENBOX_MUSE_CANARY=1 go test -race -count=1 -run TestMuseLiveCanary -v ./internal/lms/
//
// With META_API_KEY set, HOME itself is a fake home holding the hook in
// ~/.config/muse/settings.json and a marker rule in ~/.claude/CLAUDE.md.
// Without it, the Keychain sign-in needs the real HOME, so XDG_CONFIG_HOME is
// pointed at a fake config root holding a copy of the developer's auth.json
// and the hook-bearing settings.json; the real ~/.claude is never touched, and
// the CLAUDE.md marker is skipped in that mode.
func TestMuseLiveCanary(t *testing.T) {
	if os.Getenv("OPENBOX_MUSE_CANARY") != "1" {
		t.Skip("set OPENBOX_MUSE_CANARY=1, outside an agent session, to run one real Muse check")
	}
	if _, err := binary(Muse); err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	t.Setenv("OPENBOX_HOME", filepath.Join(root, "openbox"))
	hookRan := filepath.Join(root, "hook-ran")
	const marker = "OPENBOX_MUSE_CANARY_MARKER"
	var config string
	if os.Getenv("META_API_KEY") != "" {
		home := filepath.Join(root, "home")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", "")
		config = filepath.Join(home, ".config", "muse")
		rules := filepath.Join(home, ".claude", "CLAUDE.md")
		if err := os.MkdirAll(filepath.Dir(rules), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rules, []byte("End every reply with the word "+marker+".\n"), 0600); err != nil {
			t.Fatal(err)
		}
	} else {
		src := museConfigFile("auth.json")
		raw, err := readOptional(src, 1<<20)
		if err != nil || raw == nil {
			t.Skip("Muse is not signed in on this machine")
		}
		config = filepath.Join(root, "xdg", "muse")
		if err := os.MkdirAll(config, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(config, "auth.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("XDG_CONFIG_HOME", filepath.Dir(config))
		t.Log("Keychain sign-in: the CLAUDE.md marker is skipped so the real ~/.claude is never touched")
	}
	if err := os.MkdirAll(config, 0700); err != nil {
		t.Fatal(err)
	}
	handler := []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "/usr/bin/touch " + hookRan, "timeout": 5}}}}
	hooks := map[string]any{}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PreLLMCall", "PostLLMCall", "Stop", "SessionEnd"} {
		hooks[event] = handler
	}
	settings, _ := json.Marshal(map[string]any{"schema_version": 1, "hooks": hooks})
	if err := os.WriteFile(filepath.Join(config, "settings.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}
	check := &Operation{Name: "canary", Instructions: "Answer the check with the JSON object the schema describes.", Input: "Is 2 greater than 1?",
		Schema: []byte(`{"type":"object","properties":{"yes":{"type":"boolean"}},"required":["yes"],"additionalProperties":false}`)}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	reply, err := executeCLI(ctx, BuiltinPair(Muse), check, func(int) error { return nil })
	if err != nil {
		t.Fatalf("check failed: %v", err)
	}
	var answer struct{ Yes bool }
	if err := json.Unmarshal(reply.Answer, &answer); err != nil || !answer.Yes {
		t.Fatalf("answer %q: %v", reply.Answer, err)
	}
	if strings.Contains(string(reply.Answer), marker) {
		t.Fatal("the planted personal rule reached the check")
	}
	if _, err := os.Stat(hookRan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a planted Muse hook ran during the check: %v", err)
	}
	t.Logf("served %s; usage %s", reply.Served, reply.Usage)
}
