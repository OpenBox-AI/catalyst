// Package earned is the measured side of a check's mode: a check at enforce
// steps back to monitor when the developer keeps marking its blocks wrong.
// Measurement only ever lowers a check. It never raises one above the mode
// its preset or the developer's choice gives it: a check at monitor stays at
// monitor however many interruptions go unmarked.
//
// The evidence is every interruption a safety check issued, per check, over a
// rolling window, kept in earned.json in the safety directory. An interruption
// is wrong when the developer marked it so, and counts as real (accepted)
// once AcceptAfter has passed without a mark; until then it is pending, and
// counts only in the total. One rule reads the tally, and it is the only
// place those numbers live:
//
//   - Demoted: a check at enforce steps back when at least MinWrong
//     interruptions were marked wrong and they are more than
//     DemoteOverPercent percent of every interruption in the window.
//
// A demotion only counts when it carries a signature (approvalsig) made after
// the developer's out-of-band confirmation, and each wrong mark is signed
// too; the resolver ignores an unsigned or invalid demotion and falls back to
// the preset, the stricter direction. A demotion lasts while the window still
// meets the demotion bar and is lifted when it no longer does. Every change,
// the lift included, is written to the changes list with the numbers behind
// it, so none is silent. The resolver (internal/safety/settings) reads State
// and never writes it.
//
// earned.json is a file the agent can write, so it cannot say alone that a
// demotion was lifted: a copy of an earlier file, written back, would bring the
// ended demotion back and lower the check without a confirmation. The seal of a
// demotion therefore binds a per-check generation kept in the store that holds
// the settings seal generations (package weakening), where the agent cannot
// roll it back on a system that has a protected one. The confirmed demotion
// advances the generation as it is made, and the lift advances it again, so a
// demotion of an earlier generation, whatever file it comes in, does not count.
package earned

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// FileName is the measured state in the safety directory.
const FileName = "earned.json"

const (
	fileVersion = 2
	lockName    = "earned.lock"
	lockWait    = 3 * time.Second
)

// The rules' numbers.
const (
	// WindowDays is how far back an interruption counts.
	WindowDays = 30
	// AcceptAfter is how long an interruption may stand unmarked before it
	// counts as real.
	AcceptAfter = 7 * 24 * time.Hour
	// MinWrong and DemoteOverPercent are the demotion bar.
	MinWrong          = 5
	DemoteOverPercent = 20
	// maxChanges and maxEvents bound the file.
	maxChanges = 100
	maxEvents  = 2000
)

// Kinds of change.
const (
	Demotion = "demoted"
	// Promotion is a kind earlier releases recorded, when measurement could
	// raise a check from monitor to enforce. It is read only in older state
	// and traces; nothing promotes now.
	Promotion = "promoted"
	// Lift ends a demotion. Withdrawal records that a check an earlier
	// release promoted is back at its own mode.
	Lift       = "restored"
	Withdrawal = "withdrawn"
	// LiftPending says a demotion has ended but the seal generation store
	// refused to record it, so it is retried and the earlier demotion is not
	// yet beyond replay. It is not a change of mode: the check enforces.
	LiftPending = "lift_pending"
)

// Signed record kinds. A wrong mark is evidence one answer makes and is sealed
// like any one-time record; a demotion lowers a check's protection, so it is a
// lasting kind: approvalsig refuses to Seal it, and only SealConfirmed signs
// it, after the process's confirmer (the developer's out-of-band confirmation
// of this very change) accepted it.
const (
	sigWrong    = "earned.wrong"
	sigDemotion = "earned.demotion"
)

func init() { approvalsig.DeclareLasting(sigWrong, sigDemotion) }

// Tally is a check's interruptions in the window: Real the ones accepted,
// Wrong the ones marked wrong, Pending the ones too recent to accept.
type Tally struct {
	Real    int `json:"real"`
	Wrong   int `json:"wrong"`
	Pending int `json:"pending"`
}

// Answers is every interruption in the window.
func (t Tally) Answers() int { return t.Real + t.Wrong + t.Pending }

// Labelled is the interruptions that say whether the check was right.
func (t Tally) Labelled() int { return t.Real + t.Wrong }

// Precision is the percentage of labelled interruptions the check was right
// on.
func (t Tally) Precision() float64 {
	if t.Labelled() == 0 {
		return 0
	}
	return 100 * float64(t.Real) / float64(t.Labelled())
}

// Demoted reports whether the tally meets the demotion bar.
func Demoted(t Tally) bool {
	return t.Wrong >= MinWrong && t.Wrong*100 > DemoteOverPercent*t.Answers()
}

// Event is one interruption of a check. A wrong mark carries the signature
// OpenBox made when it accepted the developer's answer.
type Event struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Wrong bool      `json:"wrong,omitempty"`
	Sig   string    `json:"sig,omitempty"`
}

// DemotionRecord is a demotion, signed after the developer confirmed it. It
// holds at most until Expires, and only while the window still meets the
// demotion bar and the check's demotion generation is the live one its
// signature binds: the end of the demotion spends the generation, so an old
// record put back is not a new confirmation.
type DemotionRecord struct {
	At      time.Time `json:"at"`
	Expires time.Time `json:"expires"`
	Wrong   int       `json:"wrong"`
	Answers int       `json:"answers"`
	Sig     string    `json:"sig"`
}

// Change is one recorded change of a check's mode, with the numbers behind it.
type Change struct {
	At      time.Time `json:"at"`
	Check   string    `json:"check"`
	Kind    string    `json:"kind"`
	Wrong   int       `json:"wrong"`
	Answers int       `json:"answers"`
	Labels  int       `json:"labelled"`
}

// Summary is the change as a sentence the developer is shown.
func (c Change) Summary() string {
	switch c.Kind {
	case Lift:
		return fmt.Sprintf("%s is enforced again: %d of %d interruptions marked wrong in %d days, under the bar", c.Check, c.Wrong, c.Answers, WindowDays)
	case Withdrawal:
		return fmt.Sprintf("%s is back at its own mode: measurement no longer raises a check", c.Check)
	case LiftPending:
		return fmt.Sprintf("%s: its step-back has ended, but the seal generation store would not record that, so an earlier copy of earned.json is not yet refused; this is retried (see openbox doctor)", c.Check)
	}
	return fmt.Sprintf("%s steps back to monitor: %d of %d interruptions marked wrong in %d days", c.Check, c.Wrong, c.Answers, WindowDays)
}

// State is earned.json.
type State struct {
	Version int `json:"version"`
	// Events holds each check's interruptions in the window, oldest first.
	Events map[string][]Event `json:"events,omitempty"`
	// Demotions are the signed demotions the developer confirmed.
	Demotions map[string]DemotionRecord `json:"demotions,omitempty"`
	// Applied is the mode kind each check was last recorded at (Demotion, or
	// an earlier release's Promotion), so a change is found by comparing, not
	// by counting the list.
	Applied map[string]string `json:"applied,omitempty"`
	Changes []Change          `json:"changes,omitempty"`

	// home is the canonical safety directory this state was read from. Every
	// signature binds it, so a mark or a demotion made under another OpenBox
	// home (a throwaway one, a copy) does not verify here.
	home string
	// gens is the demotion generations read from the store, once.
	gens *genCache
}

// genScope is the generation store's scope for this safety directory. It
// names the canonical directory, so another OpenBox home has its own epoch.
func (s State) genScope() string { return "earned:" + s.home }

// demotionGenKey is the key of check's demotion generation in the scope.
func demotionGenKey(check string) string { return "demotion:" + check }

// genCache holds the scope's generations read from the store: a hook that
// resolves many checks reads the store once, and only when a check has a
// demotion record to verify. Advancing a generation resets it.
type genCache struct {
	mu   sync.Mutex
	done bool
	g    weakening.Generations
	err  error
}

func (s State) generations() (weakening.Generations, error) {
	if s.gens == nil {
		return weakening.ReadScope(s.genScope())
	}
	s.gens.mu.Lock()
	defer s.gens.mu.Unlock()
	if !s.gens.done {
		s.gens.g, s.gens.err = weakening.ReadScope(s.genScope())
		s.gens.done = true
	}
	return s.gens.g, s.gens.err
}

func (s State) forgetGenerations() {
	if s.gens != nil {
		s.gens.mu.Lock()
		s.gens.done = false
		s.gens.mu.Unlock()
	}
}

// demotionSealed reports whether d carries the confirmed seal of check's
// current demotion generation, and that generation is live (odd): a record
// made for an earlier generation (one the end of its demotion moved past), or
// in another home or store, does not.
func (s State) demotionSealed(check string, d DemotionRecord) bool {
	g, err := s.generations()
	if err != nil || g.Epoch == "" || !demotionLive(g, check) {
		return false
	}
	return approvalsig.Valid(sigDemotion, demotionOf(check, d, s.home, g.Epoch, g.Gens[demotionGenKey(check)], g.Nonces[demotionGenKey(check)]), d.Sig)
}

func windowFloor(now time.Time) time.Time { return now.UTC().AddDate(0, 0, -WindowDays) }

// Tally is the check's interruptions over the window ending at now. With
// verify, a wrong mark whose signature does not check counts as pending, not
// wrong.
func (s State) Tally(check string, now time.Time, verify bool) Tally {
	var t Tally
	floor := windowFloor(now)
	for _, e := range s.Events[check] {
		switch {
		case !e.At.After(floor):
		case e.Wrong && (!verify || approvalsig.Valid(sigWrong, wrongFields(check, e, s.home), e.Sig)):
			t.Wrong++
		case now.Sub(e.At) >= AcceptAfter:
			t.Real++
		default:
			t.Pending++
		}
	}
	return t
}

// wrongRecord is what a wrong mark's signature covers: the check, the
// interruption, when it was issued, and the OpenBox home the mark was made
// in, so a mark signed under a throwaway home (or any other) is not one here.
type wrongRecord struct {
	Check string    `json:"check"`
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Home  string    `json:"home"`
}

func wrongFields(check string, e Event, home string) wrongRecord {
	return wrongRecord{Check: check, ID: e.ID, At: e.At.UTC(), Home: home}
}

// demotionFields is what the confirmation of a demotion covers: the demotion,
// in this home, at one generation of the check's demotion generation.
type demotionFields struct {
	Check   string    `json:"check"`
	At      time.Time `json:"at"`
	Expires time.Time `json:"expires"`
	Wrong   int       `json:"wrong"`
	Answers int       `json:"answers"`
	Home    string    `json:"home"`
	Epoch   string    `json:"epoch"`
	Gen     uint64    `json:"gen"`
	// Nonce is the nonce the generation was made with, for a store that keeps
	// one: a generation number handed out again carries another.
	Nonce string `json:"nonce,omitempty"`
}

func demotionOf(check string, d DemotionRecord, home, epoch string, gen uint64, nonce string) demotionFields {
	return demotionFields{Check: check, At: d.At.UTC(), Expires: d.Expires.UTC(), Wrong: d.Wrong, Answers: d.Answers, Home: home, Epoch: epoch, Gen: gen, Nonce: nonce}
}

// DemotionHolds reports whether check has a signed demotion that the window
// still supports: the signature checks at the check's current demotion
// generation (a lifted demotion's does not, whatever file it is in), it has
// not expired, and the tally (of marks that verify) still meets the bar. Time
// alone lifts a demotion; nothing but a valid signature creates one. A store
// that cannot be read leaves no demotion standing, the stricter direction.
func (s State) DemotionHolds(check string, now time.Time) bool {
	d, ok := s.Demotions[check]
	if !ok || !now.Before(d.Expires) || !s.demotionSealed(check, d) {
		return false
	}
	return Demoted(s.Tally(check, now, true))
}

// Kind is what the measurement does to check at the preset mode base:
// Demotion or "". It never raises a check.
func (s State) Kind(check, base string, now time.Time) string {
	if base == "enforce" && s.DemotionHolds(check, now) {
		return Demotion
	}
	return ""
}

// PendingLifts are the checks whose latest recorded change says a demotion
// ended and the generation store would not record it, so far as the file shows.
func (s State) PendingLifts() []string {
	last := map[string]string{}
	for _, c := range s.Changes {
		last[c.Check] = c.Kind
	}
	var out []string
	for check, kind := range last {
		if kind == LiftPending {
			out = append(out, check)
		}
	}
	sort.Strings(out)
	return out
}

// LastChange is the newest recorded change of kind for check, or a change
// holding only the check and kind when none is recorded.
func (s State) LastChange(check, kind string) Change {
	for i := len(s.Changes) - 1; i >= 0; i-- {
		if c := s.Changes[i]; c.Check == check && c.Kind == kind {
			return c
		}
	}
	return Change{Check: check, Kind: kind}
}

// Checks are the checks with a recorded interruption or demotion, sorted.
func (s State) Checks() []string {
	seen := map[string]bool{}
	for c := range s.Events {
		seen[c] = true
	}
	for c := range s.Demotions {
		seen[c] = true
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// ErrLock is a measurement that could not take earned.json's lock.
var ErrLock = errors.New("earned: lock")

// ErrUnreadable is a state file that exists but could not be read. It is not
// the empty state: replacing it would forget a demotion.
var ErrUnreadable = errors.New("earned.json could not be read")

// Load reads earned.json from the safety directory dir. A missing file is the
// empty state. A file that cannot be read, or does not parse, is an error,
// which the resolver treats as no measurement.
func Load(dir string) (State, error) {
	home := canonicalDir(dir)
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if errors.Is(err, fs.ErrNotExist) {
		return State{home: home, gens: &genCache{}}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	var s State
	if err := json.Unmarshal(raw, &s); err != nil {
		return State{}, fmt.Errorf("%s: %w", FileName, err)
	}
	s.home = home
	s.gens = &genCache{}
	return s, nil
}

// canonicalDir is dir with every link followed, so the same folder reached
// by two paths is one home. A folder that does not exist yet is resolved
// through its nearest existing parent.
func canonicalDir(dir string) string {
	dir = filepath.Clean(dir)
	rest := ""
	for cur := dir; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return dir
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func save(dir string, s State) error {
	s.Version = fileVersion
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", FileName, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A reader that has the file open can make the rename fail for a moment
	// on Windows; the write is retried before it is given up.
	var werr error
	for range 4 {
		if werr = atomicfile.Write(filepath.Join(dir, FileName), append(raw, '\n'), 0o600); werr == nil {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return werr
}

// update runs fn on the state under the file's lock and saves the result. A
// state that cannot be read is not replaced: a parse error moves the file
// aside (earned.json.damaged) and starts empty, because every demotion in it
// would fail to resolve anyway, while an I/O error is returned and nothing is
// written.
func update(dir string, fn func(*State) error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	l := flock.New(filepath.Join(dir, lockName), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	if ok, err := l.TryLockContext(ctx, 5*time.Millisecond); err != nil || !ok {
		if err == nil {
			err = errors.New("timed out")
		}
		return fmt.Errorf("%w: %v", ErrLock, err)
	}
	defer func() { _ = l.Unlock() }()
	s, err := Load(dir)
	switch {
	case errors.Is(err, ErrUnreadable):
		return err
	case err != nil:
		_ = os.Rename(filepath.Join(dir, FileName), filepath.Join(dir, FileName+".damaged"))
		s = State{home: canonicalDir(dir), gens: &genCache{}}
	}
	if err := fn(&s); err != nil {
		return err
	}
	return save(dir, s)
}

// capEvents drops over events to keep the list within its bound. The ones
// that go are the newest still-pending interruptions (not yet accepted, not
// marked): they are the ones that tell nothing yet, and dropping them can
// change no label. A labelled event (accepted, or marked wrong) is dropped
// for room only when no pending one is left to drop, so a burst of fresh
// interruptions cannot push the evidence a promotion rests on out of the file.
func capEvents(events []Event, over int, now time.Time) []Event {
	pending := func(e Event) bool { return !e.Wrong && now.Sub(e.At) < AcceptAfter }
	drop := make([]bool, len(events))
	for i := len(events) - 1; i >= 0 && over > 0; i-- {
		if pending(events[i]) {
			drop[i] = true
			over--
		}
	}
	for i := 0; i < len(events) && over > 0; i++ {
		if !drop[i] {
			drop[i] = true
			over--
		}
	}
	out := events[:0]
	for i, e := range events {
		if !drop[i] {
			out = append(out, e)
		}
	}
	return out
}

func prune(s *State, now time.Time) {
	floor := windowFloor(now)
	for check, events := range s.Events {
		kept := events[:0]
		for _, e := range events {
			if e.At.After(floor) {
				kept = append(kept, e)
			}
		}
		if over := len(kept) - maxEvents; over > 0 {
			kept = capEvents(kept, over, now)
		}
		if len(kept) == 0 {
			delete(s.Events, check)
			continue
		}
		s.Events[check] = kept
	}
}

// endDemotion ends check's demotion: the record is removed, and the check's
// demotion generation is moved to a spent value when it is live. Whether it is
// live is the store's to say, not the file's: a demotion's confirmation moves
// the generation to an odd value and its end to the next even one, so a
// record the file lost, or one whose signature was garbled (both raises that
// need no confirmation), still ends the demotion it stood for, and a copy of
// an earlier file written back then carries the seal of a generation that is
// past. It returns an error, leaving the record where it is for the next
// reconcile to end, when the store cannot be read or advanced: the demotion
// does not count while the store is unreadable, and a lift that could not be
// made durable is not recorded as made (reconcile says so).
func (s *State) endDemotion(check string) error {
	g, err := s.generations()
	if err != nil {
		return err
	}
	if demotionLive(g, check) {
		if _, err := weakening.AdvanceScope(s.genScope(), []string{demotionGenKey(check)}); err != nil {
			return err
		}
		s.forgetGenerations()
	}
	delete(s.Demotions, check)
	return nil
}

// notePendingLift records, once, that check's demotion ended and could not be
// recorded in the generation store. Only a check that has a demotion to end
// is named: a store that cannot be read says so in the doctor, not here for
// every check.
func (s *State) notePendingLift(check string, now time.Time, tally Tally) *Change {
	if _, has := s.Demotions[check]; !has && s.Applied[check] != Demotion {
		return nil
	}
	for i := len(s.Changes) - 1; i >= 0; i-- {
		if c := s.Changes[i]; c.Check == check {
			if c.Kind == LiftPending {
				return nil
			}
			break
		}
	}
	c := Change{At: now.UTC(), Check: check, Kind: LiftPending, Wrong: tally.Wrong, Answers: tally.Answers(), Labels: tally.Labelled()}
	s.Changes = append(s.Changes, c)
	if n := len(s.Changes) - maxChanges; n > 0 {
		s.Changes = s.Changes[n:]
	}
	return &c
}

// demotionLive reports whether the store holds a confirmed demotion of check
// that was not ended: its generation is odd.
func demotionLive(g weakening.Generations, check string) bool {
	return g.Gens[demotionGenKey(check)]%2 == 1
}

// Marked reports that the interruption id of check carries a wrong mark that
// counts: signed, in this home.
func (s State) Marked(check, id string) bool {
	for _, e := range s.Events[check] {
		if e.ID == id && e.Wrong && approvalsig.Valid(sigWrong, wrongFields(check, e, s.home), e.Sig) {
			return true
		}
	}
	return false
}

// Base is the mode a check has before any measurement (the preset's mode), or
// "" for a check pinned by another layer: it is then counted and never moved.
type Base func(check string) string

// reconcile records every change between what was last recorded and what the
// measurement says now, and returns them.
func reconcile(s *State, base Base, now time.Time) []Change {
	var changes []Change
	if s.Applied == nil {
		s.Applied = map[string]string{}
	}
	seen := map[string]bool{}
	var names []string
	for _, group := range []func(func(string)){
		func(f func(string)) {
			for c := range s.Events {
				f(c)
			}
		},
		func(f func(string)) {
			for c := range s.Applied {
				f(c)
			}
		},
		func(f func(string)) {
			for c := range s.Demotions {
				f(c)
			}
		},
	} {
		group(func(c string) {
			if !seen[c] {
				seen[c] = true
				names = append(names, c)
			}
		})
	}
	sort.Strings(names)
	// A demotion the window no longer supports ends here, so a later stretch of
	// wrong marks needs a new confirmation, never revives it. Whether one
	// stood is read from the store, not from the file: the record and the
	// Applied entry are both things a program running as the developer can
	// delete without a confirmation, and an end that depended on them would
	// leave the generation live for a copy of an earlier file to use.
	for _, check := range names {
		d, has := s.Demotions[check]
		if t := s.Tally(check, now, true); !Demoted(t) || (has && !now.Before(d.Expires)) {
			if err := s.endDemotion(check); err != nil {
				if c := s.notePendingLift(check, now, t); c != nil {
					changes = append(changes, *c)
				}
			}
		}
	}
	for _, check := range names {
		b := ""
		if base != nil {
			b = base(check)
		}
		if b == "" && s.Applied[check] != Promotion {
			continue
		}
		eff, was := s.Kind(check, b, now), s.Applied[check]
		if eff == was {
			continue
		}
		t := s.Tally(check, now, true)
		kind := eff
		switch {
		case eff == "" && was == Demotion:
			kind = Lift
			if err := s.endDemotion(check); err != nil {
				// The lift is not durable yet; it is recorded when it is, and
				// until then it is said, once, that it is waiting.
				if c := s.notePendingLift(check, now, t); c != nil {
					changes = append(changes, *c)
				}
				continue
			}
		case eff == "" && was == Promotion:
			kind = Withdrawal
		}
		c := Change{At: now.UTC(), Check: check, Kind: kind, Wrong: t.Wrong, Answers: t.Answers(), Labels: t.Labelled()}
		s.Changes = append(s.Changes, c)
		if n := len(s.Changes) - maxChanges; n > 0 {
			s.Changes = s.Changes[n:]
		}
		changes = append(changes, c)
		if eff == "" {
			delete(s.Applied, check)
		} else {
			s.Applied[check] = eff
		}
	}
	return changes
}

// Interrupted records that check issued the interruption id at at, once, and
// returns the changes that made. It never decides a demotion: only a
// confirmed mark does.
func Interrupted(dir, check, id string, at, now time.Time, base Base) ([]Change, error) {
	if check == "" || id == "" {
		return nil, nil
	}
	var changes []Change
	err := update(dir, func(s *State) error {
		if s.Events == nil {
			s.Events = map[string][]Event{}
		}
		known := false
		for _, e := range s.Events[check] {
			known = known || e.ID == id
		}
		if !known {
			s.Events[check] = append(s.Events[check], Event{ID: id, At: at.UTC()})
		}
		prune(s, now)
		changes = reconcile(s, base, now)
		return nil
	})
	return changes, err
}

// MarkResult is what marking one interruption wrong did.
type MarkResult struct {
	// Counted is set when the mark is signed and in the tally; false when no
	// signing key was reachable, so the label exists but does not count.
	Counted bool
	// Already is set when the interruption was already marked.
	Already bool
	// Changes are the mode changes the mark caused.
	Changes []Change
	// NeedsConfirmation is set when the mark meets the demotion bar and no
	// confirmation of the step-back was available, so nothing was demoted.
	NeedsConfirmation bool
}

// WouldDemote reports whether marking id wrong would step a check at enforce
// back: meet the demotion bar. The caller asks for the developer's
// confirmation first. It writes nothing.
func WouldDemote(dir, check, id string, at, now time.Time, base string) (bool, error) {
	if base != "enforce" {
		return false, nil
	}
	s, err := Load(dir)
	if err != nil {
		return false, err
	}
	if s.DemotionHolds(check, now) {
		return false, nil
	}
	return Demoted(withMark(s, check, id, at, now)), nil
}

// newNonce is a random value that makes one demotion distinct from every
// other, an earlier one of the same check included.
func newNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

// withMark is the tally of check if id were marked wrong now.
func withMark(s State, check, id string, at, now time.Time) Tally {
	t := s.Tally(check, now, true)
	for _, e := range s.Events[check] {
		if e.ID != id {
			continue
		}
		if e.Wrong && approvalsig.Valid(sigWrong, wrongFields(check, e, s.home), e.Sig) {
			return t // already a mark that counts; one held back for lack of a confirmation is not
		}
		if now.Sub(e.At) >= AcceptAfter {
			t.Real--
		} else {
			t.Pending--
		}
		t.Wrong++
		return t
	}
	if at.After(windowFloor(now)) {
		t.Wrong++
	}
	return t
}

// sealDemotion signs d with the developer's confirmation, bound to the next
// generation of check's demotion generation and to the nonce that generation
// is made with, and moves the generation to it. The generation moves only
// after the confirmation was given, and the signature is returned only if it
// moved to the generation and nonce signed for: if another process took the
// step, the seal would never verify, and this fails instead. The nonce also
// means a generation number the store hands out again (after the item that
// held it was hidden) does not match a seal made for the earlier one.
// Anything the store cannot do is an error, so no demotion is made that a
// later lift could not end.
func (s *State) sealDemotion(check string, d DemotionRecord, summary string) (string, error) {
	scope, key := s.genScope(), demotionGenKey(check)
	s.forgetGenerations()
	g, err := s.generations()
	if err != nil {
		return "", err
	}
	if g.Epoch == "" {
		if g, err = weakening.AdvanceScope(scope, nil); err != nil {
			return "", err
		}
	}
	if demotionLive(g, check) {
		// A confirmed demotion that was never ended (its record was lost from
		// the file): it is over now, before the new one is made.
		if g, err = weakening.AdvanceScope(scope, []string{key}); err != nil {
			return "", err
		}
		s.forgetGenerations()
	}
	next := g.Gens[key] + 1 // spent values are even, so this is a live one
	nonce := weakening.FreshNonce()
	sig, err := approvalsig.SealConfirmed(sigDemotion, demotionOf(check, d, s.home, g.Epoch, next, nonce), summary)
	if err != nil {
		return "", err
	}
	after, err := weakening.AdvanceScopeSteps(scope, []weakening.Step{{Key: key, Nonce: nonce}})
	s.forgetGenerations()
	if err != nil {
		return "", err
	}
	if after.Epoch != g.Epoch || after.Gens[key] != next || after.Nonces[key] != nonce {
		return "", errors.New("another change to the same check's demotion was made at the same time; run the command again")
	}
	return sig, nil
}

// Mark records that the developer marked the interruption id of check, issued
// at at, wrong: signed, counted once however often it is marked, and, when
// the mark meets the demotion bar for a check at enforce, a demotion sealed by
// approvalsig.SealConfirmed: it is signed only when the process has the
// developer's confirmation of this step-back (a CLI verb installs it after its
// own confirmation; a hook never has one). A mark that meets the bar in a
// process with no confirmer (approvalsig.ErrNeedsConfirmation: the developer
// was never asked about the step-back) counts toward the tally, demotes
// nothing, and says so in MarkResult.NeedsConfirmation. Any other failure to
// seal the demotion (the developer declined it, the key is unavailable)
// fails the whole mark: the developer asked to mark this wrong and step the
// check back, so neither is recorded and the mark can be given again.
func Mark(dir, check, id string, at, now time.Time, base Base) (MarkResult, error) {
	var res MarkResult
	if check == "" || id == "" {
		return res, nil
	}
	err := update(dir, func(s *State) error {
		if s.Events == nil {
			s.Events = map[string][]Event{}
		}
		idx := -1
		for i, e := range s.Events[check] {
			if e.ID == id {
				idx = i
			}
		}
		if idx >= 0 && s.Events[check][idx].Wrong && approvalsig.Valid(sigWrong, wrongFields(check, s.Events[check][idx], s.home), s.Events[check][idx].Sig) {
			res.Already, res.Counted = true, true
			res.Changes = reconcile(s, base, now)
			return nil
		}
		e := Event{ID: id, At: at.UTC(), Wrong: true}
		if idx >= 0 {
			e.At = s.Events[check][idx].At
		}
		// A counted mark is a lasting answer: it stays in the tally for the
		// window and can step a check back.
		// It is signed only after the developer's confirmation, as a
		// demotion is; a process that holds none counts nothing.
		wsummary := fmt.Sprintf("count this interruption of %s as wrong", check)
		sig, err := approvalsig.SealConfirmed(sigWrong, wrongFields(check, e, s.home), wsummary)
		switch {
		case errors.Is(err, approvalsig.ErrNeedsConfirmation):
			res.NeedsConfirmation = true
			return nil
		case errors.Is(err, approvalsig.ErrUnavailable):
			// No signing key: the label stands without the count, and an
			// unsigned mark never moves a mode.
			return nil
		case err != nil:
			return fmt.Errorf("earned: count a wrong mark for %s: %w", check, err)
		}
		e.Sig = sig
		res.Counted = true
		if idx >= 0 {
			s.Events[check][idx] = e
		} else if e.At.After(windowFloor(now)) {
			s.Events[check] = append(s.Events[check], e)
		}
		prune(s, now)
		if base != nil && base(check) == "enforce" && !s.DemotionHolds(check, now) {
			if t := s.Tally(check, now, true); Demoted(t) {
				d := DemotionRecord{At: now.UTC(), Expires: now.UTC().AddDate(0, 0, WindowDays), Wrong: t.Wrong, Answers: t.Answers()}
				summary := fmt.Sprintf("step %s back to monitor: %d of %d interruptions marked wrong in %d days", check, t.Wrong, t.Answers(), WindowDays)
				switch dsig, err := s.sealDemotion(check, d, summary); {
				case err == nil:
					d.Sig = dsig
					if s.Demotions == nil {
						s.Demotions = map[string]DemotionRecord{}
					}
					s.Demotions[check] = d
				case errors.Is(err, approvalsig.ErrNeedsConfirmation):
					res.NeedsConfirmation = true
				default:
					res = MarkResult{}
					return fmt.Errorf("earned: step %s back to monitor: %w", check, err)
				}
			}
		}
		res.Changes = reconcile(s, base, now)
		return nil
	})
	return res, err
}

// Sync records the changes time alone made (a demotion the window no longer
// supports) and returns them.
func Sync(dir string, now time.Time, base Base) ([]Change, error) {
	if _, err := os.Stat(filepath.Join(dir, FileName)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var changes []Change
	err := update(dir, func(s *State) error {
		prune(s, now)
		changes = reconcile(s, base, now)
		return nil
	})
	return changes, err
}
