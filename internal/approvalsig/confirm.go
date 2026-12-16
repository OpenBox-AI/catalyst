package approvalsig

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The confirm-then-seal choke point.

// lastingKinds is every record kind whose grant outlives the call it
// answers. The list is fixed here rather than gathered from the record
// packages' declarations, so every process that links approvalsig (the
// Windows approval service included, whatever else it imports) knows every
// lasting kind and refuses to sign one without the developer's
// confirmation. A record package still declares its lasting kinds
// (DeclareLasting), and a kind missing here stops the program at start-up:
// a new lasting kind cannot be added without listing it.
//
// A one-time release of a hard block (constraints.catalyst_bypass) is listed
// too: it does not outlive its call, but it lifts a protection the agent
// must never lift for itself, so it is signed, like a lasting grant, only on
// the developer's out-of-band confirmation.
var lastingKinds = map[string]bool{
	"allow.always":                           true,
	"constraints.handoff_exception":          true,
	"constraints.transfer_once":              true,
	"constraints.catalyst_bypass":            true,
	"constraints.latch":                      true,
	"constraints.suppression":                true,
	"constraints.override":                   true,
	"constraints.drift_confirmation.lasting": true,
	"constraints.ask_answer":                 true,
	"earned.demotion":                        true,
	"earned.wrong":                           true,
	"localcore.grant":                        true,
	"localcore.rule_choice":                  true,
	"localcore.suppression":                  true,
	"protection.pause":                       true,
	"settings.weakening":                     true,
}

// declaredLasting is the kinds the record packages declared at init.
var (
	declaredMu      sync.Mutex
	declaredLasting = map[string]bool{}
)

// DeclareLasting asserts that kinds, a record package's kinds whose grant
// outlives the call it answers, are lasting: Seal refuses them, and only
// SealConfirmed signs them. A kind not in approvalsig's list panics, so the
// omission is found when the program starts, not when a grant is forged.
func DeclareLasting(kinds ...string) {
	for _, k := range kinds {
		if !lastingKinds[k] {
			panic("approvalsig: " + k + " is declared lasting but is not in approvalsig's list of lasting kinds")
		}
		declaredMu.Lock()
		declaredLasting[k] = true
		declaredMu.Unlock()
	}
}

// UndeclaredLasting is the listed lasting kinds no record package linked
// into this program declared, sorted: a test of the whole program checks it
// is empty, so the list holds no kind that no longer exists.
func UndeclaredLasting() []string {
	declaredMu.Lock()
	defer declaredMu.Unlock()
	var out []string
	for k := range lastingKinds {
		if !declaredLasting[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Lasting reports whether kind is a lasting kind.
func Lasting(kind string) bool { return lastingKinds[kind] }

// KindOf is the record kind msg, a Message of this version, was made for; ok
// is false for bytes that are not one.
func KindOf(msg []byte) (kind string, ok bool) {
	rest, found := bytes.CutPrefix(msg, messagePrefix())
	if !found {
		return "", false
	}
	k, _, found := bytes.Cut(rest, []byte{0})
	if !found || len(k) == 0 {
		return "", false
	}
	return string(k), true
}

func messagePrefix() []byte { return fmt.Appendf(nil, "openbox-approval/%d\x00", Version) }

// Confirmation is what the process's confirmer is asked to confirm.
type Confirmation struct {
	// Kind is the first record's kind, or the change's for
	// RequireConfirmation.
	Kind string
	// Summary is what the developer is shown. It may be cut short; Digest,
	// not Summary, says what is confirmed.
	Summary string
	// Digest names exactly what would be granted: the kind and signed
	// fields of every record the confirmation seals, or for a change that
	// is not a record the kind and the summary. Two records whose summaries
	// read the same but whose fields differ have different digests.
	Digest [sha256.Size]byte
	// Records is how many records the confirmation seals; 0 for a change
	// that is not itself a record (RequireConfirmation).
	Records int
}

var (
	confirmerMu sync.RWMutex
	confirmer   func(Confirmation) error
)

// SetConfirmer installs the process's out-of-band confirmation: fn shows the
// developer what kind and summary would grant and returns nil only when they
// confirmed it. A nil fn (the default, and every hook) means no lasting grant
// can be sealed here. It returns the function that puts the previous one back.
func SetConfirmer(fn func(kind, summary string) error) (restore func()) {
	if fn == nil {
		return SetRecordConfirmer(nil)
	}
	return SetRecordConfirmer(func(c Confirmation) error { return fn(c.Kind, c.Summary) })
}

// SetRecordConfirmer is SetConfirmer for a confirmer that also needs the
// confirmation's Digest: one that confirms in one step and seals in another
// must match the two on the digest, since summaries are cut short and two
// different records can read the same.
func SetRecordConfirmer(fn func(Confirmation) error) (restore func()) {
	confirmerMu.Lock()
	defer confirmerMu.Unlock()
	prev := confirmer
	confirmer = fn
	return func() {
		confirmerMu.Lock()
		defer confirmerMu.Unlock()
		confirmer = prev
	}
}

func currentConfirmer() func(Confirmation) error {
	confirmerMu.RLock()
	defer confirmerMu.RUnlock()
	return confirmer
}

// ConsentSigner is a Signer whose key store asks the developer itself and
// binds the answer to what it signs (the Windows approval service, whose
// window the agent cannot answer). Its Sign refuses a lasting kind; a
// lasting record is signed only by SignConfirmed, which shows summary and,
// on the developer's yes, signs exactly msgs and nothing else, and moved
// only by Resign, which signs msg for a record of the same kind whose
// current message prev and signature prevSig check.
type ConsentSigner interface {
	Signer
	SignConfirmed(summary string, msgs [][]byte) ([]string, error)
	Resign(prev []byte, prevSig string, msg []byte) (string, error)
}

// SignerConfirms reports whether the process's signer is a ConsentSigner: a
// lasting seal then shows the developer its own confirmation, bound to the
// records' bytes, after the process's confirmer agreed.
func SignerConfirms() bool {
	s, _ := signer()
	_, ok := s.(ConsentSigner)
	return ok
}

// ErrNeedsConfirmation is a lasting grant asked for in a process that cannot
// confirm it: the caller hands the request to the out-of-band confirmation.
var ErrNeedsConfirmation = errors.New("a lasting grant needs the developer's out-of-band confirmation")

// NeedsConfirmation is ErrNeedsConfirmation with what would have been granted.
type NeedsConfirmation struct {
	Kind, Summary string
}

func (n *NeedsConfirmation) Error() string {
	return ErrNeedsConfirmation.Error() + " (" + n.Kind + ": " + n.Summary + ")"
}

func (n *NeedsConfirmation) Unwrap() error { return ErrNeedsConfirmation }

// SealConfirmed signs a record of a lasting kind after the process's
// Confirmer accepted summary, what the record grants as the developer reads
// it. It is the only way to sign a lasting kind.
func SealConfirmed(kind string, fields any, summary string) (string, error) {
	sigs, err := sealConfirmed(summary, []LastingRecord{{Kind: kind, Fields: fields}})
	if err != nil {
		return "", err
	}
	return sigs[0], nil
}

// LastingRecord is one record of a lasting kind for SealConfirmedAll.
type LastingRecord struct {
	Kind   string
	Fields any
}

// SealConfirmedAll signs every record of one developer answer after a single
// confirmation of summary: an answer that makes several lasting records (an
// acknowledgement of several ids, a match per suppression) asks once. It
// signs all or none: every kind must be lasting, and with no confirmer it
// returns NeedsConfirmation for the first record's kind.
func SealConfirmedAll(summary string, recs ...LastingRecord) ([]string, error) {
	if len(recs) == 0 {
		return nil, nil
	}
	return sealConfirmed(summary, recs)
}

func sealConfirmed(summary string, recs []LastingRecord) ([]string, error) {
	for _, r := range recs {
		if !Lasting(r.Kind) {
			return nil, fmt.Errorf("approvalsig: %s is not a lasting kind; use Seal", r.Kind)
		}
	}
	fn := currentConfirmer()
	if fn == nil {
		return nil, &NeedsConfirmation{Kind: recs[0].Kind, Summary: summary}
	}
	if err := fn(Confirmation{Kind: recs[0].Kind, Summary: summary, Digest: recordsDigest(recs), Records: len(recs)}); err != nil {
		return nil, err
	}
	return signLasting(summary, recs)
}

// signLasting signs recs, all of lasting kinds the developer just
// confirmed: through the signer's own consent when it has one, so the
// signature comes back only for these bytes and only on the developer's
// yes; otherwise one by one.
func signLasting(summary string, recs []LastingRecord) ([]string, error) {
	start := time.Now()
	s, observe := signer()
	msgs := make([][]byte, len(recs))
	var err error
	for i, r := range recs {
		if msgs[i], err = Message(r.Kind, r.Fields); err != nil {
			return nil, err
		}
	}
	var sigs []string
	if cs, ok := s.(ConsentSigner); ok {
		sigs, err = cs.SignConfirmed(summary, msgs)
		if err == nil && len(sigs) != len(msgs) {
			err = fmt.Errorf("%w: the signer returned %d signatures for %d records", ErrUnavailable, len(sigs), len(msgs))
		}
	} else {
		for _, msg := range msgs {
			var sig string
			if sig, err = s.Sign(msg); err != nil {
				break
			}
			sigs = append(sigs, sig)
		}
	}
	if observe != nil {
		for _, r := range recs {
			observe(Event{Kind: r.Kind, Sign: true, Outcome: outcome(err), Err: err, Duration: time.Since(start)})
		}
	}
	if err != nil {
		return nil, err
	}
	return sigs, nil
}

// RequireConfirmation asks the process's confirmer about a lasting change
// that is not itself a signed record (a goal widened by the developer's
// answer, a check stepped back): nil only when the developer confirmed it,
// NeedsConfirmation with no confirmer. It signs nothing.
func RequireConfirmation(kind, summary string) error {
	fn := currentConfirmer()
	if fn == nil {
		return &NeedsConfirmation{Kind: kind, Summary: summary}
	}
	return fn(Confirmation{Kind: kind, Summary: summary, Digest: changeDigest(kind, summary)})
}

// Reseal signs newFields for a record whose current signature, oldSig over
// oldFields, checks: the way a record OpenBox moves (a confirmation rebound
// to a later goal revision, a one-time grant moved to a new continuation, a
// sealed setting made stricter) keeps its signature without asking the
// developer again. It never creates a grant: a record that does not check is
// refused, and a lasting kind moves only by the change its kind registered
// (CheckReseal); anything else needs a new confirmation. A ConsentSigner is
// shown the record's current message and signature, so it signs a lasting
// kind only in place of a record it signed before, and applies the same rule.
func Reseal(kind string, oldFields any, oldSig string, newFields any) (string, error) {
	if err := Check(kind, oldFields, oldSig); err != nil {
		return "", err
	}
	s, observe := signer()
	cs, ok := s.(ConsentSigner)
	if !Lasting(kind) {
		return seal(kind, newFields)
	}
	// A lasting record moves only by the change its kind allows; anything
	// else is a new grant and needs the developer's confirmation.
	prev, err := Message(kind, oldFields)
	var msg []byte
	if err == nil {
		msg, err = Message(kind, newFields)
	}
	if err == nil {
		err = CheckReseal(prev, msg)
	}
	if err != nil {
		return "", err
	}
	if !ok {
		return seal(kind, newFields)
	}
	start := time.Now()
	sig, err := cs.Resign(prev, oldSig, msg)
	if observe != nil {
		observe(Event{Kind: kind, Sign: true, Outcome: outcome(err), Err: err, Duration: time.Since(start)})
	}
	if err != nil {
		return "", err
	}
	return sig, nil
}

// The digest a confirmation is matched on.
//
// A record's signed fields are hashed as Go values, every field the JSON
// encoding signs, with two exceptions: a time.Time, and a field tagged
// `approval:"fresh"`. Both are drawn afresh each time the record is made
// (the clock, a random id or token), in the process that confirms it, so
// the step that asks and the step that seals never agree on them, and the
// developer is never shown them. Everything the developer's answer grants
// (what is matched, where, by which rule, for which session) is hashed.

var timeType = reflect.TypeFor[time.Time]()

func recordsDigest(recs []LastingRecord) [sha256.Size]byte {
	h := sha256.New()
	fmt.Fprintf(h, "openbox-confirmation/%d\x00records\x00%d\x00", Version, len(recs))
	for _, r := range recs {
		writeString(h, r.Kind)
		hashValue(h, reflect.ValueOf(r.Fields), 0)
	}
	var d [sha256.Size]byte
	h.Sum(d[:0])
	return d
}

func changeDigest(kind, summary string) [sha256.Size]byte {
	h := sha256.New()
	fmt.Fprintf(h, "openbox-confirmation/%d\x00change\x00", Version)
	writeString(h, kind)
	writeString(h, summary)
	var d [sha256.Size]byte
	h.Sum(d[:0])
	return d
}

func writeString(h hash.Hash, s string) {
	h.Write([]byte(strconv.Itoa(len(s))))
	h.Write([]byte{':'})
	h.Write([]byte(s))
}

// maxDigestDepth bounds how deep a record's fields are followed; a signed
// record is a flat struct, a level or two deep.
const maxDigestDepth = 16

func hashValue(h hash.Hash, v reflect.Value, depth int) {
	if depth > maxDigestDepth {
		h.Write([]byte("<deep>"))
		return
	}
	switch v.Kind() {
	case reflect.Invalid:
		h.Write([]byte("<nil>"))
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			h.Write([]byte("<nil>"))
			return
		}
		h.Write([]byte("&"))
		hashValue(h, v.Elem(), depth+1)
	case reflect.Struct:
		if v.Type() == timeType {
			h.Write([]byte("<time>"))
			return
		}
		h.Write([]byte("{"))
		t := v.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() || f.Tag.Get("json") == "-" || f.Tag.Get("approval") == "fresh" {
				continue
			}
			writeString(h, f.Name)
			hashValue(h, v.Field(i), depth+1)
		}
		h.Write([]byte("}"))
	case reflect.Slice:
		if v.IsNil() {
			h.Write([]byte("<nil>"))
			return
		}
		fallthrough
	case reflect.Array:
		fmt.Fprintf(h, "[%d", v.Len())
		for i := range v.Len() {
			h.Write([]byte(","))
			hashValue(h, v.Index(i), depth+1)
		}
		h.Write([]byte("]"))
	case reflect.Map:
		if v.IsNil() {
			h.Write([]byte("<nil>"))
			return
		}
		keys := v.MapKeys()
		names := make([]string, len(keys))
		for i, k := range keys {
			names[i] = fmt.Sprint(k.Interface())
		}
		order := make([]int, len(keys))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool { return names[order[a]] < names[order[b]] })
		fmt.Fprintf(h, "map[%d", len(keys))
		for _, i := range order {
			h.Write([]byte(","))
			hashValue(h, keys[i], depth+1)
			h.Write([]byte("="))
			hashValue(h, v.MapIndex(keys[i]), depth+1)
		}
		h.Write([]byte("]"))
	case reflect.String:
		h.Write([]byte("s"))
		writeString(h, v.String())
	default:
		// Booleans and numbers: their kind and value.
		writeString(h, v.Kind().String()+":"+strings.TrimSpace(fmt.Sprint(v.Interface())))
	}
}
