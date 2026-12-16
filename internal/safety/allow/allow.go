// Package allow implements the developer's replies to a safety block:
// `allow S-n once` lets that exact call (the same tool, payload and working
// directory) through for the rest of this session (at most OnceLifetime), and `allow S-n always
// <reason>` lets the same match through for good in this project.
//
// Each block gets an id S-n from the session's pending file
// (<safety dir>/pending/<session_ref>.json), reused when the same rule
// blocks the same attempt again: the developer is asked once per exact
// call, and a changed payload is a new attempt that is asked again. The gate
// issues each id once in a session (until the id space wraps past MaxID),
// and the id is part of the entry's signature. The record of the highest
// id issued is not signed, so a pending file put back or rewritten can hold
// two signed entries under one id; a reply to such an id grants nothing and
// the call is asked again, so a reply only ever answers the one block its
// id names. A once grant
// lives in that file, is never spent by the call it lets through, and
// expires at SessionEnd, which also records when the session ended
// (<safety dir>/ended/<session_ref>): a once grant made before that counts
// as absent, so a restored pending file does not revive it. An always grant
// lives in <safety dir>/allow.json, keyed by project root, tool, rule id,
// match fingerprint and fingerprint key id, with a required reason.
//
// Every entry, once grant and always grant is signed (approvalsig): a block's
// entry when the gate records it, a grant when the developer's reply is
// accepted. A reader counts only records whose signature checks, so an
// entry or grant written into these files by anything else is absent: it
// grants nothing, and the call is blocked and asked as if it were not there.
//
// An always grant is lasting: it is signed only after the developer's
// out-of-band confirmation of the block's summary (approvalsig.SealConfirmed),
// so a reply typed in the agent's chat alone cannot make one. A once grant
// and a block's entry are signed by the hook; they can be forged by anything
// that can run the hook's signer, and are bounded by the session and
// OnceLifetime.
package allow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Reply kinds.
const (
	KindOnce   = "once"
	KindAlways = "always"
)

// Outcomes of Decide; the allowed ones are the finding outcomes of the same
// name.
const (
	OutcomeBlocked       = "blocked"
	OutcomeAllowedOnce   = "allowed_once"
	OutcomeAllowedAlways = "allowed_always"
)

// AllowFile is the always-grant file in the safety directory.
const AllowFile = "allow.json"

// MaxID is the largest S-n; past it the id space wraps.
const MaxID = 999

// OnceLifetime bounds a once grant: it holds for the rest of the session,
// and never longer than this.
const OnceLifetime = 24 * time.Hour

// FileVersion is the allow file's format: 2 is signed grants. A file of an
// earlier version is never read as signed: its grants are absent, and the
// next grant starts a new file.
const FileVersion = 2

// The signed record kinds.
const (
	sigEntry  = "allow.entry"
	sigOnce   = "allow.once"
	sigAlways = "allow.always"
)

// An always grant is never resealed: OpenBox never moves one, so any change
// to it is a new grant the developer confirms.
func init() {
	approvalsig.DeclareLasting(sigAlways)
	approvalsig.RegisterKind(sigAlways, nil, describeAlways)
}

// describeAlways is an always grant as a consent window shows it, read from
// its signed fields alone.
func describeAlways(body []byte) (string, error) {
	var f alwaysFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return fmt.Sprintf("Allow always, in every later session: tool %s, wherever rule %s matches fingerprint %s (device key %s), in project %s\n  reason: %s",
		approvalsig.Quote(f.Tool, 0), approvalsig.Quote(f.RuleID, 0), approvalsig.Quote(f.Fingerprint, 0),
		approvalsig.Quote(f.KeyID, 0), approvalsig.Quote(f.ProjectRoot, 0), approvalsig.Quote(f.Reason, 200)), nil
}

// MaxSummary bounds a block's summary, in runes.
const MaxSummary = 200

// endedDir holds one file per ended session: the time it last ended.
const endedDir = "ended"

// lockWait bounds how long a caller waits for a pending or allow file lock.
const lockWait = 2 * time.Second

// replyRe is a whole allow reply. The keyword, the S prefix and once or
// always are matched in any case, as the acknowledgement replies are.
var replyRe = regexp.MustCompile(`(?i)^\s*allow\s+S-(\d{1,3})\s+(once|always)(?:\s+(.{1,500}))?\s*$`)

// Reply is one parsed allow reply. ID is normalised to S-n.
type Reply struct {
	ID     string
	Kind   string
	Reason string
}

// Parse reads an allow reply from a typed prompt.
func Parse(prompt string) (Reply, bool) {
	m := replyRe.FindStringSubmatch(prompt)
	if m == nil {
		return Reply{}, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return Reply{}, false
	}
	return Reply{ID: "S-" + strconv.Itoa(n), Kind: strings.ToLower(m[2]), Reason: strings.TrimSpace(m[3])}, true
}

// Attempt is one Enforce hit as the safety gate saw it.
type Attempt struct {
	RuleID       string
	OccurrenceID string
	// Attempt is the attempt fingerprint: a digest of the tool, its
	// canonical input and the working directory, never the tool-use id, so
	// a retry of the same call matches.
	Attempt string
	// Fingerprint and KeyID are the match's keyed fingerprint and the
	// device key id (store.Fingerprint); empty when the check could not
	// tell what it matched, in which case only once is offered.
	Fingerprint string
	KeyID       string
	Tool        string
	ProjectRoot string
	// Summary is the call as the developer reads it: the tool, the head of
	// its command or file path, the working directory and the rule. It is
	// made from the same payload as Attempt, covered by the entry's
	// signature, and is what the developer confirms an always grant for.
	// Decide bounds it to MaxSummary runes and fills an empty one from
	// the tool, rule and project root.
	Summary string
}

// Decision is Decide's answer. ID is the S-n the deny names (and, for an
// allowed once, the id whose grant let it through).
type Decision struct {
	Outcome      string
	ID           string
	OccurrenceID string
	// Repeat is set on a block of an attempt this session already blocked
	// under the same S-n with no answer: the developer was told about it
	// then, and is not told again.
	Repeat bool
}

var (
	alwaysMu    sync.Mutex
	alwaysHooks = map[string]func(dir, projectRoot, fingerprint string) error{}
)

// OnAlways registers fn to run after an `allow S-n always` reply for a block
// of ruleID was recorded: a check whose blocks mean "this changed since you
// trusted it" re-trusts the change there. fn gets the safety directory, the
// project root of the reply and the block's fingerprint. A failing fn is
// reported in the reply's confirmation; the grant stands.
func OnAlways(ruleID string, fn func(dir, projectRoot, fingerprint string) error) {
	alwaysMu.Lock()
	defer alwaysMu.Unlock()
	if fn == nil {
		delete(alwaysHooks, ruleID)
		return
	}
	alwaysHooks[ruleID] = fn
}

func alwaysHook(ruleID string) func(dir, projectRoot, fingerprint string) error {
	alwaysMu.Lock()
	defer alwaysMu.Unlock()
	return alwaysHooks[ruleID]
}

// Store is the pending and always-grant files under the safety directory
// Dir.
type Store struct {
	Dir string
	Now func() time.Time
}

type entry struct {
	ID           int       `json:"id"`
	RuleID       string    `json:"rule_id"`
	OccurrenceID string    `json:"occurrence_id,omitempty"`
	Attempt      string    `json:"attempt"`
	Fingerprint  string    `json:"fingerprint,omitempty"`
	KeyID        string    `json:"key_id,omitempty"`
	Tool         string    `json:"tool"`
	ProjectRoot  string    `json:"project_root"`
	Summary      string    `json:"summary"`
	Created      time.Time `json:"created"`
	// Sig signs the entry as the gate recorded it, in this session.
	Sig string `json:"sig,omitempty"`
	// OnceUntil and OnceSig are the developer's once grant for this exact
	// call: set together when the reply is accepted.
	OnceUntil time.Time `json:"once_until,omitzero"`
	OnceSig   string    `json:"once_sig,omitempty"`
}

// entryFields is what an entry's signature covers: the block as recorded,
// and the session it was recorded in, so an entry copied into another
// session's file does not check.
type entryFields struct {
	Session     string    `json:"session"`
	ID          int       `json:"id"`
	RuleID      string    `json:"rule_id"`
	Attempt     string    `json:"attempt"`
	Fingerprint string    `json:"fingerprint"`
	KeyID       string    `json:"key_id"`
	Tool        string    `json:"tool"`
	ProjectRoot string    `json:"project_root"`
	Summary     string    `json:"summary"`
	Created     time.Time `json:"created"`
}

func (e entry) fields(sessionRef string) entryFields {
	return entryFields{Session: sessionRef, ID: e.ID, RuleID: e.RuleID, Attempt: e.Attempt,
		Fingerprint: e.Fingerprint, KeyID: e.KeyID, Tool: e.Tool, ProjectRoot: e.ProjectRoot, Summary: e.Summary,
		Created: e.Created}
}

// onceFields is what a once grant's signature covers: the entry and the
// grant's expiry.
type onceFields struct {
	Entry entryFields `json:"entry"`
	Until time.Time   `json:"until"`
}

// valid reports whether the entry is one the gate recorded in this session.
func (e entry) valid(sessionRef string) bool {
	return approvalsig.Valid(sigEntry, e.fields(sessionRef), e.Sig)
}

// onceGranted reports whether the entry carries a live once grant from the
// developer, signed for this session and made after the session last ended
// (ended is zero for a session that never ended).
func (e entry) onceGranted(sessionRef string, now, ended time.Time) bool {
	if e.OnceSig == "" {
		return false
	}
	if !ended.IsZero() && !e.OnceUntil.Add(-OnceLifetime).After(ended) {
		return false
	}
	return approvalsig.CheckLive(sigOnce, onceFields{e.fields(sessionRef), e.OnceUntil}, e.OnceSig, e.OnceUntil, now) == nil
}

type pending struct {
	// Issued is the highest id ever issued in the session: the next one is
	// above it, so an id is not reused while the space lasts.
	Issued  int     `json:"issued"`
	Entries []entry `json:"entries"`
}

type grant struct {
	ProjectRoot string    `json:"project_root"`
	Tool        string    `json:"tool"`
	RuleID      string    `json:"rule_id"`
	Fingerprint string    `json:"fingerprint"`
	KeyID       string    `json:"key_id"`
	Reason      string    `json:"reason"`
	Created     time.Time `json:"created"`
	Sig         string    `json:"sig,omitempty"`
}

// alwaysFields is what an always grant's signature covers.
type alwaysFields struct {
	ProjectRoot string    `json:"project_root"`
	Tool        string    `json:"tool"`
	RuleID      string    `json:"rule_id"`
	Fingerprint string    `json:"fingerprint"`
	KeyID       string    `json:"key_id"`
	Reason      string    `json:"reason"`
	Created     time.Time `json:"created"`
}

func (g grant) fields() alwaysFields {
	return alwaysFields{ProjectRoot: g.ProjectRoot, Tool: g.Tool, RuleID: g.RuleID, Fingerprint: g.Fingerprint,
		KeyID: g.KeyID, Reason: g.Reason, Created: g.Created}
}

func (g grant) valid() bool { return approvalsig.Valid(sigAlways, g.fields(), g.Sig) }

type grants struct {
	Version int     `json:"version"`
	Entries []grant `json:"entries"`
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s Store) check(sessionRef string) error {
	if s.Dir == "" {
		return errors.New("allow: no safety directory")
	}
	if !store.ValidSessionRef(sessionRef) {
		return fmt.Errorf("allow: session_ref %q is not canonical", sessionRef)
	}
	return nil
}

func (s Store) pendingDir() string { return filepath.Join(s.Dir, "pending") }

func (s Store) pendingPath(sessionRef string) string {
	return filepath.Join(s.pendingDir(), sessionRef+".json")
}

func (s Store) allowPath() string { return filepath.Join(s.Dir, AllowFile) }

// Decide answers an Enforce hit. A signed always grant for the same project,
// tool, rule, fingerprint and key lets it through; else a signed, live once
// grant for the same rule and attempt lets it through, and keeps doing so
// for the rest of the session; else the hit is blocked under its S-n, the
// one an earlier block of the same attempt got (Repeat). An unreadable allow
// file, and a record whose signature does not check, grant nothing, so the
// call is blocked and can still be allowed once. The new entry is signed;
// when the key is unavailable it is kept unsigned, the call is still
// blocked, and a reply to it is refused. On error the caller denies.
func (s Store) Decide(sessionRef string, a Attempt) (Decision, error) {
	if err := s.check(sessionRef); err != nil {
		return Decision{}, err
	}
	if a.Fingerprint != "" {
		if g, err := s.loadAllow(); err == nil && g.find(a) >= 0 {
			return Decision{Outcome: OutcomeAllowedAlways}, nil
		}
	}
	var out Decision
	err := s.withPending(sessionRef, func(p *pending) (bool, error) {
		changed := p.dropInvalid(sessionRef)
		if i := p.find(a.RuleID, a.Attempt); i >= 0 {
			e := &p.Entries[i]
			out.ID = "S-" + strconv.Itoa(e.ID)
			out.OccurrenceID = e.OccurrenceID
			if e.onceGranted(sessionRef, s.now(), s.ended(sessionRef)) {
				out.Outcome = OutcomeAllowedOnce
				return changed, nil
			}
			out.Outcome, out.Repeat = OutcomeBlocked, true
			if e.OccurrenceID == "" && a.OccurrenceID != "" {
				e.OccurrenceID, out.OccurrenceID = a.OccurrenceID, a.OccurrenceID
				return true, nil
			}
			return changed, nil
		}
		id := p.allocate()
		e := entry{ID: id, RuleID: a.RuleID, OccurrenceID: a.OccurrenceID, Attempt: a.Attempt, Fingerprint: a.Fingerprint,
			KeyID: a.KeyID, Tool: a.Tool, ProjectRoot: a.ProjectRoot, Summary: a.summary(), Created: s.now().UTC().Round(0)}
		e.Sig, _ = approvalsig.Seal(sigEntry, e.fields(sessionRef))
		p.Entries = append(p.Entries, e)
		out = Decision{Outcome: OutcomeBlocked, ID: "S-" + strconv.Itoa(id), OccurrenceID: a.OccurrenceID}
		return true, nil
	})
	return out, err
}

// summary is a's summary bounded to MaxSummary, or, when the caller gave
// none, the tool, rule and project root.
func (a Attempt) summary() string {
	sum := strings.Join(strings.Fields(a.Summary), " ")
	if sum == "" {
		sum = fmt.Sprintf("%s in %s (rule %s)", a.Tool, a.ProjectRoot, a.RuleID)
	}
	return truncate(sum, MaxSummary)
}

// truncate bounds s to n runes, marking a cut with an ellipsis.
func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// Apply carries out a parsed reply and returns the line to show the
// developer: a confirmation, or a usage line when the id is not pending in
// this session, an always has no reason, or the block can only be allowed
// once. The error is reserved for files that cannot be read or written,
// and for an always reply in a process that cannot confirm it: the error
// then wraps *approvalsig.NeedsConfirmation, and nothing was recorded.
func (s Store) Apply(sessionRef string, r Reply) (string, error) {
	a, err := s.ApplyReply(sessionRef, r)
	return a.Line, err
}

// Applied is what ApplyReply did: the line to show and, when a grant was
// recorded, the block it answered, which is what the reply's check label
// names.
type Applied struct {
	Line string
	// Granted is set when a once or always grant was recorded.
	Granted      bool
	RuleID       string
	Tool         string
	OccurrenceID string
	// Matched reports whether the block knew what it matched (it carried a
	// fingerprint). The safety gate keeps a fingerprint for every finding
	// but one it could not read, so a block without one is unknown.
	Matched bool
}

// ApplyReply is Apply, also reporting what was granted.
func (s Store) ApplyReply(sessionRef string, r Reply) (Applied, error) {
	if err := s.check(sessionRef); err != nil {
		return Applied{}, err
	}
	var line string
	var out Applied
	err := s.withPending(sessionRef, func(p *pending) (bool, error) {
		i, shared := p.byID(r.ID, sessionRef)
		if shared {
			line = fmt.Sprintf("OpenBox: %s names more than one block in this session's records, so it cannot be allowed. Nothing was recorded; retry the action to be asked again.", r.ID)
			return false, nil
		}
		if i < 0 {
			line = fmt.Sprintf("OpenBox: %s is not a pending safety block in this session. Reply allow S-n once or allow S-n always <reason> with the S-n the block named.", r.ID)
			return false, nil
		}
		e := &p.Entries[i]
		if err := approvalsig.Check(sigEntry, e.fields(sessionRef), e.Sig); err != nil {
			line = fmt.Sprintf("OpenBox: %s cannot be allowed: its record could not be checked (%v). Nothing was recorded; retry the action to be asked again.", r.ID, err)
			return false, nil
		}
		granted := Applied{Granted: true, RuleID: e.RuleID, Tool: e.Tool, OccurrenceID: e.OccurrenceID, Matched: e.Fingerprint != ""}
		switch {
		case r.Kind == KindOnce:
			until := s.now().Add(OnceLifetime).UTC().Round(0)
			sig, err := approvalsig.Seal(sigOnce, onceFields{e.fields(sessionRef), until})
			if err != nil {
				line = fmt.Sprintf("OpenBox: %s was not allowed: %v. Nothing was recorded; the action stays blocked.", r.ID, err)
				return false, nil
			}
			e.OnceUntil, e.OnceSig = until, sig
			line = fmt.Sprintf("OpenBox: %s (%s) is allowed for this exact call for the rest of this session; a changed call is asked again. Retry the action.", r.ID, e.RuleID)
			out = granted
			return true, nil
		case r.Reason == "":
			line = fmt.Sprintf("OpenBox: allow %s always needs a reason: allow %s always <reason>", r.ID, r.ID)
			return false, nil
		case e.Fingerprint == "":
			line = fmt.Sprintf("OpenBox: %s cannot be allowed always because the check could not tell what it matched; reply allow %s once.", r.ID, r.ID)
			return false, nil
		}
		g := grant{ProjectRoot: e.ProjectRoot, Tool: e.Tool, RuleID: e.RuleID, Fingerprint: e.Fingerprint,
			KeyID: e.KeyID, Reason: r.Reason, Created: s.now().UTC().Round(0)}
		// The developer confirms the entry's own summary, which its
		// signature covers: whatever id they typed, they see the call it
		// names.
		sig, err := approvalsig.SealConfirmed(sigAlways, g.fields(), alwaysSummary(*e))
		if errors.Is(err, approvalsig.ErrNeedsConfirmation) {
			return false, err
		}
		if err != nil {
			line = fmt.Sprintf("OpenBox: %s was not allowed: %v. Nothing was recorded; the action stays blocked.", r.ID, err)
			return false, nil
		}
		g.Sig = sig
		if err := s.addGrant(g); err != nil {
			return false, err
		}
		out = granted
		line = fmt.Sprintf("OpenBox: %s (%s) is allowed always for %s in %s; your reason is kept on this machine (%s). Retry the action.",
			r.ID, e.RuleID, e.Tool, e.ProjectRoot, s.allowPath())
		if fn := alwaysHook(e.RuleID); fn != nil {
			if err := fn(s.Dir, e.ProjectRoot, e.Fingerprint); err != nil {
				line += fmt.Sprintf(" (The change could not be marked trusted: %v. The always grant still lets this exact change through.)", err)
			}
		}
		return false, nil
	})
	if err != nil {
		return Applied{}, err
	}
	out.Line = line
	return out, nil
}

// alwaysSummary is what the developer confirms for an always grant of e.
func alwaysSummary(e entry) string {
	return "Allow always: " + e.Summary
}

// EndSession expires the session's ids and once grants: it removes the
// pending file and records when the session ended, so a once grant made
// before now counts as absent even in a pending file put back afterwards.
// End records older than OnceLifetime are removed: no once grant they
// could void is still live.
func (s Store) EndSession(sessionRef string) error {
	if err := s.check(sessionRef); err != nil {
		return err
	}
	now := s.now().UTC()
	if err := writeJSON(s.endedPath(sessionRef), ended{At: now}); err != nil {
		return err
	}
	s.pruneEnded(now)
	path := s.pendingPath(sessionRef)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("allow: %w", err)
	}
	if err := os.Remove(path + ".lock"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("allow: %w", err)
	}
	return nil
}

// ended is one session's end record.
type ended struct {
	At time.Time `json:"at"`
}

func (s Store) endedPath(sessionRef string) string {
	return filepath.Join(s.Dir, endedDir, sessionRef)
}

// ended is when the session last ended, or zero if it never did. An end
// record that cannot be read voids every once grant of the session, as if
// it ended now: a lost record only ever asks again.
func (s Store) ended(sessionRef string) time.Time {
	raw, err := os.ReadFile(s.endedPath(sessionRef))
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}
	}
	var e ended
	if err != nil || json.Unmarshal(raw, &e) != nil || e.At.IsZero() {
		return s.now().UTC()
	}
	return e.At
}

// pruneEnded removes end records older than OnceLifetime. It is best
// effort: a record left behind only voids grants that have expired.
func (s Store) pruneEnded(now time.Time) {
	dir := filepath.Join(s.Dir, endedDir)
	names, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, n := range names {
		path := filepath.Join(dir, n.Name())
		raw, err := os.ReadFile(path)
		var e ended
		if err != nil || json.Unmarshal(raw, &e) != nil || now.Sub(e.At) <= OnceLifetime {
			continue
		}
		_ = os.Remove(path)
	}
}

// withPending runs fn on the session's pending file under its lock and
// writes it back when fn reports a change. An unreadable pending file is
// started afresh: it only holds ids and once grants, and losing them blocks.
func (s Store) withPending(sessionRef string, fn func(*pending) (bool, error)) error {
	path := s.pendingPath(sessionRef)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("allow: %w", err)
	}
	unlock, err := lock(path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	p, err := s.loadPending(sessionRef)
	if err != nil {
		p = pending{}
	}
	changed, err := fn(&p)
	if err != nil || !changed {
		return err
	}
	return s.savePending(sessionRef, p)
}

func (s Store) loadPending(sessionRef string) (pending, error) {
	var p pending
	raw, err := os.ReadFile(s.pendingPath(sessionRef))
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return pending{}, err
	}
	return p, nil
}

func (s Store) savePending(sessionRef string, p pending) error {
	return writeJSON(s.pendingPath(sessionRef), p)
}

func (s Store) loadAllow() (grants, error) {
	g := grants{Version: FileVersion}
	raw, err := os.ReadFile(s.allowPath())
	if errors.Is(err, fs.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return g, fmt.Errorf("allow: %w", err)
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return grants{}, fmt.Errorf("allow: %s: %w", s.allowPath(), err)
	}
	return g, nil
}

// addGrant writes g under the allow file's lock, replacing a grant with the
// same key. A file that cannot be read is left untouched and is an error.
func (s Store) addGrant(g grant) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("allow: %w", err)
	}
	unlock, err := lock(s.allowPath() + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	all, err := s.loadAllow()
	if err != nil {
		return err
	}
	if all.Version != FileVersion {
		// Grants from before signing never count, so nothing is lost.
		all = grants{Version: FileVersion}
	}
	if i := all.slot(g); i >= 0 {
		all.Entries[i] = g
	} else {
		all.Entries = append(all.Entries, g)
	}
	all.Version = FileVersion
	return writeJSON(s.allowPath(), all)
}

// find is the index of the always grant for a's project, tool, rule,
// fingerprint and key, or -1. Only a grant whose signature checks counts,
// and only in a file of the signed version.
func (g grants) find(a Attempt) int {
	if g.Version != FileVersion {
		return -1
	}
	for i, e := range g.Entries {
		if e.ProjectRoot == a.ProjectRoot && e.Tool == a.Tool && e.RuleID == a.RuleID &&
			e.Fingerprint == a.Fingerprint && e.KeyID == a.KeyID && e.valid() {
			return i
		}
	}
	return -1
}

// slot is the index of the grant with g's key, signed or not, which a new
// grant for that key replaces.
func (g grants) slot(n grant) int {
	for i, e := range g.Entries {
		if e.ProjectRoot == n.ProjectRoot && e.Tool == n.Tool && e.RuleID == n.RuleID &&
			e.Fingerprint == n.Fingerprint && e.KeyID == n.KeyID {
			return i
		}
	}
	return -1
}

// dropInvalid removes the entries the gate did not record in this session
// (unsigned, edited, or copied from another session) and every entry whose
// id another remaining entry also holds: a reply to that id could not tell
// which block it answers. They are absent, so a retry of their call is
// blocked under a new id. It reports a change.
func (p *pending) dropInvalid(sessionRef string) bool {
	n := len(p.Entries)
	p.Entries = slices.DeleteFunc(p.Entries, func(e entry) bool {
		err := approvalsig.Check(sigEntry, e.fields(sessionRef), e.Sig)
		// With the key unreachable nothing checks and nothing can be
		// granted; the entries stay, as ids, until it is back.
		return err != nil && !errors.Is(err, approvalsig.ErrUnavailable)
	})
	holders := make(map[int]int, len(p.Entries))
	for _, e := range p.Entries {
		holders[e.ID]++
	}
	p.Entries = slices.DeleteFunc(p.Entries, func(e entry) bool { return holders[e.ID] > 1 })
	return len(p.Entries) != n
}

func (p *pending) find(ruleID, attempt string) int {
	for i, e := range p.Entries {
		if e.RuleID == ruleID && e.Attempt == attempt {
			return i
		}
	}
	return -1
}

// byID is the index of the entry a reply's id names, or -1 when no entry
// holds it. Of several entries with the id, the one whose signature checks
// in this session is named; when more than one checks, shared is set and
// the id names no entry: the reply grants nothing. When none checks, the
// first is returned, so the caller reports why it does not.
func (p *pending) byID(id, sessionRef string) (i int, shared bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "S-"))
	if err != nil {
		return -1, false
	}
	first, signed := -1, -1
	for j, e := range p.Entries {
		if e.ID != n {
			continue
		}
		if first < 0 {
			first = j
		}
		if !e.valid(sessionRef) {
			continue
		}
		if signed >= 0 {
			return -1, true
		}
		signed = j
	}
	if signed >= 0 {
		return signed, false
	}
	return first, false
}

// allocate returns the id above every id issued in the session, so an id
// that was removed (an edited entry dropped, an entry evicted) is not
// issued again for another call. Past MaxID the space wraps: it returns
// the lowest free id and, when all MaxID are taken, evicts the oldest entry
// that holds no once grant (the oldest of all when every entry holds one)
// and reuses its id.
func (p *pending) allocate() int {
	used := make(map[int]bool, len(p.Entries))
	p.Issued = max(p.Issued, 0)
	for _, e := range p.Entries {
		used[e.ID] = true
		p.Issued = max(p.Issued, e.ID)
	}
	if p.Issued < MaxID {
		p.Issued++
		return p.Issued
	}
	for n := 1; n <= MaxID; n++ {
		if !used[n] {
			return n
		}
	}
	victim := -1
	for i, e := range p.Entries {
		if e.OnceSig != "" {
			continue
		}
		if victim < 0 || e.Created.Before(p.Entries[victim].Created) {
			victim = i
		}
	}
	if victim < 0 {
		for i, e := range p.Entries {
			if victim < 0 || e.Created.Before(p.Entries[victim].Created) {
				victim = i
			}
		}
	}
	id := p.Entries[victim].ID
	p.Entries = append(p.Entries[:victim], p.Entries[victim+1:]...)
	return id
}

func writeJSON(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("allow: encode %s: %w", filepath.Base(path), err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("allow: %w", err)
	}
	if err := atomicfile.Write(path, raw, 0o600); err != nil {
		return fmt.Errorf("allow: write %s: %w", path, err)
	}
	return nil
}

// lock takes an exclusive flock on path, waiting up to lockWait.
func lock(path string) (func(), error) {
	l := flock.New(path, flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	ok, err := l.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil || !ok {
		if err == nil {
			err = errors.New("timed out")
		}
		return nil, fmt.Errorf("allow: lock %s: %v", path, err)
	}
	return func() { _ = l.Unlock() }, nil
}
