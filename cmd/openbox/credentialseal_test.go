package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

func TestCredentialsAreSealedWithTheApprovalKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	st := fileKeyStore{dir: t.TempDir()}
	pub, err := provisionKey(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	pinned := pub
	pin := func() (ed25519.PublicKey, error) {
		if pinned == nil {
			return nil, errNoPin
		}
		return pinned, nil
	}
	newProcess := func() {
		devconfig.CredentialKey = credentialKeyFrom(approvalsig.PublicKeySource(pin), func() secretStore { return st })
	}
	oldKey, oldEngine := devconfig.CredentialKey, currentEngineFn
	t.Cleanup(func() { devconfig.CredentialKey, currentEngineFn = oldKey, oldEngine })
	newProcess()

	org, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	tool, err := devconfig.EnvFilePathFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	for path, name := range map[string]string{org: devconfig.EnvLoginRefreshToken, tool: devconfig.EnvAPIKeyDirect} {
		if err := devconfig.WriteEnvFile(path, map[string]string{name: "synthetic-secret"}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(when string, want int) {
		t.Helper()
		if n, err := sealCredentials(home); err != nil || n != want {
			t.Fatalf("%s: encrypted %d files, want %d (%v)", when, n, want, err)
		}
	}

	currentEngineFn = func() bool { return false }
	expect("hooks on another version", 0)
	currentEngineFn = func() bool { return true }
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("a setup that can be undone", 0)
	dir, err := setuptransaction.Path(home, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := setuptransaction.Finish(dir, "committed"); err != nil {
		t.Fatal(err)
	}
	expect("ready", 2)
	expect("again", 0)
	if credentialStorage() != "encrypted" {
		t.Error("doctor calls them plaintext")
	}
	for _, path := range []string{org, tool} {
		if raw, _ := os.ReadFile(path); bytes.Contains(raw, []byte("synthetic-secret")) {
			t.Errorf("%s still shows the secret", filepath.Base(filepath.Dir(path)))
		}
	}

	newProcess()
	if got, err := devconfig.ReadLoginRefreshToken(); err != nil || got != "synthetic-secret" {
		t.Fatalf("another process reads %q (%v)", got, err)
	}
	// Uninstall removes the key before it ends the login.
	if err := pruneKeys(st, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := devconfig.ReadLoginRefreshToken(); got == "" {
		t.Error("the process that read the key lost it")
	}
	newProcess()
	if _, err := devconfig.CredentialKey(); !errors.Is(err, devconfig.ErrCredentialKeyGone) {
		t.Errorf("a removed key is %v", err)
	}
	pinned = nil
	if _, err := devconfig.CredentialKey(); !errors.Is(err, devconfig.ErrCredentialKeyGone) {
		t.Errorf("a removed pin is %v", err)
	}
}
