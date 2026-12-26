//go:build darwin

package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devinit"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// No test deletes from the real Keychain; the removal is counted instead.
var sealGenerationsRemoved int

func init() {
	removeSealGenerations = func() error { sealGenerationsRemoved++; return nil }
	// No test lists the real Keychain either.
	listSealGenerations = func() ([]string, error) { return nil, nil }
}

// The uninstall's Keychain clean-up removes the generations items with the
// approval key's items, in the administrator step that removes the pin (by the
// engine, while it is installed).
func TestUninstallRemovesTheSealGenerationsItem(t *testing.T) {
	withKeyStore(t)
	removePinForTest(t)
	writePin(t, testPlan())
	before := sealGenerationsRemoved
	op := activation.AdminOp{Kind: activation.AdminOpRemoveApprovalPin}
	if status, detail, err := applyApprovalOp(op, testPlan()); err != nil || status != "applied" {
		t.Fatalf("removal = %s %s %v", status, detail, err)
	}
	if sealGenerationsRemoved != before+1 {
		t.Fatal("the settings seal generations item was not removed with the approval key")
	}
	if ok, detail := approvalOpConfirmed(op); !ok {
		t.Fatalf("removal not confirmed: %s", detail)
	}
}

// A new approval key (a replaced engine's re-key) leaves the generations items
// signed by a key that is gone and, on the real Keychain, readable only by the
// engine that made them. The re-key's prune removes them; the store then reads
// with no error and no epoch, the lowering confirmed under the old key stops
// verifying, the next advance makes a fresh epoch, and a new confirmed lowering
// works. Where the removal is refused and the items stay, unreadable, the
// store behaves the same: they supply nothing and are in nobody's way.
func TestARekeyStartsTheSealGenerationsAfresh(t *testing.T) {
	for _, removed := range []bool{true, false} {
		name := "items removed"
		if !removed {
			name = "removal refused, items left unreadable"
		}
		t.Run(name, func(t *testing.T) {
			t.Cleanup(approvalsigtest.Use())
			approvalsigtest.Confirmed(t, false)
			kc := newMemKeychain()
			t.Cleanup(weakening.SetStore(keychainGenerations{kc: kc}))
			scope, key := "/h/settings.json", "checks.x"
			lower := weakening.Item{Scope: scope, Key: key, New: "off", Lowers: true}
			verifies := func(seal string) bool {
				var v weakening.View
				return v.Check(scope, key, "off", seal) == nil
			}
			seals, err := weakening.NewPlan([]weakening.Item{lower}).Execute("")
			if err != nil {
				t.Fatal(err)
			}
			old := seals[scope][key]
			before, err := weakening.ReadScope(scope)
			if err != nil || before.Epoch == "" || !verifies(old) {
				t.Fatalf("setup: epoch %q, %v, verifies %v", before.Epoch, err, verifies(old))
			}

			// The re-key: a new key signs from now on, and prune removes the
			// generations (or is refused, and they stay where the new engine
			// cannot read them).
			newKey := otherKey(t)
			t.Cleanup(approvalsig.SetSigner(approvalsig.NewEd25519(
				func() (ed25519.PrivateKey, error) { return newKey, nil },
				func() (ed25519.PublicKey, error) { return newKey.Public().(ed25519.PublicKey), nil })))
			if removed {
				if err := removeGenerations(kc); err != nil {
					t.Fatal(err)
				}
				if kc.count() != 0 {
					t.Fatalf("%d generations items left after the removal", kc.count())
				}
			} else {
				accounts, _ := kc.list()
				kc.mu.Lock()
				kc.unreadable = map[string]bool{}
				for _, a := range accounts {
					kc.unreadable[a] = true
				}
				kc.mu.Unlock()
			}

			g, err := weakening.ReadScope(scope)
			if err != nil || g.Epoch != "" || len(g.Gens) != 0 {
				t.Fatalf("after the re-key: %+v, %v; want a scope with no epoch and no error", g, err)
			}
			if verifies(old) {
				t.Fatal("a lowering confirmed under the old key still verifies")
			}
			if err := weakening.CheckStore(); err != nil {
				t.Fatalf("the store is not readable after the re-key: %v", err)
			}
			g, err = weakening.AdvanceScope(scope, nil)
			if err != nil || g.Epoch == "" || g.Epoch == before.Epoch {
				t.Fatalf("the first advance after the re-key: epoch %q (old %q), %v", g.Epoch, before.Epoch, err)
			}
			seals, err = weakening.NewPlan([]weakening.Item{lower}).Execute("")
			if err != nil {
				t.Fatalf("a confirmed lowering after the re-key: %v", err)
			}
			if !verifies(seals[scope][key]) {
				t.Fatal("a lowering confirmed after the re-key does not verify")
			}
			if verifies(old) {
				t.Fatal("the old lowering verifies again after the new epoch")
			}
			if problems := weakening.StoreProblems(); len(problems) != 0 {
				t.Fatalf("the store reports problems after the re-key: %v", problems)
			}
		})
	}
}

// memKeychain models the Keychain calls the store makes: an add never
// replaces an item under its account, a read of an item that is gone is
// errNoKey. It is shared by every "process" of a test, as the login Keychain
// is by every process of the account. beforeAdd runs, without the model's
// lock, just before an add: a test uses it to let another process act at the
// worst moment.
type memKeychain struct {
	mu        sync.Mutex
	items     map[string][]byte
	beforeAdd func(account string)
	// unreadable accounts hold an item OpenBox cannot read (one another
	// program made, with its own access list).
	unreadable map[string]bool
}

func newMemKeychain() *memKeychain { return &memKeychain{items: map[string][]byte{}} }

func (m *memKeychain) list() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.items))
	for a := range m.items {
		out = append(out, a)
	}
	sort.Strings(out)
	return out, nil
}

func (m *memKeychain) read(account string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, ok := m.items[account]
	if !ok {
		return nil, errNoKey
	}
	if m.unreadable[account] {
		return nil, errors.New("the Keychain would ask before this program may read the item")
	}
	return append([]byte(nil), raw...), nil
}

func (m *memKeychain) add(account string, data []byte) error {
	m.mu.Lock()
	hook := m.beforeAdd
	m.mu.Unlock()
	if hook != nil {
		hook(account)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[account]; ok {
		return itemExistsError{"the Keychain already holds an item there; nothing was replaced"}
	}
	m.items[account] = append([]byte(nil), data...)
	return nil
}

func (m *memKeychain) remove(account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, account)
	return nil
}

// rename is what any process of the account can do to an item without a
// prompt: change its account. The item moves and its data does not.
func (m *memKeychain) rename(from, to string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[to] = m.items[from]
	delete(m.items, from)
}

// plantUnsigned puts an item OpenBox did not make under account.
func (m *memKeychain) plantUnsigned(account string, readable bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[account] = []byte("planted")
	if !readable {
		if m.unreadable == nil {
			m.unreadable = map[string]bool{}
		}
		m.unreadable[account] = true
	}
}

func (m *memKeychain) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

func (m *memKeychain) setHook(f func(account string)) {
	m.mu.Lock()
	m.beforeAdd = f
	m.mu.Unlock()
}

func genOfKey(t *testing.T, s keychainGenerations, scope, key string) uint64 {
	t.Helper()
	g, err := s.ReadScope(scope)
	if err != nil {
		t.Fatal(err)
	}
	return g.Gens[key]
}

// epochOf is the epoch of scope as the store holds it.
func epochOf(t *testing.T, s keychainGenerations, scope string) string {
	t.Helper()
	g, err := s.ReadScope(scope)
	if err != nil || g.Epoch == "" {
		t.Fatalf("no epoch for %s (%v)", scope, err)
	}
	return g.Epoch
}

// Items count only signed by this machine's approval key and under the
// account they name: one the agent plants, edits or moves is not read as a
// generation.
func TestKeychainGenerationsVerifyTheirSignature(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	kc := newMemKeychain()
	s := keychainGenerations{kc: kc}
	scope := "/h/settings.json"
	if _, err := s.Advance(scope, []string{"checks.x"}); err != nil {
		t.Fatal(err)
	}
	epoch := epochOf(t, s, scope)
	if got := genOfKey(t, s, scope, "checks.x"); got != 1 {
		t.Fatalf("setup: generation %d", got)
	}

	// An unsigned item under the account of generation 5, and the real item
	// moved to the account of generation 9.
	kc.plantUnsigned(genAccount(scope, epoch, "checks.x", 5), true)
	var real []byte
	var realAccount string
	for a, raw := range kc.items {
		if strings.HasPrefix(a, "g.") && a != genAccount(scope, epoch, "checks.x", 5) {
			real, realAccount = raw, a
		}
	}
	kc.items[genAccount(scope, epoch, "checks.x", 9)] = real
	if got := genOfKey(t, s, scope, "checks.x"); got != 1 {
		t.Fatalf("a planted or moved item counted: generation %d", got)
	}
	_ = realAccount
	doc, err := s.Read()
	if err != nil || doc[scope].Gens["checks.x"] != 1 {
		t.Fatalf("whole read = %v %v", doc, err)
	}
}

// An item the agent plants under the account the next generation of a key
// would take (which takes knowing the epoch, in no file or name) makes the
// advance of that key fail, and the doctor's probe name it, with the exact
// account; nothing else: another key still advances and the planted item
// supplies nothing. The message never sends the developer to a command that
// removes by service name.
func TestAPlantedNextItemRefusesAnAdvanceAndIsNamed(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	for _, readable := range []bool{true, false} {
		t.Run(fmt.Sprintf("readable=%v", readable), func(t *testing.T) {
			kc := newMemKeychain()
			s := keychainGenerations{kc: kc}
			scope := "/h/settings.json"
			if _, err := s.Advance(scope, []string{"checks.x", "checks.y"}); err != nil {
				t.Fatal(err)
			}
			epoch := epochOf(t, s, scope)
			blocker := genAccount(scope, epoch, "checks.x", 2)
			kc.plantUnsigned(blocker, readable)
			// An unrelated planted item, in another scope, is in nobody's way.
			kc.plantUnsigned(genPrefix("/other/settings.json")+"junk", false)

			_, err := s.Advance(scope, []string{"checks.x"})
			if err == nil || !strings.Contains(err.Error(), blocker) {
				t.Fatalf("an advance onto a planted item = %v, want a refusal naming %s", err, blocker)
			}
			for _, bad := range []string{"delete-generic-password", "security delete", "-s " + sealGenItem.service} {
				if strings.Contains(err.Error(), bad) {
					t.Fatalf("the message suggests %q, which can remove OpenBox's own items:\n%v", bad, err)
				}
			}
			if got := genOfKey(t, s, scope, "checks.x"); got != 1 {
				t.Fatalf("the failed advance moved the key to %d", got)
			}
			probe := s.Probe()
			if len(probe) != 1 || !strings.Contains(probe[0], blocker) {
				t.Fatalf("probe = %q, want exactly the blocked key, naming %s", probe, blocker)
			}
			if _, err := s.Advance(scope, []string{"checks.y"}); err != nil {
				t.Fatalf("another key could not advance: %v", err)
			}
			if got := genOfKey(t, s, scope, "checks.y"); got != 2 {
				t.Fatalf("checks.y = %d, want 2", got)
			}
		})
	}
}

// An item no one can read in a scope's own name range does not fail the read of
// that scope or of the whole store: it is set aside, since OpenBox can read what
// is its own.
func TestAnUnreadableForeignItemDoesNotMakeTheStoreUnreadable(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	kc := newMemKeychain()
	s := keychainGenerations{kc: kc}
	scope := "/h/settings.json"
	if _, err := s.Advance(scope, []string{"checks.x"}); err != nil {
		t.Fatal(err)
	}
	kc.plantUnsigned(genPrefix(scope)+"planted", false)
	kc.plantUnsigned("g.somewhere.else", false)
	if got := genOfKey(t, s, scope, "checks.x"); got != 1 {
		t.Fatalf("generation %d", got)
	}
	if _, err := s.Read(); err != nil {
		t.Fatalf("a planted unreadable item made the whole store unreadable: %v", err)
	}
	if p := s.Probe(); len(p) != 0 {
		t.Fatalf("an item in nobody's way was reported: %q", p)
	}
}

// The reissue route: hiding the newest item of a key (renaming its account)
// makes the store hand the same generation number out again. Each generation
// carries a nonce that the seal made for it binds, so a seal of the earlier
// confirmed lowering does not verify against the reissued number, through the
// real plan and view.
func TestAReissuedGenerationNumberDoesNotVerifyAnEarlierSeal(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	approvalsigtest.Confirmed(t, false)
	kc := newMemKeychain()
	t.Cleanup(weakening.SetStore(keychainGenerations{kc: kc}))
	scope, key := "/h/settings.json", "checks.x"

	lower := weakening.Item{Scope: scope, Key: key, New: "off", Lowers: true}
	seals, err := weakening.NewPlan([]weakening.Item{lower}).Execute("")
	if err != nil {
		t.Fatal(err)
	}
	old := seals[scope][key]
	verifies := func() bool {
		var v weakening.View
		return v.Check(scope, key, "off", old) == nil
	}
	if !verifies() {
		t.Fatal("setup: the confirmed lowering does not verify")
	}

	// The developer raises it: the earlier seal stops verifying.
	raise := weakening.Item{Scope: scope, Key: key, Old: "off", OldSeal: old, New: "enforce"}
	if _, err := weakening.NewPlan([]weakening.Item{raise}).Execute(""); err != nil {
		t.Fatal(err)
	}
	if verifies() {
		t.Fatal("the earlier lowering still verifies after the raise")
	}

	// The agent hides the newest item of the key.
	s := keychainGenerations{kc: kc}
	g, _ := s.ReadScope(scope)
	hidden := genAccount(scope, g.Epoch, key, g.Gens[key])
	kc.rename(hidden, "somewhere-else")
	if verifies() {
		t.Fatal("hiding the newest item made the earlier lowering verify")
	}
	// The next write of the key reissues the number the earlier seal was made
	// for; its nonce is another one.
	if _, err := weakening.NewPlan([]weakening.Item{{Scope: scope, Key: key, Old: "enforce", New: "monitor"}}).Execute(""); err != nil {
		t.Fatal(err)
	}
	g2, _ := s.ReadScope(scope)
	if g2.Gens[key] != 1 {
		t.Fatalf("setup: the number was not reissued (generation %d)", g2.Gens[key])
	}
	if verifies() {
		t.Fatal("a reissued generation number verified an earlier seal")
	}
}

// An epoch's items are under names made from the epoch: when the epoch item
// is hidden and a new epoch made, the old epoch's items sit under other names,
// never block the new epoch's advances, and are removed.
func TestANewEpochDoesNotMeetTheOldEpochsItems(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	kc := newMemKeychain()
	s := keychainGenerations{kc: kc}
	scope := "/h/settings.json"
	for range 3 {
		if _, err := s.Advance(scope, []string{"checks.x", "checks.y"}); err != nil {
			t.Fatal(err)
		}
	}
	old := epochOf(t, s, scope)
	kc.rename(epochAccount(scope, old), "hidden-epoch")
	if g, _ := s.ReadScope(scope); g.Epoch != "" {
		t.Fatalf("with the epoch item hidden the scope still has epoch %q", g.Epoch)
	}
	for _, key := range []string{"checks.x", "checks.y"} {
		if _, err := s.Advance(scope, []string{key}); err != nil {
			t.Fatalf("an old epoch's item blocked the new epoch: %v", err)
		}
	}
	g, _ := s.ReadScope(scope)
	if g.Epoch == "" || g.Epoch == old {
		t.Fatalf("no new epoch was made (%q)", g.Epoch)
	}
	if g.Gens["checks.x"] != 1 || g.Gens["checks.y"] != 1 {
		t.Fatalf("generations under the new epoch = %v, want 1 each", g.Gens)
	}
	for account := range kc.items {
		if strings.HasPrefix(account, genPrefix(scope)) {
			raw := kc.items[account]
			rec, err := decodeGenRecord(account, raw)
			if err == nil && rec.Epoch == old {
				t.Fatalf("an item of the dead epoch was left: %s", account)
			}
		}
	}
}

// Account names are not guessable from what a process that can only list
// accounts sees: the same key and generation in two epochs have unrelated
// names, and no account contains the key, the generation or the epoch.
func TestGenerationAccountsAreNotGuessable(t *testing.T) {
	scope := "/h/settings.json"
	a, b := genAccount(scope, "epoch-a", "checks.x", 2), genAccount(scope, "epoch-b", "checks.x", 2)
	if a == b || genAccount(scope, "epoch-a", "checks.x", 3) == a {
		t.Fatal("accounts collide")
	}
	for _, name := range []string{a, b, epochAccount(scope, "epoch-a")} {
		for _, leak := range []string{"checks.x", "epoch-a", "epoch-b", scope} {
			if strings.Contains(name, leak) {
				t.Fatalf("account %s contains %q", name, leak)
			}
		}
	}
}

// Route (a), the reviewer's: a process, with another OPENBOX_HOME and so no
// shared lock, advances a key from a state it read before another process
// moved the same scope on (the stale whole-document write that rolled a lift
// back). No write replaces anything, so what the first process reached stays.
func TestAStaleAdvanceCannotRollAnotherProcessBack(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	kc := newMemKeychain()
	scope := "/h/settings.json"
	a, b := keychainGenerations{kc: kc}, keychainGenerations{kc: kc}
	if _, err := a.Advance(scope, []string{"checks.x", "checks.y"}); err != nil {
		t.Fatal(err)
	}
	// While b is about to add its step on checks.y, a moves both keys on twice:
	// b's view of the state is stale.
	var fired atomic.Bool
	kc.setHook(func(account string) {
		if !strings.HasPrefix(account, "g.") || !fired.CompareAndSwap(false, true) {
			return
		}
		for range 2 {
			if _, err := a.Advance(scope, []string{"checks.x", "checks.y"}); err != nil {
				t.Error(err)
			}
		}
	})
	doc, err := b.Advance(scope, []string{"checks.y"})
	kc.setHook(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := genOfKey(t, a, scope, "checks.x"); got != 3 {
		t.Fatalf("checks.x = %d, want the 3 that a reached", got)
	}
	y := genOfKey(t, a, scope, "checks.y")
	if y < 3 {
		t.Fatalf("checks.y = %d: a stale advance rolled the key back below 3", y)
	}
	if doc[scope].Gens["checks.y"] != y {
		t.Fatalf("the advance reported %d for a key that stands at %d", doc[scope].Gens["checks.y"], y)
	}
}

// Routes (b) and (c): the store takes no lock in the OpenBox home, so
// deleting, chmod-ing or holding the file a lock would live in changes
// nothing: advances neither fail nor split, and the store writes nothing to
// the home.
func TestAdvancesDoNotDependOnAnyFileInTheHome(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	lock := filepath.Join(home, weakening.FileName+".lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held := flock.New(lock)
	if ok, err := held.TryLock(); err != nil || !ok {
		t.Fatalf("setup: the lock was not taken: %v", err)
	}
	if err := os.Chmod(lock, 0o000); err != nil {
		t.Fatal(err)
	}

	kc := newMemKeychain()
	s := keychainGenerations{kc: kc}
	scope := "/h/settings.json"
	for i := range 5 {
		if _, err := s.Advance(scope, []string{"checks.x"}); err != nil {
			t.Fatalf("advance %d with the lock file held and unreadable: %v", i, err)
		}
	}
	_ = held.Unlock()
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := s.Advance(scope, []string{"checks.x"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := genOfKey(t, s, scope, "checks.x"); got != 10 {
		t.Fatalf("generation %d after ten advances", got)
	}
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		t.Fatalf("the Keychain store left %s in the home", e.Name())
	}
}

// Advancing different keys from many processes at once loses no step, and
// advancing one key from many never lowers it. No wall-clock deadline: the
// writers run to completion.
func TestConcurrentKeychainAdvancesLoseNoStepAndNeverLower(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	kc := newMemKeychain()
	scope := "/h/settings.json"
	const writers, steps = 6, 12
	seed := keychainGenerations{kc: kc}
	if _, err := seed.Advance(scope, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2*writers*steps)
	for w := range writers {
		wg.Add(2)
		go func() { // each writer owns a key
			defer wg.Done()
			s := keychainGenerations{kc: kc}
			for range steps {
				if _, err := s.Advance(scope, []string{fmt.Sprintf("own%d", w)}); err != nil {
					errs <- err
				}
			}
		}()
		go func() { // and all of them move one shared key
			defer wg.Done()
			s := keychainGenerations{kc: kc}
			for range steps {
				if _, err := s.Advance(scope, []string{"shared"}); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for w := range writers {
		if got := genOfKey(t, seed, scope, fmt.Sprintf("own%d", w)); got != steps {
			t.Errorf("own%d is at %d after %d steps: a step was lost", w, got, steps)
		}
	}
	if got := genOfKey(t, seed, scope, "shared"); got < steps || got > writers*steps {
		t.Errorf("the shared key is at %d, want between %d and %d", got, steps, writers*steps)
	}
	// Only the highest generation of each key is kept.
	if n, max := kc.count(), 1+writers+1; n > max {
		t.Errorf("%d items are left, want at most %d: older generations were not removed", n, max)
	}
}

// The earned demotion, end to end over the Keychain model: the replay of an
// earlier earned.json after the lift does not lower the check, and a settings
// raise that moves its own key while the lift is made is not rolled back by it.
func TestAReplayedEarnedFileAfterALiftDoesNotLowerTheCheckOverTheKeychainModel(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	kc := newMemKeychain()
	t.Cleanup(weakening.SetStore(keychainGenerations{kc: kc}))
	dir := t.TempDir()
	day0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	base := func(string) string { return "enforce" }
	for i := range 12 {
		if _, err := earned.Interrupted(dir, "uploads", fmt.Sprintf("a-%d", i), day0, day0, base); err != nil {
			t.Fatal(err)
		}
	}
	approvalsigtest.Confirmed(t, false)
	for i := range 6 {
		if _, err := earned.Mark(dir, "uploads", fmt.Sprintf("a-%d", i), day0, day0, base); err != nil {
			t.Fatal(err)
		}
	}
	if s, _ := earned.Load(dir); !s.DemotionHolds("uploads", day0) {
		t.Fatal("setup: the confirmed demotion does not hold")
	}
	during, err := os.ReadFile(filepath.Join(dir, earned.FileName))
	if err != nil {
		t.Fatal(err)
	}

	// A settings raise on its own key, in the same store, as the lift is made.
	later := day0.Add(10 * 24 * time.Hour)
	var fired atomic.Bool
	kc.setHook(func(string) {
		if !fired.CompareAndSwap(false, true) {
			return
		}
		if _, err := (keychainGenerations{kc: kc}).Advance("/h/settings.json", []string{"checks.uploads"}); err != nil {
			t.Error(err)
		}
	})
	for i := range 30 {
		if _, err := earned.Interrupted(dir, "uploads", fmt.Sprintf("i-%d", i), later, later, base); err != nil {
			t.Fatal(err)
		}
	}
	kc.setHook(nil)
	if s, _ := earned.Load(dir); s.DemotionHolds("uploads", later) {
		t.Fatal("setup: the demotion was not lifted")
	}
	if err := os.WriteFile(filepath.Join(dir, earned.FileName), during, 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := earned.Load(dir)
	if s.DemotionHolds("uploads", later) || s.Kind("uploads", "enforce", later) != "" {
		t.Fatal("an earlier earned.json written back lowered the check after the lift")
	}
	if g, _ := (keychainGenerations{kc: kc}).ReadScope("/h/settings.json"); g.Gens["checks.uploads"] != 1 {
		t.Fatalf("the settings key was rolled back: %d", g.Gens["checks.uploads"])
	}
}

// The doctor names an item that is in the way of one key's next generation, with
// its exact account and where to remove it, and does not call the whole store
// unusable for it or for items that are in nobody's way.
func TestDoctorNamesAPlantedNextItemWithoutCallingTheStoreUnusable(t *testing.T) {
	_ = safetySettingsHome(t)
	t.Cleanup(approvalsigtest.Use())
	kc := newMemKeychain()
	s := keychainGenerations{kc: kc}
	scope := "/h/settings.json"
	if _, err := s.Advance(scope, []string{"checks.x"}); err != nil {
		t.Fatal(err)
	}
	blocker := genAccount(scope, epochOf(t, s, scope), "checks.x", 2)
	kc.plantUnsigned(blocker, false)
	kc.plantUnsigned(genPrefix("/other/settings.json")+"junk", false)
	t.Cleanup(weakening.SetStore(s))

	a, out, _ := testApp(nil)
	a.reportLoosening()
	got := strings.Join(strings.Fields(out.String()), " ")
	if !strings.Contains(got, "BLOCKED") || !strings.Contains(got, blocker) || !strings.Contains(got, "Keychain Access") {
		t.Fatalf("doctor does not name the blocked key and its account:\n%s", got)
	}
	if strings.Contains(got, "UNUSABLE") || strings.Contains(got, "genPrefix") || strings.Count(got, "BLOCKED") != 1 {
		t.Fatalf("doctor reports more than the one blocked key:\n%s", got)
	}
}

func TestKeychainEnrollment(t *testing.T) {
	exerciseEnrollment(t, keychainGenerations{kc: newMemKeychain()})
}

func TestEnrollmentBeforeBrowserLogin(t *testing.T) {
	for _, tc := range []struct {
		name    string
		admin   elevation
		consent error
		want    int
	}{
		{"admin refused", elevationDeclined, nil, 0},
		{"deployment refused", elevationApplied, errNotConfirmed, 0},
		{"approved", elevationApplied, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateStandaloneHome(t)
			if tc.admin != elevationApplied {
				withElevation(t, tc.admin)
			}
			t.Cleanup(approvalsig.SetSigner(platformApprovalSigner()))
			t.Cleanup(weakening.SetStore(keychainGenerations{kc: newMemKeychain()}))
			old := devconfig.RequireEnrollment
			devconfig.RequireEnrollment = true
			t.Cleanup(func() { devconfig.RequireEnrollment = old })
			prompts := fakeConfirm(t, tc.consent)
			a, _, stderr := standaloneTestApp(t)
			lf := installLoginFakes(a)
			scriptedAuth(t, a, "https://api.example", "https://core.example/path", "alpha")
			code := a.run([]string{"auth"})
			if len(lf.logins) != tc.want || (code == exitOK) != (tc.want == 1) {
				t.Fatalf("login calls %d, exit %d: %s", len(lf.logins), code, stderr)
			}
			if tc.want == 1 {
				if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "https://core.example/path") || !strings.Contains((*prompts)[0], "https://api.example") {
					t.Fatal("missing destination consent")
				}
				if _, token, err := devconfig.LoginFor("https://api.example", "alpha"); err != nil || token == "" {
					t.Fatal("saved login unverified", err)
				}
				lf.login = func() (*devicelogin.Result, error) { return nil, errors.New("cancelled") }
				scriptedAuth(t, a, "https://changed.example", "https://changed.example", "beta")
				if a.run([]string{"auth"}) == exitOK {
					t.Fatal("cancelled change succeeded")
				}
				if _, token, err := devconfig.LoginFor("https://api.example", "alpha"); err != nil || token == "" {
					t.Fatal("cancelled change displaced working enrollment", err)
				}
				if _, _, _, code := a.requireStoredLogin(t.Context(), "https://changed.example"); code == exitOK || len(lf.refreshes) != 0 {
					t.Fatal("refresh reached unapproved backend")
				}
				if _, _, _, code := a.requireStoredLogin(t.Context(), "https://api.example"); code != exitOK || len(lf.refreshes) != 1 {
					t.Fatal("approved refresh failed", stderr.String())
				}
				if _, token, err := devconfig.LoginFor("https://api.example", "alpha"); err != nil || token != testRefresh2 {
					t.Fatal("rotation lost the approved deployment", err)
				}

			}
		})
	}
}

func TestEnrollmentUpgradeAndOfflineReuse(t *testing.T) {
	isolateStandaloneHome(t)
	t.Cleanup(approvalsig.SetSigner(platformApprovalSigner()))
	t.Cleanup(weakening.SetStore(keychainGenerations{kc: newMemKeychain()}))
	old := devconfig.RequireEnrollment
	devconfig.RequireEnrollment = true
	t.Cleanup(func() { devconfig.RequireEnrollment = old })
	fakeConfirm(t, nil)
	a, _, stderr := testApp(nil)
	installLoginFakes(a)
	scriptedAuth(t, a, "https://api.example", "https://core.example/path", "alpha")
	if a.run([]string{"auth"}) != exitOK {
		t.Fatal(stderr.String())
	}
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		t.Run(tool, func(t *testing.T) {
			seedCredentials(t, tool)
			if _, err := devconfig.ResolveCredentialsFor(tool); err == nil {
				t.Fatal("unverified credentials used")
			}
			withMuseRunner(t, museVersion("1.4.0"))
			reg := &fakeReg{reg: &backend.Registration{AgentID: testAgentIDFor(t, tool), AgentName: "dev", APIKey: mintedKeyPrefix + "test", Identity: backend.WorkloadIdentityInfo{Method: devconfig.IdentityMethodKeycloakWorkload}}}
			b, _, out := testApp(nil)
			b.newRegistrar = func(url, _, _ string) devinit.Registrar {
				if url != "https://api.example" {
					t.Fatal("registration moved")
				}
				return reg
			}
			b.newPrompt = declineAdopt(t)
			if b.run([]string{"init", "--provider", tool}) != exitOK || reg.create != 1 {
				t.Fatal("fresh registration failed", out.String())
			}
			c, err := devconfig.ResolveCredentialsFor(tool)
			if err != nil || c.BaseURL != "https://core.example/path" {
				t.Fatal("registration was not verified", err)
			}
			b.newRefresh = panicRefresh
			b.newPrompt = panicPrompt(t)
			if b.run([]string{"init", "--provider", tool}) != exitOK || reg.create != 1 {
				t.Fatal("verified reuse failed", out.String())
			}
		})
	}
}
