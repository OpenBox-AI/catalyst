package store

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// keyFile is the device key's file name in the safety directory.
const keyFile = "device.key"

// keyBytes is the key length.
const keyBytes = 32

// ErrNoDevice is returned by Fingerprint before EnsureDevice has run in this
// process.
var ErrNoDevice = errors.New("store: no device key loaded; call EnsureDevice first")

// Device is the per-device HMAC key. The key never leaves the device: only
// its key_id (a sha256 prefix) and the fingerprints it keys do.
type Device struct {
	key   []byte
	keyID string
}

var current atomic.Pointer[Device]

// EnsureDevice loads <dir>/device.key, creating the directory (0700) and the
// key (32 random bytes, hex, 0600) when absent. Creation is atomic: the key is
// written to a private temporary file and hard-linked into place, so a racing
// process either wins or reads the winner's complete key. The result becomes
// this process's current key.
func EnsureDevice(dir string) (*Device, error) {
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, keyFile)
	d, err := readDevice(path)
	if errors.Is(err, fs.ErrNotExist) {
		d, err = createDevice(dir, path)
	}
	if err != nil {
		return nil, err
	}
	current.Store(d)
	return d, nil
}

func createDevice(dir, path string) (*Device, error) {
	key := make([]byte, keyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("store: generate device key: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".device.key-*")
	if err != nil {
		return nil, fmt.Errorf("store: create device key: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("store: chmod device key: %w", err)
	}
	if _, err := tmp.WriteString(hex.EncodeToString(key) + "\n"); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("store: write device key: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("store: sync device key: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("store: close device key: %w", err)
	}
	if err := os.Link(tmpName, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			// Another process won the race; its key is complete.
			return readDevice(path)
		}
		return nil, fmt.Errorf("store: install device key: %w", err)
	}
	return newDevice(key), nil
}

func readDevice(path string) (*Device, error) {
	var raw []byte
	var err error
	// A key file is complete when it exists (it is linked into place whole),
	// but a short retry covers a filesystem that reports it before the data.
	for attempt := 0; attempt < 5; attempt++ {
		raw, err = os.ReadFile(path)
		if err != nil || len(strings.TrimSpace(string(raw))) == 2*keyBytes {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("store: stat device key: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("store: %s is not a regular file", path)
	}
	if fi.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("store: chmod device key: %w", err)
		}
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != keyBytes {
		return nil, fmt.Errorf("store: %s does not hold a %d-byte hex key", path, keyBytes)
	}
	return newDevice(key), nil
}

func newDevice(key []byte) *Device {
	sum := sha256.Sum256(key)
	return &Device{key: key, keyID: hex.EncodeToString(sum[:])[:16]}
}

// NewDeviceForKey wraps a known key (tests and vectors only).
func NewDeviceForKey(key []byte) (*Device, error) {
	if len(key) != keyBytes {
		return nil, fmt.Errorf("store: key is %d bytes, want %d", len(key), keyBytes)
	}
	return newDevice(append([]byte(nil), key...)), nil
}

// Key returns a copy of the key and its id.
func (d *Device) Key() (key []byte, keyID string, err error) {
	if d == nil {
		return nil, "", ErrNoDevice
	}
	return append([]byte(nil), d.key...), d.keyID, nil
}

// KeyID is hex(sha256(key))[:16].
func (d *Device) KeyID() string {
	if d == nil {
		return ""
	}
	return d.keyID
}

// Fingerprint is hex(HMAC-SHA256(key, kind + "|" + lower(trim(match)))).
func (d *Device) Fingerprint(kind, match string) (fp, keyID string) {
	m := hmac.New(sha256.New, d.key)
	m.Write([]byte(kind + "|" + strings.ToLower(strings.TrimSpace(match))))
	return hex.EncodeToString(m.Sum(nil)), d.keyID
}

// Fingerprint keys a match with the current device key (EnsureDevice).
func Fingerprint(kind, match string) (fp, keyID string, err error) {
	d := current.Load()
	if d == nil {
		return "", "", ErrNoDevice
	}
	fp, keyID = d.Fingerprint(kind, match)
	return fp, keyID, nil
}

// resetCurrent clears the process key (tests).
func resetCurrent() { current.Store(nil) }
