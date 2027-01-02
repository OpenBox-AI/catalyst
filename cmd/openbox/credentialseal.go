package main

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// On macOS a release build encrypts the saved login and each tool's API key
// and workload key (devconfig's sealedenv.go). The key is derived from the
// approval key, which is in the Keychain for OpenBox's signed programs alone,
// so there is no second item to provision, replace or remove. A replaced
// approval key already ends every enrollment, so losing these values with it
// asks for nothing more than signing in again.

const credentialKeyInfo = "openbox-credentials/1"

// credentialKeyFrom derives the credential key from the pinned approval key.
// It keeps a key it could read, so an uninstall that removes the Keychain
// item first can still end the login.
func credentialKeyFrom(pin approvalsig.PublicKeySource, store func() secretStore) func() ([]byte, error) {
	return derivedKeyFrom(pin, store, credentialKeyInfo)
}

// derivedKeyFrom derives the key named info from the pinned approval key.
func derivedKeyFrom(pin approvalsig.PublicKeySource, store func() secretStore, info string) func() ([]byte, error) {
	var mu sync.Mutex
	var key []byte
	return func() ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if key != nil {
			return key, nil
		}
		pub, err := pin()
		if errors.Is(err, errNoPin) {
			return nil, devconfig.ErrCredentialKeyGone
		}
		if err != nil {
			return nil, err
		}
		ok, err := store().Exists(keyAccount(pub))
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, devconfig.ErrCredentialKeyGone
		}
		sk, err := storedPrivateKey(store(), pub)
		if err != nil {
			return nil, err
		}
		seed := sk.Seed()
		defer clear(seed)
		key, err = hkdf.Key(sha256.New, seed, nil, info, 32)
		return key, err
	}
}

// installCredentialKey lets this process read and write encrypted
// credentials, where its system keeps the approval key from other programs.
func installCredentialKey() { devconfig.CredentialKey = platformCredentialKey() }

// credentialFiles are the organization's and every tool's credential file.
func credentialFiles() []string {
	var out []string
	if p, err := devconfig.OrgEnvFilePath(); err == nil {
		out = append(out, p)
	}
	for _, tool := range provider.Supported() {
		if p, err := devconfig.EnvFilePathFor(tool); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// plaintextCredentialFiles are the ones that hold a value in plain text.
func plaintextCredentialFiles() []string {
	var out []string
	for _, p := range credentialFiles() {
		if present, sealed, err := devconfig.EnvFileSealed(p); err == nil && present && !sealed {
			out = append(out, p)
		}
	}
	return out
}

// currentEngineFn reports whether the administrator-owned engine, which every
// hook runs, is this very version. An older one cannot read encrypted
// credentials. A seam: tests stand in.
var currentEngineFn = func() bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return false
	}
	same, err := sameEngineTree(self, devconfig.AdminEnginePath())
	return err == nil && same
}

// setupUnfinished reports a setup that can still be rolled back, which
// restores files only as it left them.
func setupUnfinished(home string) bool {
	for _, root := range []string{home, protectionRoot(home)} {
		dirs, err := os.ReadDir(setuptransaction.Root(root))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return true
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			s, err := setuptransaction.Read(filepath.Join(setuptransaction.Root(root), d.Name()))
			if err != nil || s.Status != "committed" && s.Status != "rolled_back" {
				return true
			}
		}
	}
	return false
}

// sealCredentials encrypts every credential still in plain text and returns
// how many files it changed. It waits while a setup can still be undone or
// the hooks run another version.
func sealCredentials(home string) (int, error) {
	if devconfig.CredentialKey == nil || len(plaintextCredentialFiles()) == 0 || setupUnfinished(home) || !currentEngineFn() {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), loginLockWait)
	defer cancel()
	release, err := devconfig.LockLogin(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	var errs []error
	n := 0
	for _, p := range plaintextCredentialFiles() {
		if err := devconfig.SealEnvFile(p); err != nil {
			errs = append(errs, fmt.Errorf("encrypt %s: %w", p, err))
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// sealCredentialsNow is sealCredentials at the end of a command. A failure is
// a warning: the values work as they are, and the scanner tries again.
func (a *app) sealCredentialsNow() {
	n, err := sealCredentials(a.homeDir())
	if err != nil {
		fmt.Fprintf(a.stderr, "warning: saved credentials are still plaintext: %v\n", err)
	}
	if n > 0 {
		a.row("credentials", "encrypted with a key in the macOS Keychain")
	}
}

// credentialStorage says how the saved credentials are kept.
func credentialStorage() string {
	if len(plaintextCredentialFiles()) == 0 && devconfig.CredentialKey != nil {
		return "encrypted"
	}
	return "plaintext"
}

const credentialSealInterval = 10 * time.Minute

// watchCredentials encrypts what an update or a setup left in plain text.
func watchCredentials(ctx context.Context, home string, logger *slog.Logger) {
	if devconfig.CredentialKey == nil {
		return
	}
	t := time.NewTicker(credentialSealInterval)
	defer t.Stop()
	for {
		if n, err := sealCredentials(home); err != nil {
			logger.Warn("scanner: saved credentials are still plaintext", "err", err)
		} else if n > 0 {
			logger.Info("scanner: encrypted saved credentials", "files", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
