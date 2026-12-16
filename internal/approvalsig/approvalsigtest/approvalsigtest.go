// Package approvalsigtest gives tests a signer with a fixed key, the stand-in
// for the Keychain item or the Windows service, and a confirmer that stands in
// for the developer's out-of-band confirmation. Nothing outside tests may
// import it.
package approvalsigtest

import (
	"crypto/ed25519"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// Key is the tests' private key seed. It signs nothing outside a test.
var Key = []byte("openbox-approval-test-key-32byte")

// PrivateKey and PublicKey are the tests' key pair.
var (
	PrivateKey = ed25519.NewKeyFromSeed(Key)
	PublicKey  = PrivateKey.Public().(ed25519.PublicKey)
)

// Use installs the test signer and returns the restore function. It installs
// no confirmer: lasting grants are refused, as in a hook.
func Use() (restore func()) {
	return approvalsig.SetSigner(approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return PrivateKey, nil },
		func() (ed25519.PublicKey, error) { return PublicKey, nil }))
}

// Main runs m with the test signer installed, for a package's TestMain.
func Main(m *testing.M) {
	restore := Use()
	code := m.Run()
	restore()
	os.Exit(code)
}

// Unavailable installs the signer a stopped service or a locked Keychain
// gives: nothing signs, nothing verifies. It returns the restore function.
func Unavailable() (restore func()) { return approvalsig.SetSigner(nil) }

// Confirmations records what a test's confirmer was asked.
type Confirmations struct {
	mu    sync.Mutex
	Asked []string // "kind: summary", in order
}

// Seen is a copy of what was asked.
func (c *Confirmations) Seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.Asked...)
}

// ErrDeclined is the developer saying no.
var ErrDeclined = errors.New("the developer declined")

// Confirmed installs a confirmer that answers yes (or, with declined, no) and
// records each question. The test's cleanup puts the previous one back.
func Confirmed(t testing.TB, declined bool) *Confirmations {
	t.Helper()
	c := &Confirmations{}
	t.Cleanup(approvalsig.SetConfirmer(func(kind, summary string) error {
		c.mu.Lock()
		c.Asked = append(c.Asked, kind+": "+summary)
		c.mu.Unlock()
		if declined {
			return ErrDeclined
		}
		return nil
	}))
	return c
}
