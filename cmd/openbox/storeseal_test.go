package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

func TestStoreKeyComesFromTheApprovalKey(t *testing.T) {
	st := fileKeyStore{dir: t.TempDir()}
	pub, err := provisionKey(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	pinned := pub
	pin := approvalsig.PublicKeySource(func() (ed25519.PublicKey, error) {
		if pinned == nil {
			return nil, errNoPin
		}
		return pinned, nil
	})
	store := func() secretStore { return st }

	key, err := storeKeyFrom(pin, store)()
	if err != nil || len(key) != sealvfs.KeySize {
		t.Fatalf("store key: %d bytes, %v", len(key), err)
	}
	again, err := storeKeyFrom(pin, store)()
	if err != nil || !bytes.Equal(key, again) {
		t.Fatalf("another process derived another key (%v)", err)
	}
	credential, err := credentialKeyFrom(pin, store)()
	if err != nil || bytes.Equal(key, credential) {
		t.Fatalf("the store shares the credential key (%v)", err)
	}

	pinned = nil
	if _, err := storeKeyFrom(pin, store)(); !errors.Is(err, sealvfs.ErrNoKey) {
		t.Fatalf("no approval key: %v", err)
	}
}

// The desktop app cannot open an encrypted store, so no program encrypts one.
func TestProgramsKeepThePlainStore(t *testing.T) {
	key, keep := sealvfs.Key, sealvfs.KeepPlain
	t.Cleanup(func() { sealvfs.Key, sealvfs.KeepPlain = key, keep })
	sealvfs.KeepPlain = false
	installStoreKey()
	if !sealvfs.KeepPlain {
		t.Fatal("a plain store would be encrypted, and the desktop app could not read it")
	}
}
