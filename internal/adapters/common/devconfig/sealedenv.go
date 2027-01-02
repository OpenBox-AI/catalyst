package devconfig

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

// A credential file's values can be encrypted, each on its own, under a key
// that only OpenBox's signed programs can reach. The file keeps its names and
// format, so its presence and its non-secret structure read as before.

// CredentialKey returns the 32-byte key credential values are encrypted with.
// nil on a system without a protected store: values stay as they are written.
var CredentialKey func() ([]byte, error)

// ErrCredentialKeyGone means the key was removed or replaced. What it
// encrypted counts as missing, and signing in again replaces it. Any other
// error of CredentialKey means the key may still be there, so nothing is
// treated as missing.
var ErrCredentialKeyGone = errors.New("the key that encrypts saved credentials is gone")

const sealedPrefix = "openbox-sealed:v1:"

func isSealed(v string) bool { return strings.HasPrefix(v, sealedPrefix) }

func anySealed(kv map[string]string) bool {
	for _, v := range kv {
		if isSealed(v) {
			return true
		}
	}
	return false
}

func credentialKey() ([]byte, error) {
	if CredentialKey == nil {
		return nil, ErrCredentialKeyGone
	}
	return CredentialKey()
}

func credentialAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// sealValue encrypts one value, bound to its name.
func sealValue(aead cipher.AEAD, name, value string) string {
	return sealedPrefix + base64.RawStdEncoding.EncodeToString(aead.Seal(nil, nil, []byte(value), []byte(name)))
}

func openValue(aead cipher.AEAD, name, sealed string) (string, error) {
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(sealed, sealedPrefix))
	if err != nil {
		return "", err
	}
	plain, err := aead.Open(nil, nil, raw, []byte(name))
	return string(plain), err
}

// openValues decrypts kv's encrypted values in place. A value the current key
// did not encrypt is dropped, as if it had never been saved.
func openValues(path string, kv map[string]string) error {
	if !anySealed(kv) {
		return nil
	}
	key, err := credentialKey()
	if err != nil && !errors.Is(err, ErrCredentialKeyGone) {
		return fmt.Errorf("read the encrypted credentials in %s: %w", path, err)
	}
	var aead cipher.AEAD
	if err == nil {
		if aead, err = credentialAEAD(key); err != nil {
			return err
		}
	}
	for name, v := range kv {
		if !isSealed(v) {
			continue
		}
		if aead != nil {
			if plain, err := openValue(aead, name, v); err == nil {
				kv[name] = plain
				continue
			}
		}
		delete(kv, name)
	}
	return nil
}

// sealValues encrypts the plaintext values of kv in place.
func sealValues(kv map[string]string) error {
	key, err := credentialKey()
	if err != nil {
		return err
	}
	aead, err := credentialAEAD(key)
	if err != nil {
		return err
	}
	for name, v := range kv {
		if v != "" && !isSealed(v) {
			kv[name] = sealValue(aead, name, v)
		}
	}
	return nil
}

// EnvFileSealed reports whether the file at path holds values, and whether
// every one of them is encrypted.
func EnvFileSealed(path string) (present, sealed bool, err error) {
	kv, err := readEnvFile(path)
	if err != nil {
		return false, false, err
	}
	sealed = true
	for _, v := range kv {
		if v == "" {
			continue
		}
		present = true
		sealed = sealed && isSealed(v)
	}
	return present, present && sealed, nil
}

// SealEnvFile encrypts the plaintext values of the file at path. The caller
// has made sure that every program that reads the file knows this format. A
// file that changes meanwhile is left for the next call.
func SealEnvFile(path string) error {
	before, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	kv, err := readEnvFile(path)
	if err != nil {
		return err
	}
	if err := sealValues(kv); err != nil {
		return err
	}
	return replaceEnvFile(path, kv, func() error {
		now, err := os.ReadFile(path)
		if err == nil && !bytes.Equal(before, now) {
			err = fmt.Errorf("%s changed while it was being encrypted", path)
		}
		return err
	})
}
