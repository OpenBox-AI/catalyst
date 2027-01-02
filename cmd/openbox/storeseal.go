package main

import (
	"errors"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

// On macOS a release build can keep the local store (history, its search index
// and the FinOps tables) encrypted on disk. It encrypts no store yet: the
// desktop app reads the store itself and cannot open an encrypted one. A store
// that a test build encrypted stays encrypted and is read with its key. Like the credential key, the
// store's key is derived from the approval key, which the Keychain gives to
// OpenBox's signed programs alone. A Mac whose approval key was replaced
// cannot read the earlier store; it is set aside and history starts again.

const storeKeyInfo = "openbox-store/1"

// storeKeyFrom derives the store's key from the pinned approval key. A
// machine with no approval key yet has no store key either.
func storeKeyFrom(pin approvalsig.PublicKeySource, store func() secretStore) func() ([]byte, error) {
	derive := derivedKeyFrom(pin, store, storeKeyInfo)
	return func() ([]byte, error) {
		key, err := derive()
		if errors.Is(err, devconfig.ErrCredentialKeyGone) {
			return nil, sealvfs.ErrNoKey
		}
		return key, err
	}
}

// installStoreKey lets this process read and write an encrypted store, where
// its system keeps the approval key from other programs. Plain and new stores
// stay plain until the desktop app can hold the key.
func installStoreKey() {
	sealvfs.Key = platformStoreKey()
	sealvfs.KeepPlain = true
}
