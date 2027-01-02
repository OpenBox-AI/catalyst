package sealvfs

import (
	"errors"
	"fmt"
	"net/url"
)

// Key returns the key this process keeps the local store under. It is nil in
// a build that keeps the store plain, and returns ErrNoKey on a machine where
// no key has been set up yet.
var Key func() ([]byte, error)

// KeepPlain leaves a plain store plain and makes a new one plain, also where
// this process has a key. An encrypted store still opens and stays encrypted.
var KeepPlain bool

// ErrNoKey is a machine that has no key for the local store yet.
var ErrNoKey = errors.New("sealvfs: no key has been set up for the local store")

// CurrentKey is the key of this process, or ErrNoKey.
func CurrentKey() ([]byte, error) {
	if Key == nil {
		return nil, ErrNoKey
	}
	return Key()
}

// FileURI starts the SQLite URI of the database at path, for a caller to add
// its own parameters to: it ends in "?" or "&". A plain database opens as it
// always has. A sealed one, and one yet to be created where this process has
// a key and encrypts new stores, opens through the encrypting VFS.
func FileURI(path string) (string, error) {
	base := "file:" + url.PathEscape(path) + "?"
	state, err := StateOf(path)
	if err != nil {
		return "", err
	}
	if state == Plain || state == Absent && KeepPlain {
		return base, nil
	}
	key, err := CurrentKey()
	if errors.Is(err, ErrNoKey) {
		if state == Absent {
			return base, nil
		}
		return "", fmt.Errorf("the local store is encrypted and this program has no key for it: %w", err)
	}
	if err != nil {
		return "", err
	}
	name, err := Name(key)
	if err != nil {
		return "", err
	}
	return base + "vfs=" + name + "&", nil
}
