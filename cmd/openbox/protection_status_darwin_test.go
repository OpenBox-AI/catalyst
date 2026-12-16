package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

func TestPausedStatusAcrossManagedEngineUpgrade(t *testing.T) {
	home, command := pauseLifecycle(t)
	isolateManaged(t)
	fakeConfirm(t, nil)
	command("pause", exitOK)
	// The new desktop identity cannot read the prior seal generation.
	t.Cleanup(weakening.SetStore(weakening.FileStore{Path: func() (string, error) {
		return "", errors.New("generation unavailable")
	}}))
	engine := devconfig.AdminEnginePath()
	doc, err := providers.MergeManagedHooks("codex", nil, engine, "")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, devconfig.ManagedHooksFileHere("codex").Path, doc)
	verified := `{"event":"result","schema_version":1,"ok":true,"phase":"paused","resume_on_launch":false,"pending_admin":false}`
	installReply := func(reply string) {
		installedEngineForTest(t, "#!/bin/sh\n[ \"$*\" = 'protection-lifecycle status --json' ] || exit 2\nprintf '%s\\n' '"+reply+"'\n")
	}
	installReply(verified)
	if protectionSuspendsHooks(home) {
		t.Fatal("new identity unexpectedly verified the original seal")
	}
	if got := string(command("status", exitOK)); !strings.Contains(got, `"phase":"paused"`) {
		t.Fatal(got)
	}
	t.Run("retained user hook invalidates the pause", func(t *testing.T) {
		path := providers.CodexHooksPath()
		original, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		doctorWrite(t, path, `{"hooks":{"PreToolUse":[{"hooks":[{"command":"openbox hook codex PreToolUse"}]}]}}`)
		command("status", exitError)
		if err == nil {
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	})
	for _, reply := range []string{"{}", strings.Replace(verified, "paused", "active", 1), strings.Replace(verified, "false", "true", 1)} {
		installReply(reply)
		command("status", exitError)
	}
	installReply(verified)
	previous := verifyEngineCopy
	t.Cleanup(func() { verifyEngineCopy = previous })
	verifyEngineCopy = func(string) error { return errors.New("untrusted engine") }
	command("status", exitError)
}
