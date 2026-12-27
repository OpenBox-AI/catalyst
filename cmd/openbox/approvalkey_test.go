package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// memKeyStore is the key store in tests: what the Keychain items or the key
// files would hold, item by item (an account can hold several, as a
// Keychain search list can), and the binaries each item's access list
// names.
type memKeyStore struct {
	mu      sync.Mutex
	items   map[string][][]byte
	trusted map[string][]string
	adds    int
	addErr  error
}

var testKeyStore = &memKeyStore{}

func (m *memKeyStore) Add(account string, seed []byte, trusted []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.addErr != nil {
		return m.addErr
	}
	if len(m.items[account]) > 0 {
		return errors.New("an item is already there")
	}
	if m.items == nil {
		m.items, m.trusted = map[string][][]byte{}, map[string][]string{}
	}
	m.adds++
	m.items[account] = [][]byte{append([]byte(nil), seed...)}
	m.trusted[account] = append([]string(nil), trusted...)
	return nil
}

// plant puts an item under account as anything with the developer's rights
// could: next to OpenBox's own, never replacing it.
func (m *memKeyStore) plant(account string, seed []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items, m.trusted = map[string][][]byte{}, map[string][]string{}
	}
	m.items[account] = append(m.items[account], append([]byte(nil), seed...))
}

func (m *memKeyStore) Read(account string) ([][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.items[account]) == 0 {
		return nil, errNoKey
	}
	var out [][]byte
	for _, s := range m.items[account] {
		out = append(out, append([]byte(nil), s...))
	}
	return out, nil
}

func (m *memKeyStore) Exists(account string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items[account]) > 0, nil
}

func (m *memKeyStore) Accounts() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for a, seeds := range m.items {
		if len(seeds) > 0 {
			out = append(out, a)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (m *memKeyStore) Delete(account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, account)
	delete(m.trusted, account)
	return nil
}

// only is the one key the store holds, or nil.
func (m *memKeyStore) only(t *testing.T) ed25519.PublicKey {
	t.Helper()
	accounts, _ := m.Accounts()
	if len(accounts) != 1 {
		t.Fatalf("store accounts = %v, want one", accounts)
	}
	seeds, _ := m.Read(accounts[0])
	sk, err := approvalsig.KeyFromSeed(seeds[0])
	if err != nil {
		t.Fatal(err)
	}
	return sk.Public().(ed25519.PublicKey)
}

// withKeyStore gives one test its own empty key store.
func withKeyStore(t *testing.T) *memKeyStore {
	t.Helper()
	st := &memKeyStore{}
	prev := keyStoreFn
	keyStoreFn = func() secretStore { return st }
	t.Cleanup(func() { keyStoreFn = prev })
	return st
}

func testPin(t *testing.T) localPin {
	return localPin{path: filepath.Join(t.TempDir(), "approval.pub")}
}

func otherKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	sk, err := approvalsig.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return sk
}

// Provisioning always makes a fresh key in a new item: an item already in
// the store (another key under OpenBox's names, under any account) is never
// adopted, and the signer it pins signs nothing with one.
func TestProvisionNeverAdoptsAnItemInTheStore(t *testing.T) {
	st := withKeyStore(t)
	planted := otherKey(t)
	plantedPub := planted.Public().(ed25519.PublicKey)
	st.plant(keyAccount(plantedPub), planted.Seed())
	st.plant("openbox", planted.Seed())
	pin := testPin(t)
	if err := provisionLocal(st, pin); err != nil {
		t.Fatal(err)
	}
	pub, err := pin.Read()
	if err != nil {
		t.Fatal(err)
	}
	if pub.Equal(plantedPub) {
		t.Fatal("the planted key was adopted")
	}
	if accounts, _ := st.Accounts(); !slices.Equal(accounts, []string{keyAccount(pub)}) {
		t.Fatalf("after provisioning, accounts = %v; the older items should be gone", accounts)
	}
	msg := []byte(approvalMessagePrefix + "m")
	sig, err := storeSigner(pin.Read).Sign(msg)
	if err != nil || approvalsig.VerifyWith(pub, msg, sig) != nil {
		t.Fatalf("the provisioned key does not sign: %v", err)
	}
}

// A key planted under the pinned key's own account, next to OpenBox's item,
// signs nothing: the signer takes only the item whose public key is the pin.
// With OpenBox's item gone, the planted one alone signs nothing either.
func TestStoreSignerSignsOnlyWithThePinnedKey(t *testing.T) {
	st := withKeyStore(t)
	pin := testPin(t)
	if err := provisionLocal(st, pin); err != nil {
		t.Fatal(err)
	}
	pub, _ := pin.Read()
	planted := otherKey(t)
	st.plant(keyAccount(pub), planted.Seed())
	msg := []byte(approvalMessagePrefix + "m")
	sig, err := storeSigner(pin.Read).Sign(msg)
	if err != nil || approvalsig.VerifyWith(pub, msg, sig) != nil {
		t.Fatalf("with a planted twin, the pinned key: %v", err)
	}
	if err := st.Delete(keyAccount(pub)); err != nil {
		t.Fatal(err)
	}
	st.plant(keyAccount(pub), planted.Seed())
	if _, err := storeSigner(pin.Read).Sign(msg); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("a planted key alone signed: %v", err)
	}
	// The checker never needs the store.
	if err := storeSigner(pin.Read).Verify(msg, sig); err != nil {
		t.Fatalf("checking with the pin alone: %v", err)
	}
}

// A normal re-run of the set-up changes nothing: the pinned key is kept.
func TestProvisionKeepsAKeyThatIsInPlace(t *testing.T) {
	st := withKeyStore(t)
	pin := testPin(t)
	if err := provisionLocal(st, pin); err != nil {
		t.Fatal(err)
	}
	first, _ := pin.Read()
	if err := provisionLocal(st, pin); err != nil {
		t.Fatal(err)
	}
	again, _ := pin.Read()
	if !first.Equal(again) || st.adds != 1 {
		t.Fatalf("a second set-up changed the key (adds %d)", st.adds)
	}
}

// A failed add leaves the old key and its pin as they were.
func TestFailedAddKeepsTheOldKeyAndPin(t *testing.T) {
	st := withKeyStore(t)
	pin := testPin(t)
	if err := provisionLocal(st, pin); err != nil {
		t.Fatal(err)
	}
	old, _ := pin.Read()
	st.addErr = errors.New("the Keychain refused")
	if _, err := provisionKey(st, nil); err == nil {
		t.Fatal("a refused add succeeded")
	}
	if now, _ := pin.Read(); !now.Equal(old) {
		t.Fatal("a failed add changed the pin")
	}
	if !st.only(t).Equal(old) {
		t.Fatal("a failed add lost the old key")
	}
}

// Every provisioning names the administrator-owned engine in the new item's
// access list, whichever agent's install runs it.
func TestProvisionNamesTheAdministratorOwnedEngine(t *testing.T) {
	st := withKeyStore(t)
	engine := writeAdminEngineForTest(t)
	if r, err := filepath.EvalSymlinks(engine); err == nil {
		engine = r
	}
	for range 2 {
		pub, err := provisionKey(st, trustedBinaries())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(st.trusted[keyAccount(pub)], engine) {
			t.Fatalf("access list = %v, want the administrator-owned engine %s", st.trusted[keyAccount(pub)], engine)
		}
	}
}

// The provisioning child's output is one public key and nothing else.
func TestProvisionOutputIsOnePublicKey(t *testing.T) {
	pub := otherKey(t).Public().(ed25519.PublicKey)
	var b bytes.Buffer
	if err := writePublicKey(&b, pub); err != nil {
		t.Fatal(err)
	}
	if got, err := readPublicKey(&b); err != nil || !got.Equal(pub) {
		t.Fatalf("round trip = %v, %v", got, err)
	}
	for _, out := range []string{"", "ed25519:AAAA\n", approvalsig.EncodePublicKey(pub) + "\n" + approvalsig.EncodePublicKey(pub) + "\n", "key_id 00\n"} {
		if _, err := readPublicKey(strings.NewReader(out)); err == nil {
			t.Errorf("output %q was read as a key", out)
		}
	}
}

// testBuildX is the link flag every binary a test builds carries: its
// approvals use key files in the test's home, never the Keychain or the
// Windows service.
const testBuildX = "-X main.approvalKeyStoreForTest=file"

// TestMain also pins the fixture binaries to the suite’s isolated machine layout.
var testBuildLdflags string

// The install sets up the approval key in the same administrator step as
// the hooks: on macOS the step pins the public key of the item the
// developer's own engine run made. A second install finds both in place and
// asks for nothing.
func TestInitSetsUpTheApprovalKeyInTheSameStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("on Windows the key is the approval service's; its install is checked by TestApprovalServiceStateMatchesOnlyTheWantedInstall and the handoff run")
	}
	prompts := countElevations(t)
	runStandaloneInit(t, "claude-code")
	// The isolated machine's own store (isolateManaged gives each test one).
	st := keyStoreFn().(*memKeyStore)
	if *prompts != 1 {
		t.Fatalf("administrator steps = %d, want one", *prompts)
	}
	pub := st.only(t)
	pinPath := devconfig.ApprovalKeyPinFor(runtime.GOOS)
	if pinPath == "" {
		pinPath = platformLocalPinPath()
	}
	raw, err := os.ReadFile(pinPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := approvalsig.ParsePublicKey(string(raw)); err != nil || !got.Equal(pub) {
		t.Fatalf("the pin = %q, %v; want the item's public key", raw, err)
	}
	initStandalone(t, "claude-code")
	if *prompts != 1 || st.adds != 1 {
		t.Fatalf("a second install asked again or made a new key: %d steps, %d adds", *prompts, st.adds)
	}
}

// A long-lived peer loads the key at start and learns then, not on its first
// answer, that the item was replaced: readiness alone reports only that an
// item exists under the pinned account.
func TestStoreSignerLoadsThePrivateKeyAtStart(t *testing.T) {
	st := withKeyStore(t)
	pin := testPin(t)
	if err := provisionLocal(st, pin); err != nil {
		t.Fatal(err)
	}
	loader, ok := storeSigner(pin.Read).(approvalsig.PrivateLoader)
	if !ok {
		t.Fatal("the store signer cannot load its private key without signing")
	}
	if err := loader.LoadPrivate(); err != nil {
		t.Fatalf("load with the provisioned key: %v", err)
	}
	pub, err := pin.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(keyAccount(pub)); err != nil {
		t.Fatal(err)
	}
	st.plant(keyAccount(pub), otherKey(t).Seed())
	replaced := storeSigner(pin.Read)
	if err := replaced.(approvalsig.Prober).Ready(); err != nil {
		t.Fatalf("readiness with an item present = %v; this test relies on it reporting ready", err)
	}
	if err := replaced.(approvalsig.PrivateLoader).LoadPrivate(); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("load with the item replaced = %v, want ErrUnavailable", err)
	}
}
