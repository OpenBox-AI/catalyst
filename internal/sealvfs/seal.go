// Package sealvfs keeps a SQLite database, its write-ahead log and its
// journals encrypted on disk. It registers a SQLite VFS that wraps the
// system's own: SQLite reads and writes plain pages, and every byte that
// reaches a file is AES-256-XTS ciphertext. Nothing is added to a file, so
// locking, the shared-memory index and crash recovery work as SQLite's do.
//
// A database is encrypted in sectors of 4096 bytes and a log in its frames,
// each under its own position, so one can be read or rewritten alone. Two copies of a file taken at
// different times show which sectors changed between them and nothing of
// their content. The format carries no integrity check of its own: a changed
// sector decrypts to noise, which SQLite reports as a damaged database.
package sealvfs

import (
	"crypto/aes"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"golang.org/x/crypto/xts"
)

// SectorSize is the unit a file is encrypted in. A sealed file's size is a
// whole number of sectors.
const SectorSize = 4096

// KeySize is the length of the key a caller supplies.
const KeySize = 32

const sqliteMagic = "SQLite format 3\x00"

// ErrWrongKey is a sealed database the key does not open.
var ErrWrongKey = errors.New("sealvfs: the database is encrypted with another key")

// State is how a database file is stored.
type State int

const (
	// Absent is no file, or an empty one: nothing has been written yet.
	Absent State = iota
	// Plain is an ordinary SQLite database.
	Plain
	// Sealed is anything else: a database this package encrypted.
	Sealed
)

// StateOf reports how the database at path is stored, from its first bytes.
func StateOf(path string) (State, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return Absent, nil
	}
	if err != nil {
		return Absent, err
	}
	defer f.Close()
	var h [len(sqliteMagic)]byte
	switch _, err := io.ReadFull(f, h[:]); {
	case err == io.EOF:
		return Absent, nil
	case err == io.ErrUnexpectedEOF:
		return Sealed, nil
	case err != nil:
		return Absent, err
	}
	if string(h[:]) == sqliteMagic {
		return Plain, nil
	}
	return Sealed, nil
}

// Header returns the first 100 bytes of the sealed database at path, which
// are SQLite's database header. It is ErrWrongKey when key does not open it.
func Header(path string, key []byte) ([]byte, error) {
	k, err := deriveKeys(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sector := make([]byte, SectorSize)
	if _, err := io.ReadFull(f, sector); err != nil {
		return nil, ErrWrongKey
	}
	k.ciphers[kindDatabase].Decrypt(sector, sector, 0)
	if string(sector[:len(sqliteMagic)]) != sqliteMagic {
		return nil, ErrWrongKey
	}
	return sector[:100], nil
}

// The kinds of file SQLite opens. Each is encrypted under its own key, so
// equal sectors at the same position in two kinds of file do not look equal.
const (
	kindDatabase = iota
	kindWAL
	kindJournal
	kindOther
	kinds
)

var kindInfo = [kinds]string{"openbox-store/1 database", "openbox-store/1 wal", "openbox-store/1 journal", "openbox-store/1 other"}

type keySet struct {
	id      string
	ciphers [kinds]*xts.Cipher
}

func deriveKeys(key []byte) (*keySet, error) {
	if len(key) != KeySize {
		return nil, errors.New("sealvfs: the key must be 32 bytes")
	}
	var k keySet
	id, err := hkdf.Key(sha256.New, key, nil, "openbox-store/1 name", 8)
	if err != nil {
		return nil, err
	}
	k.id = hex.EncodeToString(id)
	for i, info := range kindInfo {
		sub, err := hkdf.Key(sha256.New, key, nil, info, 64)
		if err != nil {
			return nil, err
		}
		c, err := xts.NewCipher(aes.NewCipher, sub)
		clear(sub)
		if err != nil {
			return nil, err
		}
		k.ciphers[i] = c
	}
	return &k, nil
}
