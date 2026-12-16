//go:build darwin

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// On macOS the settings seal generations (package weakening) are Keychain
// items in the developer's login Keychain, beside the approval key, whose
// access list names the administrator-owned engine (and the running binary
// when it is administrator-owned too, see rootOwnedBinaries): a hook reads
// them without a prompt, and the agent's shell (`security` included) gets the
// system's prompt or a refusal for reading or removing one.
//
// The state is not one document. Each generation of each key is an item of
// its own that is only ever added, and the Keychain refuses a second item
// under one account, which is what makes two processes advancing one key take
// consecutive steps or coalesce into one, and two advancing different keys
// (a settings raise and a demotion's lift) touch different items. A key's
// generation is the highest of its items, so nothing a process writes lowers
// it, and the older items are removed once the newer one exists.
//
// What an agent running as the same account can still do, with no prompt, is
// what the Keychain lets any process of the account do: list the accounts of a
// service, rename an item's account, move an item to another service and back,
// and restore an older keychain file. Three things keep that from being more
// than a replay of what the developer once confirmed:
//   - every generation carries a random nonce that the seal made for it binds,
//     so a generation number the store hands out again (after the item that
//     held it was hidden) is another generation, and no earlier seal verifies;
//   - the account of a generation item is a hash of the scope's epoch, which
//     is only in signed item data and in seals, so the account of the next
//     generation cannot be guessed and planted ahead (an item planted under a
//     name that is guessed anyway makes that key's advance fail visibly, never
//     succeed), and an old epoch's items never sit under a new epoch's names;
//   - every item's data is signed with the approval key (a record of kind
//     settings.generations, which is not lasting) and must be under the
//     account it names, so an item the agent plants supplies nothing.
//
// What is not stopped, and is documented as the limit on this system: an agent
// that deliberately hides the newest item of a key and restores an older one
// (or restores an older keychain file) brings back an older confirmed
// lowering that a later raise had withdrawn. A hand-written lowering, one
// without the developer's confirmation, and a reissued generation are stopped.
var sealGenItem = keychainItem{
	service: "ai.openbox.settings-generations",
	label:   "OpenBox settings seal generations",
	noun:    "the settings seal generations",
	// A replaced engine is what puts this build off the items' access list,
	// and the install of one makes a new approval key and removes these items
	// (approval-key prune); the store then starts a new epoch.
	refusedFix: "If the OpenBox engine was replaced, run openbox init again: it makes a new approval key for " +
		"this build and removes these items, and the settings seals start again, so a lowering confirmed " +
		"before must be confirmed again",
}

// sealGenKind is the record kind an item's data is signed as.
const sealGenKind = "settings.generations"

// removeSealGenerations deletes the generations items when OpenBox's Keychain
// items go at uninstall, and when a new approval key replaces the old one
// (approval-key prune): signed by a key that is gone, they would never verify
// again. Tests replace it so none touches the real Keychain.
var removeSealGenerations = func() error { return removeGenerations(securityGenKeychain{}) }

// removeGenerations removes every generations item kc lists.
func removeGenerations(kc genKeychain) error {
	accounts, err := kc.list()
	if err != nil {
		return err
	}
	var errs []error
	for _, account := range accounts {
		errs = append(errs, kc.remove(account))
	}
	return errors.Join(errs...)
}

// listSealGenerations lists the accounts of the generations items, for the
// uninstall's read-back of what is left. Tests replace it.
var listSealGenerations = func() ([]string, error) { return securityGenKeychain{}.list() }

func platformSealGenerations() weakening.Store {
	if approvalKeyStoreForTest != "" {
		return nil // the test home's file (weakening's fallback)
	}
	pin, _ := readApprovalPin()
	rulechoice.SetRecoveryStore(macChoiceRecovery{pin: pin})
	return keychainGenerations{kc: securityGenKeychain{}}
}

// genKeychain is the Keychain calls the store makes: the real ones, or a
// model in tests that holds the same semantics (an add never replaces).
type genKeychain interface {
	list() ([]string, error)
	read(account string) ([]byte, error)   // errNoKey when there is none
	add(account string, data []byte) error // errItemExists when there is one
	remove(account string) error
}

// securityGenKeychain is genKeychain over the login Keychain.
type securityGenKeychain struct{}

func (securityGenKeychain) list() ([]string, error) {
	sec, err := loadSecurity()
	if err != nil {
		return nil, err
	}
	return sec.accounts(sealGenItem)
}

func (securityGenKeychain) read(account string) ([]byte, error) {
	sec, err := loadSecurity()
	if err != nil {
		return nil, err
	}
	datas, err := sec.read(sealGenItem, account)
	if err != nil {
		return nil, err
	}
	if len(datas) != 1 {
		return nil, fmt.Errorf("the Keychain holds %d items for %s under one account; only OpenBox's one may be there", len(datas), sealGenItem.noun)
	}
	return datas[0], nil
}

func (securityGenKeychain) add(account string, data []byte) error {
	trusted := rootOwnedBinaries(trustedBinaries())
	if len(trusted) == 0 {
		return errNoRootOwnedBinary
	}
	if err := checkAccessListRemembered(trusted); err != nil {
		return err
	}
	sec, err := loadSecurity()
	if err != nil {
		return err
	}
	return sec.add(sealGenItem, account, data, trusted)
}

func (securityGenKeychain) remove(account string) error {
	sec, err := loadSecurity()
	if err != nil {
		return err
	}
	return sec.delete(sealGenItem, account)
}

// errNoRootOwnedBinary is the generations store with no administrator-owned
// OpenBox binary to name in an item's access list.
var errNoRootOwnedBinary = errors.New("no administrator-owned OpenBox binary exists to name in the access list of the settings seal generations; a build run from a folder you own cannot keep them in the Keychain (install it with `openbox init`, which places the engine where only an administrator can change it)")

// rootOwnedBinaries keeps the binaries that only an administrator can change:
// root-owned, not writable by anyone else, in a folder chain of the same kind.
// The access list of a Keychain item hands the item to whatever code runs as
// a listed binary, so a binary the agent could replace, or run with its own
// code in it, must not be on it; checked in place, since nothing but an
// administrator can swap such a file.
func rootOwnedBinaries(paths []string) []string {
	var out []string
	for _, p := range paths {
		if devconfig.CheckAdminOwned(p) == nil {
			out = append(out, p)
		}
	}
	return out
}

// genRecord is what an item holds and signs. An epoch record names a scope's
// epoch; a gen record is one generation of one key, under an epoch, made with
// a nonce.
type genRecord struct {
	Kind  string `json:"kind"`
	Scope string `json:"scope"`
	Key   string `json:"key,omitempty"`
	Epoch string `json:"epoch"`
	Gen   uint64 `json:"gen,omitempty"`
	Nonce string `json:"nonce,omitempty"`
}

const (
	genKindEpoch = "epoch"
	genKindGen   = "gen"
)

type signedGenRecord struct {
	Rec genRecord `json:"rec"`
	Sig string    `json:"sig"`
}

func hashName(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// scopePrefix is what every account of a scope starts with.
func scopePrefix(scope string) string { return hashName(scope) + "." }

func epochAccount(scope, epoch string) string {
	return "e." + scopePrefix(scope) + hashName("epoch\x00" + epoch)[:32]
}

func epochPrefix(scope string) string { return "e." + scopePrefix(scope) }
func genPrefix(scope string) string   { return "g." + scopePrefix(scope) }

// genAccount names the item of one generation of one key. The epoch is part
// of the hash and is not in any account name or file, so the next account of
// a key cannot be worked out by anyone who can only list accounts.
func genAccount(scope, epoch, key string, gen uint64) string {
	return genPrefix(scope) + hashName(epoch+"\x00"+key+"\x00"+strconv.FormatUint(gen, 10))
}

// account is the account name an item holding r must be under.
func (r genRecord) account() string {
	if r.Kind == genKindEpoch {
		return epochAccount(r.Scope, r.Epoch)
	}
	return genAccount(r.Scope, r.Epoch, r.Key, r.Gen)
}

func (r genRecord) seal() ([]byte, error) {
	sig, err := approvalsig.Seal(sealGenKind, r)
	if err != nil {
		return nil, fmt.Errorf("sign %s: %w", sealGenItem.noun, err)
	}
	return json.Marshal(signedGenRecord{Rec: r, Sig: sig})
}

// errBadGenerations is an item whose data does not verify or is not under the
// account it names.
var errBadGenerations = errors.New("an item in the Keychain is not one of OpenBox's settings seal generations")

func decodeGenRecord(account string, raw []byte) (genRecord, error) {
	var sg signedGenRecord
	if err := json.Unmarshal(raw, &sg); err != nil {
		return genRecord{}, fmt.Errorf("%w: %v", errBadGenerations, err)
	}
	if err := approvalsig.Check(sealGenKind, sg.Rec, sg.Sig); err != nil {
		return genRecord{}, fmt.Errorf("%w: %v", errBadGenerations, err)
	}
	if sg.Rec.account() != account || (sg.Rec.Kind != genKindEpoch && sg.Rec.Kind != genKindGen) {
		return genRecord{}, fmt.Errorf("%w: it is under another account than it names", errBadGenerations)
	}
	return sg.Rec, nil
}

// keychainGenerations is the generation store over a genKeychain.
type keychainGenerations struct {
	kc genKeychain
	// A recovery reserves a fresh epoch's exact accounts before the first
	// add, so a partial installation is recognizable by the outgoing engine.
	recoveryEpochs map[string]string
}

// genItem is a verified item and the account it is under.
type genItem struct {
	rec     genRecord
	account string
}

// loaded is what a read of the store found: the items that are OpenBox's, and
// the accounts of the others (planted, unreadable to OpenBox, or not signed by
// its key), which supply nothing.
type loaded struct {
	items   []genItem
	foreign map[string]string // account -> why it is not OpenBox's
}

// load reads the items whose account starts with one of prefixes (all of them
// when none are given). An item that is not OpenBox's is set aside, never
// believed and never a failure of the read: one that cannot be read at all is
// by that not OpenBox's, since OpenBox can read its own. An item that vanished
// between the listing and the read is retried; a failure of the listing or of
// reading an item that exists in a way that is not a refusal fails the read, so
// no seal counts on a state that was not read.
func (k keychainGenerations) load(prefixes ...string) (loaded, error) {
	// A listed item can vanish before it is read: another process advanced the
	// key and removed an older generation. The listing is then stale, and may
	// have missed the newer item; it is taken again, which settles once the
	// other process has finished.
	for attempt := 0; ; attempt++ {
		out, vanished, err := k.loadOnce(prefixes)
		if err != nil || !vanished || attempt == 4 {
			return out, err
		}
	}
}

func (k keychainGenerations) loadOnce(prefixes []string) (out loaded, vanished bool, err error) {
	accounts, err := k.kc.list()
	if err != nil {
		return loaded{}, false, err
	}
	out.foreign = map[string]string{}
	for _, account := range accounts {
		if len(prefixes) > 0 {
			match := false
			for _, p := range prefixes {
				match = match || strings.HasPrefix(account, p)
			}
			if !match {
				continue
			}
		}
		raw, err := k.kc.read(account)
		if errors.Is(err, errNoKey) {
			vanished = true
			continue
		}
		if err != nil {
			out.foreign[account] = "OpenBox cannot read it"
			continue
		}
		rec, err := decodeGenRecord(account, raw)
		if err != nil {
			out.foreign[account] = "it is not signed by this machine's approval key, or is under another account than it names"
			continue
		}
		out.items = append(out.items, genItem{rec: rec, account: account})
	}
	return out, vanished, nil
}

// fold is the Doc the verified items make: each scope's epoch (the smallest of
// the epoch items a scope has, if a race made two), and for each key the
// highest generation made under that epoch with its nonce.
func fold(items []genItem) weakening.Doc {
	doc := weakening.Doc{}
	for _, it := range items {
		if it.rec.Kind != genKindEpoch {
			continue
		}
		if g, ok := doc[it.rec.Scope]; ok && g.Epoch <= it.rec.Epoch {
			continue
		}
		doc[it.rec.Scope] = weakening.Generations{Epoch: it.rec.Epoch, Gens: map[string]uint64{}, Nonces: map[string]string{}}
	}
	for _, it := range items {
		if it.rec.Kind != genKindGen {
			continue
		}
		g, ok := doc[it.rec.Scope]
		if !ok || g.Epoch != it.rec.Epoch {
			continue
		}
		if it.rec.Gen > g.Gens[it.rec.Key] {
			g.Gens[it.rec.Key] = it.rec.Gen
			g.Nonces[it.rec.Key] = it.rec.Nonce
		}
	}
	return doc
}

// Read returns every scope's generations.
func (k keychainGenerations) Read() (weakening.Doc, error) {
	l, err := k.load()
	if err != nil {
		return nil, err
	}
	return fold(l.items), nil
}

// ReadScope returns one scope's generations, reading only its items.
func (k keychainGenerations) ReadScope(scope string) (weakening.Generations, error) {
	l, err := k.load(epochPrefix(scope), genPrefix(scope))
	if err != nil {
		return weakening.Generations{}, err
	}
	return fold(l.items)[scope], nil
}

// Probe names each key of each scope that cannot advance because an account
// it would take next is held by an item that is not OpenBox's: the one thing
// that makes an advance (a raise, a lift) fail with a refusal. Items that are
// not OpenBox's and are in nobody's way are not reported.
func (k keychainGenerations) Probe() []string {
	l, err := k.load()
	if err != nil {
		return nil // an unreadable store is CheckStore's to say
	}
	doc := fold(l.items)
	var out []string
	scopes := make([]string, 0, len(doc))
	for scope := range doc {
		scopes = append(scopes, scope)
	}
	sort.Strings(scopes)
	for _, scope := range scopes {
		g := doc[scope]
		keys := make([]string, 0, len(g.Gens))
		for key := range g.Gens {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			account := genAccount(scope, g.Epoch, key, g.Gens[key]+1)
			if why, held := l.foreign[account]; held {
				out = append(out, blockedMessage(account, key, why))
			}
		}
	}
	return out
}

// blockedMessage is what the developer is told when an item that is not
// OpenBox's holds the account a key's next generation would take. It names the
// one account, and sends the developer to Keychain Access for that one item,
// never to a command that removes by service name, which would remove
// OpenBox's own items too.
func blockedMessage(account, key, why string) string {
	return fmt.Sprintf("the Keychain account %s (service %s) holds an item that is not OpenBox's (%s), so %s cannot move to its next generation; in Keychain Access find the item with exactly that account under that service and remove only it, then run the command again. Do not remove the other items of that service: they are OpenBox's",
		account, sealGenItem.service, why, key)
}

// Advance moves each of keys in scope one generation forward, with nonces
// made here.
func (k keychainGenerations) Advance(scope string, keys []string) (weakening.Doc, error) {
	steps := make([]weakening.Step, len(keys))
	for i, key := range keys {
		nonce, err := randomHex()
		if err != nil {
			return nil, err
		}
		steps[i] = weakening.Step{Key: key, Nonce: nonce}
	}
	return k.AdvanceSteps(scope, steps)
}

// randomHex is 16 random bytes in hex.
func randomHex() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// AdvanceSteps moves each step's key in scope one generation forward by adding
// the item of the next one, made with the step's nonce, and makes the scope's
// epoch when it has none. It never replaces or lowers anything: an item
// already under the next generation's account is either another process's
// step, which counts, or an item that is not OpenBox's, which is a refusal
// naming that account. The older generations of the keys advanced, and the
// items of epochs that are gone, are removed once the new ones exist.
func (k keychainGenerations) AdvanceSteps(scope string, steps []weakening.Step) (weakening.Doc, error) {
	if scope == "" || len(scope) > 4096 {
		return nil, weakening.ErrTooLarge
	}
	l, err := k.load(epochPrefix(scope), genPrefix(scope))
	if err != nil {
		return nil, err
	}
	g := fold(l.items)[scope]
	if g.Epoch == "" {
		epoch := k.recoveryEpochs[scope]
		if epoch == "" {
			epoch, err = randomHex()
		}
		if err != nil {
			return nil, err
		}
		if err := k.put(genRecord{Kind: genKindEpoch, Scope: scope, Epoch: epoch}); err != nil {
			return nil, err
		}
		if g, err = k.ReadScope(scope); err != nil {
			return nil, err
		}
		if g.Epoch == "" {
			return nil, errors.New("the epoch item just written to the Keychain cannot be read back")
		}
	}
	seen := map[string]bool{}
	var advanced []string
	for _, st := range steps {
		if seen[st.Key] {
			continue
		}
		seen[st.Key] = true
		if st.Key == "" || len(st.Key) > 256 || st.Nonce == "" {
			return nil, weakening.ErrTooLarge
		}
		if _, has := g.Gens[st.Key]; !has && len(g.Gens) >= 256 {
			return nil, weakening.ErrTooLarge
		}
		next := g.Gens[st.Key] + 1
		rec := genRecord{Kind: genKindGen, Scope: scope, Key: st.Key, Epoch: g.Epoch, Gen: next, Nonce: st.Nonce}
		err := k.put(rec)
		switch {
		case err == nil:
			g.Gens[st.Key] = next
			g.Nonces[st.Key] = st.Nonce
		case errors.Is(err, errItemExists):
			// Another process took this step; it counts if it is OpenBox's. An
			// item of its own that is not there to read is one the process that
			// made it has already replaced by a higher one, so a read that finds
			// nothing at or above this step is taken again before it is believed.
			var now weakening.Generations
			for attempt := 0; attempt < 4; attempt++ {
				var rerr error
				if now, rerr = k.ReadScope(scope); rerr != nil {
					return nil, rerr
				}
				if now.Epoch == g.Epoch && now.Gens[st.Key] >= next {
					break
				}
			}
			if now.Epoch != g.Epoch || now.Gens[st.Key] < next {
				return nil, errors.New(blockedMessage(rec.account(), st.Key, "OpenBox could not read it as its own"))
			}
			g = now
		default:
			return nil, err
		}
		advanced = append(advanced, st.Key)
	}
	// What the store holds now, which is what the caller must go by: another
	// process may have taken the step after this one's, and an item written
	// below the highest one counts for nothing. The older generations of each
	// key advanced are removed, the highest one never, and a failure to remove
	// one is an error: an older generation left behind is one a hidden newest
	// item would bring back.
	l, err = k.load(epochPrefix(scope), genPrefix(scope))
	if err != nil {
		return nil, err
	}
	now := fold(l.items)[scope]
	var errs []error
	for _, it := range l.items {
		stale := false
		switch it.rec.Kind {
		case genKindGen:
			if it.rec.Epoch != now.Epoch {
				stale = true // a dead epoch's item
			} else {
				for _, key := range advanced {
					stale = stale || (it.rec.Key == key && it.rec.Gen < now.Gens[key])
				}
			}
		case genKindEpoch:
			stale = it.rec.Epoch != now.Epoch // a race made two; the smaller one stays
		}
		if stale {
			if err := k.kc.remove(it.account); err != nil {
				errs = append(errs, fmt.Errorf("the older Keychain item %s could not be removed: %w", it.account, err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return weakening.Doc{scope: now}, nil
}

// put adds the item for r.
func (k keychainGenerations) put(r genRecord) error {
	raw, err := r.seal()
	if err != nil {
		return err
	}
	return k.kc.add(r.account(), raw)
}
