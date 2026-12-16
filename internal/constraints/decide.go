package constraints

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// On-timeout policies: what an unavailable check does.
const (
	OnTimeoutAcknowledge = "acknowledge"
	OnTimeoutAllow       = "allow"
)

// Latch passes every violation of one constraint for the rest of the
// session: the developer's `exception` to a violation.
type Latch struct {
	ConstraintUID string `json:"constraint_uid"`
	// Revision is the constraint revision the exception was made for; a
	// changed constraint is checked again.
	Revision int       `json:"revision"`
	Reason   string    `json:"reason"`
	At       time.Time `json:"at"`
	// Sig signs the latch for its session when the developer's answer was
	// accepted (grantsig.go); a latch whose signature does not check
	// passes nothing.
	Sig string `json:"sig,omitempty"`
}

// Suppression passes one match of one constraint in one file: the
// developer's `wrong` on a violation. Keyed by the constraint uid, the
// canonical path and the match fingerprint, never by the display id.
type Suppression struct {
	ConstraintUID string `json:"constraint_uid"`
	// Revision and CheckKind bind the suppression to the exact check the
	// developer called wrong: a new revision or another kind of check of
	// the same constraint is checked again.
	Revision    int       `json:"revision"`
	CheckKind   string    `json:"check_kind"`
	Path        string    `json:"path"`
	Fingerprint string    `json:"fingerprint"`
	Reason      string    `json:"reason"`
	At          time.Time `json:"at"`
	// Sig signs the suppression for its session (grantsig.go).
	Sig string `json:"sig,omitempty"`
}

// Override lets one exact call (its attempt fingerprint: tool, payload and
// working directory) through one constraint whose check could not run, for
// the rest of the session: the developer's `exception` to an unavailable
// result. A call that differs in any way is asked again.
type Override struct {
	Attempt       string    `json:"attempt"`
	ConstraintUID string    `json:"constraint_uid"`
	Reason        string    `json:"reason"`
	At            time.Time `json:"at"`
	// Sig signs the override for its session (grantsig.go).
	Sig string `json:"sig,omitempty"`
}

// PendingFinding is one constraint's open finding from the last denial, the
// thing an ack answers. Matches are every (path, fingerprint) the denial
// quoted; Attempt is the denied action's fingerprint.
type PendingFinding struct {
	OccurrenceID  string         `json:"occurrence_id,omitempty"`
	ID            string         `json:"id"`
	ConstraintUID string         `json:"constraint_uid"`
	Revision      int            `json:"revision"`
	Result        string         `json:"result"`
	Attempt       string         `json:"attempt"`
	Matches       []PendingMatch `json:"matches,omitempty"`
	At            time.Time      `json:"at"`
}

// PendingMatch is one quoted match of a pending finding.
type PendingMatch struct {
	Path        string `json:"path,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Match       string `json:"match,omitempty"`
}

// Attempt identifies one tool call. ID is the harness's tool_use_id when
// it has one, else Fingerprint; Fingerprint is always sha256 of the tool
// name, its canonical input and the working directory, so the agent's
// retry of the same action (which gets a new tool_use_id) has the same
// fingerprint, and any difference in the payload or the directory does
// not. A developer's answer is keyed by it: the same payload is never
// asked twice in a session, and a changed one is asked again.
type Attempt struct {
	ID          string
	Fingerprint string
}

// NewAttempt identifies a tool call made in the working directory cwd.
func NewAttempt(toolName string, input json.RawMessage, cwd, toolUseID string) Attempt {
	h := sha256.New()
	h.Write([]byte(toolName))
	h.Write([]byte{0})
	h.Write(canonicalInput(input))
	h.Write([]byte{0})
	if cwd != "" {
		h.Write([]byte(filepath.Clean(cwd)))
	}
	fp := hex.EncodeToString(h.Sum(nil))
	id := strings.TrimSpace(toolUseID)
	if id == "" {
		id = fp
	}
	return Attempt{ID: id, Fingerprint: fp}
}

// canonicalInput is the input with object keys sorted and insignificant
// whitespace removed; input that does not parse is used as it is.
func canonicalInput(input json.RawMessage) []byte {
	// Decoding replaces invalid UTF-8 with U+FFFD, which would make
	// different payloads one: such input is kept byte for byte.
	if !utf8.Valid(input) {
		return input
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(input))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return input
	}
	out, err := json.Marshal(v)
	if err != nil {
		return input
	}
	return out
}

// FindingID is hex(sha256(attempt|uid|revision))[:16]: one finding per
// attempt and constraint revision.
func FindingID(attemptID, uid string, revision int) string {
	sum := sha256.Sum256([]byte(attemptID + "|" + uid + "|" + strconv.Itoa(revision)))
	return hex.EncodeToString(sum[:])[:16]
}

// Decision is the local verdict on one tool call. Findings are the open
// ones (each denies); Passed are the ones the check found and the
// developer's earlier answers let through (latched, suppressed,
// overridden) or the on-timeout policy allowed, kept for the trace. Deny
// is true when any finding is open; Reason is then the deny text.
type Decision struct {
	Findings []Finding
	Passed   []Finding
	// Notifications are detected findings from extracted constraints which
	// the configured action sends to the agent instead of denying.
	Notifications []Finding
	Deny          bool
	Reason        string

	protection bool
	attempt    Attempt
	overrides  []int // indexes into State.Overrides this decision used
	texts      map[string]Constraint
	inferred   map[string]bool
}

// HasActiveChecks reports whether any active constraint has a check that
// can deny; without one the local gate has nothing to do.
func HasActiveChecks(s State) bool {
	if ActiveProtectionCount(s) > 0 {
		return true
	}
	for _, c := range active(s) {
		if c.Check != nil && c.Check.Enforcing() {
			return true
		}
	}
	return false
}

// Decide runs every active enforcing check on the changes and applies the
// developer's earlier answers. Every check runs on every attempt: a latch
// or suppression decides what a finding means, never whether the check
// runs. It reads s and changes nothing; Record writes what it decided.
func Decide(s State, changes []FileChange, a Attempt) Decision {
	return (MCPEffect{Changes: changes}).Decide(s, a)
}

// Decide runs the applicable local policies for the call. Uncertain MCP
// targets are visible to protection and unavailable-coverage handling.
func (e MCPEffect) Decide(s State, a Attempt) Decision {
	if findings := CheckProtection(s, e.ProtectionChanges()); len(findings) > 0 {
		return Decision{Deny: true, Findings: findings, Reason: ProtectionDenyText(findings), protection: true}
	}
	changes := e.PolicyChanges()
	d := Decision{attempt: a, texts: map[string]Constraint{}, inferred: map[string]bool{}}
	if len(changes) == 0 {
		return d
	}
	usedOverride := map[int]bool{}
	for _, c := range s.Extracted.Constraints {
		d.inferred[c.UID] = true
	}
	for _, c := range active(s) {
		if c.Check == nil || !c.Check.Enforcing() {
			continue
		}
		d.texts[c.UID] = c
		id := FindingID(a.ID, c.UID, c.Revision)
		seen := map[string]bool{}
		for _, fc := range changes {
			var raw []Finding
			switch c.Check.Kind {
			case KindPathScope:
				var permissions []Constraint
				if d.inferred[c.UID] {
					permissions = s.Accepted.Constraints
				}
				raw = checkPath(*c.Check, fc, permissions)
			case KindDesignTokens:
				raw = CheckTokens(*c.Check, fc)
			}
			for _, f := range raw {
				key := f.Result + "\x00" + f.Path + "\x00" + f.Fingerprint
				if seen[key] {
					continue
				}
				seen[key] = true
				f.ID, f.ConstraintUID, f.DisplayID = id, c.UID, c.ID
				switch f.Result {
				case ResultViolation:
					switch {
					case suppressed(s, c.UID, c.Revision, c.Check.Kind, f.Path, f.Fingerprint):
						f.Result = ResultSuppressed
						d.Passed = append(d.Passed, f)
					case latched(s, c.UID, c.Revision):
						f.Reason = "latched: the developer made an exception for this session"
						d.Passed = append(d.Passed, f)
					default:
						d.Findings = append(d.Findings, f)
					}
				case ResultUnavailable:
					if i := overrideFor(s, a.Fingerprint, c.UID); i >= 0 {
						usedOverride[i] = true
						f.Reason = OverriddenPrefix + f.Reason
						d.Passed = append(d.Passed, f)
						continue
					}
					// A check that could not read the call is a silent
					// note (check.Act), never a question.
					f.Reason = "not checked: " + f.Reason
					d.Passed = append(d.Passed, f)
				}
			}
		}
	}
	d.Deny = len(d.Findings) > 0
	if d.Deny {
		d.Reason = d.denyText()
	}
	// The overrides a pass used (UsesOverride).
	for i := range usedOverride {
		d.overrides = append(d.overrides, i)
	}
	slices.Sort(d.overrides)
	return d
}

// NotifyExtracted changes only the response to model-extracted findings.
// Explicitly authored and unknown-source constraints keep their denials.
func (d *Decision) NotifyExtracted() {
	if d.protection {
		return
	}
	var blocking []Finding
	for _, f := range d.Findings {
		if d.inferred[f.ConstraintUID] {
			d.Notifications = append(d.Notifications, f)
		} else {
			blocking = append(blocking, f)
		}
	}
	d.Findings = blocking
	d.Deny = len(blocking) > 0
	d.Reason = ""
	if d.Deny {
		d.Reason = d.denyText()
	}
}

// NotifyAll keeps the finding details while applying warning-only policy.
func (d *Decision) NotifyAll() {
	d.Notifications = append(d.Notifications, d.Findings...)
	d.Findings, d.Deny, d.Reason = nil, false, ""
}

// NotificationText preserves the evidence and its uncertainty for the agent.
func (d Decision) NotificationText() string {
	var b strings.Builder
	for i, f := range d.Notifications {
		if i == maxQuotedMatches {
			fmt.Fprintf(&b, "\nAnd %d more local findings.", len(d.Notifications)-i)
			break
		}
		c := d.texts[f.ConstraintUID]
		if f.Result == ResultUnavailable {
			fmt.Fprintf(&b, "\nExtracted constraint %s %q could not be checked: %s.", c.ID, c.Text, f.Reason)
		} else {
			fmt.Fprintf(&b, "\nPossible violation of extracted constraint %s %q: %s.", c.ID, c.Text, describeMatch(c, f))
		}
	}
	return strings.TrimSpace(b.String())
}

// Record writes what d decided into s: on a denial, the open finding of
// each denying constraint becomes its Pending entry. An override a pass
// used is kept: it answers that exact call for the session. s must be the
// state d was decided on.
func (d Decision) Record(s *State, now time.Time) {
	if d.protection {
		return
	}
	for _, f := range d.Notifications {
		delete(s.Pending, f.DisplayID)
	}
	if !d.Deny {
		return
	}
	if s.Pending == nil {
		s.Pending = map[string]PendingFinding{}
	}
	byID := map[string]*PendingFinding{}
	var order []string
	for _, f := range d.Findings {
		p, ok := byID[f.DisplayID]
		if !ok {
			c := d.texts[f.ConstraintUID]
			p = &PendingFinding{ID: f.ID, ConstraintUID: f.ConstraintUID, Revision: c.Revision,
				Result: f.Result, Attempt: d.attempt.Fingerprint, At: now}
			byID[f.DisplayID] = p
			order = append(order, f.DisplayID)
		}
		// A constraint with both a violation and an unavailable result in
		// one action is answered as a violation: `exception` latches it,
		// which passes both.
		if f.Result == ResultViolation {
			p.Result = ResultViolation
		}
		p.Matches = append(p.Matches, PendingMatch{Path: f.Path, Fingerprint: f.Fingerprint, Match: f.Match})
	}
	for _, id := range order {
		s.Pending[id] = *byID[id]
	}
}

// suppressed reports whether the developer called this match wrong: a
// suppression whose signature checks for this session.
func suppressed(s State, uid string, rev int, kind, path, fp string) bool {
	for _, x := range s.Suppressions {
		if x.ConstraintUID == uid && x.Revision == rev && x.CheckKind == kind && x.Path == path && x.Fingerprint == fp && x.valid(s) {
			return true
		}
	}
	return false
}

// latched reports whether the developer made an exception for this
// constraint revision: a latch whose signature checks for this session.
func latched(s State, uid string, rev int) bool {
	for _, l := range s.Latches {
		if l.ConstraintUID == uid && l.Revision == rev && l.valid(s) {
			return true
		}
	}
	return false
}

// OverriddenPrefix starts the reason of a finding an override let through.
const OverriddenPrefix = "allowed for this exact call: "

// overrideFor is the index of the developer's override of this exact call
// through constraint uid, signed for this session, or -1.
func overrideFor(s State, attempt, uid string) int {
	for i, o := range s.Overrides {
		if o.Attempt == attempt && o.ConstraintUID == uid && o.valid(s) {
			return i
		}
	}
	return -1
}

// maxQuotedMatches bounds how many matches one deny line names.
const maxQuotedMatches = 3

// denyText is the deny reason: one line per denying constraint, quoting the
// constraint and what it matched, then the replies the developer can type.
func (d Decision) denyText() string {
	var b strings.Builder
	b.WriteString("OpenBox blocked this change locally:")
	type line struct {
		c       Constraint
		matches []string
		unavail bool
		violate bool
	}
	var lines []*line
	byID := map[string]*line{}
	for _, f := range d.Findings {
		l, ok := byID[f.DisplayID]
		if !ok {
			l = &line{c: d.texts[f.ConstraintUID]}
			byID[f.DisplayID] = l
			lines = append(lines, l)
		}
		switch f.Result {
		case ResultViolation:
			l.violate = true
			l.matches = append(l.matches, describeMatch(l.c, f))
		case ResultUnavailable:
			if !l.unavail {
				l.unavail = true
				l.matches = append(l.matches, "could not be checked: "+orDefault(f.Reason, "the change could not be read"))
			}
		}
	}
	var ids []string
	anyViolation := false
	for _, l := range lines {
		ids = append(ids, l.c.ID)
		anyViolation = anyViolation || l.violate
		shown := l.matches
		more := ""
		if len(shown) > maxQuotedMatches {
			more = fmt.Sprintf(" and %d more", len(shown)-maxQuotedMatches)
			shown = shown[:maxQuotedMatches]
		}
		fmt.Fprintf(&b, "\n%s %q (%s) — %s%s", l.c.ID, l.c.Text, provenance(l.c), strings.Join(shown, "; "), more)
	}
	list := strings.Join(ids, " ")
	if anyViolation {
		fmt.Fprintf(&b, "\nReply: ack %s exception <reason> | ack %s wrong <reason>", list, list)
	} else {
		fmt.Fprintf(&b, "\nReply: ack %s exception <reason> (lets this one action through once)", list)
	}
	b.WriteString("\nOnly the developer can reply; proposed checks enforce until changed with `openbox session constraint check`.")
	return b.String()
}

func describeMatch(c Constraint, f Finding) string {
	if f.Kind == KindDesignTokens {
		where := relativeTo(f.Path, Canonical(c.Check.Root))
		if where == "" {
			where = f.Path
		}
		return f.Match + " in " + where
	}
	return f.Match
}

func provenance(c Constraint) string {
	who := "your instruction"
	if c.Source == SourceCLI {
		who = "added by you"
	}
	return who + ", " + c.Check.Status + " check"
}
