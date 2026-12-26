// Package weakening seals the values in the developer's own settings files
// that lower protection: a safety check off, a lower preset, local secret
// detection off. Such a value counts only with a seal, an approval record of
// kind "settings.weakening" signed through approvalsig.SealConfirmedAll after
// the developer's out-of-band confirmation, or moved without asking to a
// stricter value (approvalsig.Reseal, with this package's rule).
//
// A seal binds the file (its absolute path, the scope), the key, the value,
// and the key's generation: a counter that every write moving the key
// (a raise, a removal, a sealed change) advances, under a random epoch per
// scope. The generations live in a store the agent cannot roll back where the
// system has one (Store: the macOS Keychain, the Windows approval service),
// so a copy of an older settings file written back after the developer raised
// a value carries a seal of an older generation and counts as absent. Where
// there is no protected store (Linux), the generations are a file in the
// OpenBox home, which an agent that can write the home rolls back with the
// settings file: there the seal stops a hand-written value, not a replayed one.
package weakening

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// Kind is the record kind a lowering value is sealed as. It is lasting:
// approvalsig refuses to Seal it, and only SealConfirmed signs it.
const Kind = "settings.weakening"

func init() {
	approvalsig.DeclareLasting(Kind)
	approvalsig.RegisterKind(Kind, resealRule, describe)
}

// Fields is what a seal signs.
type Fields struct {
	// Scope is the settings file's absolute path.
	Scope string `json:"scope"`
	Key   string `json:"key"`
	Value string `json:"value"`
	// Epoch and Gen are the key's generation when the seal was made, and Nonce
	// the random value the generation was made with, for a store that keeps one
	// (the macOS Keychain): a generation number the store hands out again, after
	// the item that held it was hidden, carries another nonce, so a seal made
	// for the earlier one does not verify against it.
	Epoch string `json:"epoch"`
	Gen   uint64 `json:"gen"`
	Nonce string `json:"nonce,omitempty"`
}

// Rank orders the values of key: a higher rank protects more. ok is false
// for a value the key does not take.
func Rank(key, value string) (rank int, ok bool) {
	var order []string
	switch {
	case strings.HasPrefix(key, "checks."):
		order = []string{"off", "monitor", "enforce"}
	case key == "preset":
		order = []string{"relaxed", "recommended", "lockdown"}
	case key == "local_constraints.autonomous_judging" || key == "local_constraints.unified_judging":
		order = []string{"true", "false"}
	case key == "local_constraints.action":
		order = []string{"notify", "block"}
	default:
		order = []string{"false", "true"}
	}
	for i, v := range order {
		if v == value {
			return i, true
		}
	}
	return 0, false
}

// resealRule is the only change a seal may make without a new confirmation:
// the same file and key under the same epoch, a later generation, and a
// value strictly stricter than the one the developer confirmed.
func resealRule(oldBody, newBody []byte) error {
	var o, n Fields
	if err := strictUnmarshal(oldBody, &o); err != nil {
		return err
	}
	if err := strictUnmarshal(newBody, &n); err != nil {
		return err
	}
	switch {
	case o.Scope != n.Scope:
		return errors.New("the file changed")
	case o.Key != n.Key:
		return errors.New("the key changed")
	case o.Epoch != n.Epoch:
		return errors.New("the generation epoch changed")
	case n.Gen <= o.Gen:
		return errors.New("the generation did not move forward")
	}
	ro, okO := Rank(o.Key, o.Value)
	rn, okN := Rank(n.Key, n.Value)
	if !okO || !okN || rn <= ro {
		return fmt.Errorf("%s=%s is not stricter than %s", n.Key, n.Value, o.Value)
	}
	return nil
}

func strictUnmarshal(body []byte, v *Fields) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("not a settings seal: %v", err)
	}
	return nil
}

// describe is how a seal reads in a consent window.
func describe(body []byte) (string, error) {
	var f Fields
	if err := strictUnmarshal(body, &f); err != nil {
		return "", err
	}
	return Summary(f.Key, f.Value) + "\n  in " + f.Scope, nil
}

// Summary is the change of key to value as the developer confirms it.
func Summary(key, value string) string {
	if id, ok := strings.CutPrefix(key, "checks."); ok {
		if value == "off" {
			return "Turn check " + id + " off"
		}
		return "Set check " + id + " to " + value
	}
	switch key {
	case "preset":
		return "Lower the safety preset to " + value
	case "enabled":
		return "Turn OpenBox safety off"
	case "earned":
		return "Pin every check to its preset (earned off)"
	case "proxy_secret_enforce":
		return "Stop the proxy holding a prompt that carries a secret"
	case "secret_detection":
		return "Turn local secret detection off"
	case "org_constraints":
		return "Stop checking the organization's rules"
	case "local_constraints.enabled":
		return "Turn local goal and constraint checks off"
	case "local_constraints.unified_judging":
		return "Let autonomous judging decide flagged rules, goal alignment and ATR ASK cases"
	case "local_constraints.autonomous_judging":
		return "Let the configured coding agent decide whether an action flagged by a local rule can proceed"
	case "local_constraints.action":
		return "Let local goal and constraint checks notify instead of block"
	}
	return "Set " + key + " to " + value
}

// Generations is the generation state of one scope: a random epoch, made
// when the scope's first key is advanced, and each key's counter.
type Generations struct {
	Epoch string            `json:"epoch"`
	Gens  map[string]uint64 `json:"gens,omitempty"`
	// Nonces are the nonces of each key's current generation, for a store that
	// keeps them.
	Nonces map[string]string `json:"nonces,omitempty"`
}

// Doc is every scope's generations, by scope.
type Doc map[string]Generations

// Bounds on a Doc, so a store's reply cannot grow without limit.
const (
	maxScopes   = 64
	maxKeys     = 256
	maxKeyLen   = 256
	maxScopeLen = 4096
)

// ErrTooLarge is a Doc past its bounds.
var ErrTooLarge = errors.New("the settings seal generations are past their bounds")

// Check reports whether d is within its bounds and well formed.
func (d Doc) Check() error {
	if len(d) > maxScopes {
		return ErrTooLarge
	}
	for scope, g := range d {
		if scope == "" || len(scope) > maxScopeLen || len(g.Gens) > maxKeys {
			return ErrTooLarge
		}
		if len(g.Epoch) != 32 {
			return errors.New("a settings seal generation has no epoch")
		}
		if len(g.Nonces) > maxKeys {
			return ErrTooLarge
		}
		for k, n := range g.Nonces {
			if k == "" || len(k) > maxKeyLen || len(n) > 64 {
				return ErrTooLarge
			}
		}
		for k := range g.Gens {
			if k == "" || len(k) > maxKeyLen {
				return ErrTooLarge
			}
		}
	}
	return nil
}

// Advance moves each of keys in scope one generation forward, making the
// scope's epoch when it has none. It is the only change a store makes, so a
// generation never goes back while the store holds it. No keys only makes
// the epoch.
func (d Doc) Advance(scope string, keys []string) error {
	if scope == "" || len(scope) > maxScopeLen {
		return ErrTooLarge
	}
	g, ok := d[scope]
	if !ok && len(d) >= maxScopes {
		return ErrTooLarge
	}
	if g.Epoch == "" {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		g.Epoch = hex.EncodeToString(b[:])
	}
	if g.Gens == nil {
		g.Gens = map[string]uint64{}
	}
	for _, k := range keys {
		if k == "" || len(k) > maxKeyLen {
			return ErrTooLarge
		}
		if _, had := g.Gens[k]; !had && len(g.Gens) >= maxKeys {
			return ErrTooLarge
		}
		g.Gens[k]++
	}
	d[scope] = g
	return nil
}

// Store keeps the generations where the agent cannot roll them back.
type Store interface {
	// Read returns every scope's generations; an empty Doc when none were
	// ever advanced.
	Read() (Doc, error)
	// Advance moves keys of scope one generation forward (Doc.Advance) and
	// returns the state after.
	Advance(scope string, keys []string) (Doc, error)
}

// Step is one key's advance with the nonce its new generation is made with.
type Step struct{ Key, Nonce string }

// NonceStore is a Store whose generations carry a nonce, chosen by the writer
// so that the seal made for a generation can bind it before the generation is
// made. A store without it (the file, the Windows service) numbers generations
// only; there the number cannot be handed out again behind the store's back.
type NonceStore interface {
	Store
	AdvanceSteps(scope string, steps []Step) (Doc, error)
}

// newNonce is 16 random bytes in hex.
func newNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

// FreshNonce is a nonce for a generation to be made in the process's store, or
// "" when that store does not keep nonces.
func FreshNonce() string {
	s, err := current()
	if err != nil {
		return ""
	}
	if _, ok := s.(NonceStore); !ok {
		return ""
	}
	return newNonce()
}

// advanceSteps advances keys in s with nonces made for them where s keeps them.
func advanceSteps(s Store, scope string, steps []Step) (Doc, error) {
	if ns, ok := s.(NonceStore); ok {
		for i := range steps {
			if steps[i].Nonce == "" {
				steps[i].Nonce = newNonce()
			}
		}
		return ns.AdvanceSteps(scope, steps)
	}
	keys := make([]string, len(steps))
	for i, st := range steps {
		keys[i] = st.Key
	}
	return s.Advance(scope, keys)
}

// ScopeReader is a Store that can read one scope without reading the rest, for
// a store whose state is many items (one Keychain item per key) and so would
// cost a read of every project's settings to answer for one. A Store without
// it is read whole.
type ScopeReader interface {
	ReadScope(scope string) (Generations, error)
}

// readScope reads one scope of s.
func readScope(s Store, scope string) (Generations, error) {
	if sr, ok := s.(ScopeReader); ok {
		g, err := sr.ReadScope(scope)
		if err == nil && (g.Epoch != "" || len(g.Gens) > 0) { // a scope never advanced is empty
			err = Doc{scope: g}.Check()
		}
		return g, err
	}
	doc, err := s.Read()
	if err == nil {
		err = doc.Check()
	}
	return doc[scope], err
}

var (
	storeMu  sync.RWMutex
	store    Store
	fallback Store
)

// SetStore installs the process's store and returns the function that puts
// the previous one back. The binary installs its system's store at start-up.
func SetStore(s Store) (restore func()) {
	storeMu.Lock()
	prev := store
	store = s
	storeMu.Unlock()
	return func() {
		storeMu.Lock()
		store = prev
		storeMu.Unlock()
	}
}

// SetFallback sets the store used when none is installed: the generations
// file in the OpenBox home, which the package that knows the home sets.
func SetFallback(s Store) {
	storeMu.Lock()
	fallback = s
	storeMu.Unlock()
}

// ErrNoStore is a process with no generation store.
var ErrNoStore = errors.New("no store for the settings seal generations")

func current() (Store, error) {
	storeMu.RLock()
	defer storeMu.RUnlock()
	switch {
	case store != nil:
		return store, nil
	case fallback != nil:
		return fallback, nil
	}
	return nil, ErrNoStore
}

// ReadScope returns the generations of one scope from the process's store,
// for sealed state other than a settings file (earned.json's demotions keep
// theirs here). A scope the store never advanced has no epoch.
func ReadScope(scope string) (Generations, error) {
	s, err := current()
	if err != nil {
		return Generations{}, err
	}
	g, err := readScope(s, scope)
	if err != nil {
		return Generations{}, fmt.Errorf("the settings seal generations cannot be read: %w", err)
	}
	return g, nil
}

// CheckStore reports whether the process's store can be read, for the doctor:
// with it unreadable every lowering value is ignored, and a raise or the lift
// of a measured step-back, which move a generation, fail rather than leave an
// earlier seal valid.
func CheckStore() error {
	s, err := current()
	if err != nil {
		return err
	}
	doc, err := s.Read()
	if err == nil {
		err = doc.Check()
	}
	return err
}

// Prober is a Store that can name the keys it could not advance because
// something that is not its own is in the way (an item planted where the next
// generation would go). Each answer is a sentence for the developer that names
// the exact thing in the way.
type Prober interface {
	Probe() []string
}

// StoreProblems is what the process's store reports it cannot advance, for the
// doctor; none for a store that has no such way to fail.
func StoreProblems() []string {
	s, err := current()
	if err != nil {
		return nil
	}
	if p, ok := s.(Prober); ok {
		return p.Probe()
	}
	return nil
}

// AdvanceScope moves keys of scope one generation forward in the process's
// store (no keys only makes the scope's epoch) and returns the scope's
// generations after.
func AdvanceScope(scope string, keys []string) (Generations, error) {
	s, err := current()
	if err != nil {
		return Generations{}, err
	}
	steps := make([]Step, len(keys))
	for i, k := range keys {
		steps[i] = Step{Key: k}
	}
	return advanceScopeSteps(s, scope, steps)
}

// AdvanceScopeSteps is AdvanceScope with the nonce of each new generation
// chosen by the caller (FreshNonce), so that a seal made before the advance
// can bind it. A step with no nonce gets one where the store keeps them.
func AdvanceScopeSteps(scope string, steps []Step) (Generations, error) {
	s, err := current()
	if err != nil {
		return Generations{}, err
	}
	return advanceScopeSteps(s, scope, steps)
}

func advanceScopeSteps(s Store, scope string, steps []Step) (Generations, error) {
	doc, err := advanceSteps(s, scope, steps)
	if err == nil {
		err = doc.Check()
	}
	if err != nil {
		return Generations{}, fmt.Errorf("the settings seal generations cannot be updated: %w", err)
	}
	return doc[scope], nil
}

// ErrStale is a seal made for an older generation of its key: a copy of an
// earlier settings file, written back after the key moved.
var ErrStale = errors.New("the seal is for an earlier generation of this setting")

// View checks seals against the store's generations, read once for each scope,
// when the first seal of it is checked: a file that lowers nothing never reads
// the store.
type View struct {
	mu     sync.Mutex
	scopes map[string]Generations
	err    error
}

func (v *View) load(scope string) (Generations, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if g, ok := v.scopes[scope]; ok {
		return g, nil
	}
	if v.err != nil {
		return Generations{}, v.err
	}
	s, err := current()
	var g Generations
	if err == nil {
		g, err = readScope(s, scope)
	}
	if err != nil {
		v.err = fmt.Errorf("the settings seal generations cannot be read: %w", err)
		return Generations{}, v.err
	}
	if v.scopes == nil {
		v.scopes = map[string]Generations{}
	}
	v.scopes[scope] = g
	return g, nil
}

// Err is the store's read error, once a seal was checked.
func (v *View) Err() error {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

// Check reports whether sig seals key=value in scope at the key's current
// generation. An empty sig is approvalsig.ErrUnsigned without reading the
// store; an unreadable store fails every seal.
func (v *View) Check(scope, key, value, sig string) error {
	if sig == "" {
		return approvalsig.ErrUnsigned
	}
	g, err := v.load(scope)
	if err != nil {
		return err
	}
	gen := g.Gens[key]
	if g.Epoch == "" || gen == 0 {
		return ErrStale
	}
	if err := approvalsig.Check(Kind, Fields{Scope: scope, Key: key, Value: value, Epoch: g.Epoch, Gen: gen, Nonce: g.Nonces[key]}, sig); err != nil {
		// A seal of the same value at an earlier generation is a replay; say
		// so rather than "bad signature".
		if errors.Is(err, approvalsig.ErrBadSignature) {
			return fmt.Errorf("%w (or it does not match the value)", ErrStale)
		}
		return err
	}
	return nil
}

// Item is one key of a settings file as a write leaves it.
type Item struct {
	Scope, Key string
	// Old is the value the file holds now and OldSeal its seal; New is the
	// value after the write ("" for a key the write removes) and NewSeal the
	// seal the written file would carry for it.
	Old, OldSeal, New, NewSeal string
	// Lowers is set when New lowers protection, so it counts only sealed.
	Lowers bool
}

func (it Item) id() string { return it.Scope + "\x00" + it.Key }

type action int

const (
	keep    action = iota // the written seal is good; nothing moves
	advance               // the key moved and needs no seal: withdraw older seals
	reseal                // a sealed value made stricter: moved without asking
	confirm               // a lowering value that needs the developer's confirmation
)

// Plan is how a write seals and advances the keys it moves.
type Plan struct {
	items   []Item
	actions []action
	view    View
}

// NewPlan works out what each item needs. Items of a key the write neither
// sets nor moves need not be given: their seals stay as they are.
func NewPlan(items []Item) *Plan {
	p := &Plan{items: items, actions: make([]action, len(items))}
	for i, it := range items {
		switch {
		case !it.Lowers && it.Old == it.New:
			p.actions[i] = keep
		case !it.Lowers:
			p.actions[i] = advance
		case p.view.Check(it.Scope, it.Key, it.New, it.NewSeal) == nil:
			p.actions[i] = keep
		case p.stricterThanSealed(it):
			p.actions[i] = reseal
		default:
			p.actions[i] = confirm
		}
	}
	return p
}

func (p *Plan) stricterThanSealed(it Item) bool {
	if it.Old == "" || p.view.Check(it.Scope, it.Key, it.Old, it.OldSeal) != nil {
		return false
	}
	ro, okO := Rank(it.Key, it.Old)
	rn, okN := Rank(it.Key, it.New)
	return okO && okN && rn > ro
}

// NeedsConfirmation is the items whose value needs the developer's
// confirmation to count.
func (p *Plan) NeedsConfirmation() []Item {
	var out []Item
	for i, it := range p.items {
		if p.actions[i] == confirm {
			out = append(out, it)
		}
	}
	return out
}

// Seals is what a sealed write writes: by scope, the seal of each key whose
// value counts only sealed (good kept ones included).
type Seals map[string]map[string]string

func (s Seals) put(scope, key, sig string) {
	if s[scope] == nil {
		s[scope] = map[string]string{}
	}
	s[scope][key] = sig
}

// Execute seals and advances. Values that need a confirmation are signed
// through approvalsig.SealConfirmedAll with summary, after the process's
// confirmer; a stricter value of a sealed one is resealed. The generations
// are advanced last, so a refusal leaves every seal as it was. Each seal binds
// the generation it was made for, and, where the store keeps one, the nonce
// that generation is made with, chosen here before the seal; if the store
// reaches another generation or nonce than the one signed for (another write
// took the step), the write fails, since the seal would never verify. A store that cannot be read or advanced fails the write
// whatever it does: a raise that leaves the earlier confirmed lowering's seal
// valid is not a raise, so nothing is written and the error says why.
func (p *Plan) Execute(summary string) (Seals, error) {
	return p.ExecuteAfterConfirmation(summary, nil)
}

// ExecuteAfterConfirmation runs prepare once after consent, before revoking
// earlier generations. A cancelled login must keep the old deployment valid.
func (p *Plan) ExecuteAfterConfirmation(summary string, prepare func() error) (Seals, error) {
	out := Seals{}
	var toAdvance []int
	sealing := false
	for i, a := range p.actions {
		switch a {
		case keep:
			if p.items[i].Lowers {
				out.put(p.items[i].Scope, p.items[i].Key, p.items[i].NewSeal)
			}
		case advance:
			toAdvance = append(toAdvance, i)
		case reseal, confirm:
			toAdvance = append(toAdvance, i)
			sealing = true
		}
	}
	if len(toAdvance) == 0 {
		if prepare != nil {
			return out, prepare()
		}
		return out, nil
	}
	s, err := current()
	if err != nil {
		return p.noStore(err)
	}
	// Each scope is read alone: a store of many items need not read every
	// project's settings to write one.
	doc := Doc{}
	for _, scope := range p.scopes(toAdvance) {
		g, err := readScope(s, scope)
		if err != nil {
			return p.noStore(err)
		}
		// Make the scope's epoch first: a seal binds it.
		if g.Epoch == "" {
			after, err := s.Advance(scope, nil)
			if err == nil {
				err = after.Check()
			}
			if err != nil {
				return p.noStore(err)
			}
			g = after[scope]
		}
		doc[scope] = g
	}
	nonces := map[string]string{}
	for _, i := range toAdvance {
		nonces[p.items[i].id()] = FreshNonce()
	}
	next := func(it Item) Fields {
		g := doc[it.Scope]
		return Fields{Scope: it.Scope, Key: it.Key, Value: it.New, Epoch: g.Epoch, Gen: g.Gens[it.Key] + 1, Nonce: nonces[it.id()]}
	}
	var recs []approvalsig.LastingRecord
	var lines []string
	var confirmIdx []int
	for _, i := range toAdvance {
		it := p.items[i]
		switch p.actions[i] {
		case reseal:
			g := doc[it.Scope]
			old := Fields{Scope: it.Scope, Key: it.Key, Value: it.Old, Epoch: g.Epoch, Gen: g.Gens[it.Key], Nonce: g.Nonces[it.Key]}
			sig, err := approvalsig.Reseal(Kind, old, it.OldSeal, next(it))
			if err != nil {
				return nil, fmt.Errorf("%s=%s could not be moved to the stricter %s (%w); nothing was written", it.Key, it.Old, it.New, err)
			}
			out.put(it.Scope, it.Key, sig)
		case confirm:
			recs = append(recs, approvalsig.LastingRecord{Kind: Kind, Fields: next(it)})
			lines = append(lines, Summary(it.Key, it.New))
			confirmIdx = append(confirmIdx, i)
		}
	}
	if len(recs) > 0 {
		if summary == "" {
			summary = strings.Join(lines, "; ")
		}
		sigs, err := approvalsig.SealConfirmedAll(summary, recs...)
		if err != nil {
			return nil, fmt.Errorf("the change lowers protection and could not be sealed with your confirmation (%w); nothing was written", err)
		}
		for j, i := range confirmIdx {
			out.put(p.items[i].Scope, p.items[i].Key, sigs[j])
		}
	}
	if prepare != nil {
		if err := prepare(); err != nil {
			return nil, err
		}
	}
	want := map[string]uint64{}
	for _, i := range toAdvance {
		it := p.items[i]
		want[it.id()] = next(it).Gen
	}
	for _, scope := range p.scopes(toAdvance) {
		var keys []string
		var steps []Step
		for _, i := range toAdvance {
			if p.items[i].Scope == scope {
				keys = append(keys, p.items[i].Key)
				steps = append(steps, Step{Key: p.items[i].Key, Nonce: nonces[p.items[i].id()]})
			}
		}
		epoch := doc[scope].Epoch
		after, err := advanceSteps(s, scope, steps)
		if err == nil {
			err = after.Check()
		}
		if err != nil {
			return p.noStore(err)
		}
		g := after[scope]
		for _, k := range keys {
			if sealing && (g.Epoch != epoch || g.Gens[k] != want[scope+"\x00"+k] || g.Nonces[k] != nonces[scope+"\x00"+k]) {
				// The seals were signed for generations another write took.
				return nil, errors.New("another write changed the same settings at the same time; nothing was written, run the command again")
			}
		}
	}
	return out, nil
}

// noStore is Execute's answer when the store cannot be reached.
func (p *Plan) noStore(err error) (Seals, error) {
	return nil, fmt.Errorf("the settings seal generations cannot be updated (%w); nothing was written, and an earlier confirmed lowering stays as it was", err)
}

func (p *Plan) scopes(idx []int) []string {
	seen := map[string]bool{}
	var out []string
	for _, i := range idx {
		if s := p.items[i].Scope; !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
