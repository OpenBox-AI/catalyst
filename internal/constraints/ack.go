package constraints

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Acknowledgement kinds.
const (
	AckException = "exception"
	AckWrong     = "wrong"
)

// MaxAckReason bounds an acknowledgement reason, in runes.
const MaxAckReason = 500

// ackPattern is a whole prompt that is an acknowledgement. The keyword,
// the ids and the kind are matched in any case.
var ackPattern = regexp.MustCompile(`(?i)^\s*ack\s+((?:C-\d{1,3}[\s,]+)+)(exception|wrong)\s+(\S.{0,499})$`)

var ackIDPattern = regexp.MustCompile(`(?i)C-\d{1,3}`)

// ackAttemptPattern is any prompt that starts like an acknowledgement: ack,
// then a C-n id, drift or reuse, in any case.
var ackAttemptPattern = regexp.MustCompile(`(?i)^\s*ack\s+(?:c-\d+|drift|reuse)\b`)

// LooksLikeAck reports whether a prompt starts like an acknowledgement,
// whether or not it parses. Such a prompt is always consumed on this Mac:
// one that does not parse gets AckUsage, never the model or OpenBox.
func LooksLikeAck(prompt string) bool { return ackAttemptPattern.MatchString(prompt) }

// AckUsage is the one line answering a prompt that looks like an
// acknowledgement but does not parse: the accepted forms.
func AckUsage(prompt string) string {
	const tail = " (reason required, up to 500 characters); nothing was recorded or sent"
	m := strings.ToLower(strings.Join(strings.Fields(prompt), " "))
	switch {
	case strings.HasPrefix(m, "ack drift"):
		return "OpenBox: not understood. Reply: ack drift [question ID] once|exception|task|wrong|decline <reason>" + tail
	case strings.HasPrefix(m, "ack reuse"):
		return "OpenBox: not understood. Reply: ack reuse exception|wrong <reason>" + tail
	}
	return "OpenBox: not understood. Reply: ack C-n [C-m ...] exception|wrong <reason>" + tail
}

// joinAckLines is the prompt as one line: each line trimmed, blank lines
// dropped, the rest joined by one space, so a reason typed over several
// lines is one reason.
func joinAckLines(prompt string) string {
	var parts []string
	for _, l := range strings.Split(prompt, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			parts = append(parts, l)
		}
	}
	return strings.Join(parts, " ")
}

// ParseAck reads a prompt of the form `ack C-2 C-3 exception <reason>` (or
// `wrong`), in any case and over any number of lines. ids are upper-cased
// and de-duplicated in order; a reason wrapped in one pair of quotes loses
// them. Anything else, including a missing reason or one over
// MaxAckReason, is not an acknowledgement.
func ParseAck(prompt string) (ids []string, kind, reason string, ok bool) {
	m := ackPattern.FindStringSubmatch(joinAckLines(prompt))
	if m == nil {
		return nil, "", "", false
	}
	seen := map[string]bool{}
	for _, id := range ackIDPattern.FindAllString(m[1], -1) {
		id = strings.ToUpper(id)
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	reason = unquoteReason(strings.TrimSpace(m[3]))
	if reason == "" {
		return nil, "", "", false
	}
	return ids, strings.ToLower(m[2]), reason, true
}

func unquoteReason(s string) string {
	if len(s) >= 2 {
		if q := s[0]; (q == '"' || q == '\'') && s[len(s)-1] == q {
			return strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

// ErrUnknownConstraint is returned by ApplyAck when an id names no active
// constraint of the session; the hook still consumes such a prompt.
var ErrUnknownConstraint = errors.New("no such active constraint")

// AckResult is what one acknowledgement did, per id, and the line shown to
// the developer.
type AckResult struct {
	Latched    []string // exception on a violation: passes for the session
	Suppressed []string // wrong on a violation: those matches pass from now on
	Overridden []string // exception on an unavailable check: that one action passes once
	Refused    []string // wrong on an unavailable check: nothing was checked
	NotPending []string // nothing pending for the id: nothing changed
	Line       string
}

// ApplyAck applies an acknowledgement to the session's pending findings, as
// the transition table says: exception on a violation latches the
// constraint, wrong on a violation suppresses exactly the quoted matches,
// exception on an unavailable result overrides that one action once, wrong
// on an unavailable result is refused. reason must already be redacted; it
// is stored on this Mac only. Every id must name an active constraint or
// nothing is applied and ErrUnknownConstraint is returned. Every latch,
// suppression and override is lasting: they are signed together for the
// session after the developer's out-of-band confirmation of what the answer
// grants. In a process that cannot confirm (a hook) the error wraps
// *approvalsig.NeedsConfirmation and nothing is applied; when they cannot
// be signed (the key is unavailable, the developer declined) nothing is
// applied and the error says so.
func ApplyAck(scope Scope, ids []string, kind, reason string) (AckResult, error) {
	var r AckResult
	if kind != AckException && kind != AckWrong {
		return r, fmt.Errorf("acknowledgement kind %q is not exception or wrong", kind)
	}
	if len(ids) == 0 {
		return r, errors.New("an acknowledgement needs at least one constraint id")
	}
	reason = truncateRunes(strings.TrimSpace(reason), MaxAckReason)
	if reason == "" {
		return r, errors.New("an acknowledgement needs a reason")
	}
	_, err := Update(scope, func(s *State) error {
		r = AckResult{}
		byID := map[string]Constraint{}
		for _, c := range active(*s) {
			byID[c.ID] = c
		}
		var unknown []string
		for _, id := range ids {
			if _, ok := byID[id]; !ok {
				unknown = append(unknown, id)
			}
		}
		if len(unknown) > 0 {
			return fmt.Errorf("%w: %s", ErrUnknownConstraint, strings.Join(unknown, ", "))
		}
		now := time.Now().UTC().Round(0)
		// The answer's grants are queued unsigned and signed together after
		// one confirmation; a failure aborts the whole update, so nothing of
		// the answer is recorded.
		var (
			labels  []PendingFinding
			seal    answerSeal
			granted []string
			queued  = map[string]bool{}
		)
		for _, id := range ids {
			c := byID[id]
			p, ok := s.Pending[id]
			// A finding for an earlier revision of the constraint is stale:
			// the check that produced it is no longer the one enforced.
			if !ok || p.ConstraintUID != c.UID || p.Revision != c.Revision {
				r.NotPending = append(r.NotPending, id)
				continue
			}
			switch {
			case p.Result == ResultViolation && kind == AckException:
				if !latched(*s, c.UID, c.Revision) {
					l := Latch{ConstraintUID: c.UID, Revision: c.Revision, Reason: reason, At: now}
					i := len(s.Latches)
					s.Latches = append(s.Latches, l)
					seal.add(sigLatch, l.fields(*s), func(sig string) { s.Latches[i].Sig = sig })
					granted = append(granted, id+" "+quoted(c.Text)+" as an exception for this session")
				}
				r.Latched = append(r.Latched, id)
			case p.Result == ResultViolation && kind == AckWrong:
				kind := ""
				if c.Check != nil {
					kind = c.Check.Kind
				}
				n := 0
				for _, m := range p.Matches {
					key := strings.Join([]string{c.UID, strconv.Itoa(c.Revision), kind, m.Path, m.Fingerprint}, "\x00")
					if queued[key] || suppressed(*s, c.UID, c.Revision, kind, m.Path, m.Fingerprint) {
						continue
					}
					queued[key] = true
					x := Suppression{ConstraintUID: c.UID, Revision: c.Revision,
						CheckKind: kind, Path: m.Path, Fingerprint: m.Fingerprint, Reason: reason, At: now}
					i := len(s.Suppressions)
					s.Suppressions = append(s.Suppressions, x)
					seal.add(sigSuppression, x.fields(*s), func(sig string) { s.Suppressions[i].Sig = sig })
					n++
				}
				if n > 0 {
					granted = append(granted, fmt.Sprintf("%s %s as wrong: its %d quoted match(es) pass from now on", id, quoted(c.Text), n))
				}
				r.Suppressed = append(r.Suppressed, id)
			case p.Result == ResultUnavailable && kind == AckException:
				if overrideFor(*s, p.Attempt, c.UID) < 0 {
					o := Override{Attempt: p.Attempt, ConstraintUID: c.UID, Reason: reason, At: now}
					i := len(s.Overrides)
					s.Overrides = append(s.Overrides, o)
					seal.add(sigOverride, o.fields(*s), func(sig string) { s.Overrides[i].Sig = sig })
					granted = append(granted, id+" "+quoted(c.Text)+" as an exception for the call that could not be checked, for this session")
				}
				r.Overridden = append(r.Overridden, id)
			default: // wrong on unavailable: nothing was checked to be wrong
				r.Refused = append(r.Refused, id)
				continue
			}
			labels = append(labels, p)
			delete(s.Pending, id)
		}
		if err := seal.seal("Acknowledge " + strings.Join(granted, "; ")); err != nil {
			return err
		}
		if len(s.Pending) == 0 {
			s.Pending = nil
		}
		for _, p := range labels {
			emitConstraintLabel(*s, p, kind)
		}
		return nil
	})
	if err != nil {
		return AckResult{}, err
	}
	r.Line = r.render()
	return r, nil
}

// render is the one line the developer sees.
func (r AckResult) render() string {
	var parts []string
	if len(r.Latched) > 0 {
		parts = append(parts, "acknowledged "+strings.Join(r.Latched, ", ")+" (exception for this session)")
	}
	if len(r.Suppressed) > 0 {
		parts = append(parts, "acknowledged "+strings.Join(r.Suppressed, ", ")+" (marked wrong: the quoted matches pass from now on)")
	}
	if len(r.Overridden) > 0 {
		parts = append(parts, "acknowledged "+strings.Join(r.Overridden, ", ")+" (exception for that exact call, for the rest of this session)")
	}
	if len(r.Refused) > 0 {
		parts = append(parts, "not acknowledged "+strings.Join(r.Refused, ", ")+": nothing was checked; reply exception for this action")
	}
	if len(r.NotPending) > 0 {
		parts = append(parts, strings.Join(r.NotPending, ", ")+" had nothing pending; nothing was latched")
	}
	line := "OpenBox: " + strings.Join(parts, "; ")
	if len(r.Latched)+len(r.Suppressed)+len(r.Overridden) > 0 {
		line += "; ask the agent to retry"
	}
	return line
}

// driftAckPattern and reuseAckPattern are the whole-prompt answers to a
// drift question (`ack drift once|exception|task|wrong <text>`) and to a
// judged reuse question (`ack reuse exception|wrong <reason>`). Neither can
// match ackPattern, which needs a C-n id.
var (
	driftAckPattern = regexp.MustCompile(`(?i)^\s*ack\s+drift\s+(?:(D-[0-9A-F]{16})\s+)?(once|exception|task|wrong|decline)\s+(\S.*)$`)
	reuseAckPattern = regexp.MustCompile(`(?i)^\s*ack\s+reuse\s+(exception|wrong)\s+(\S.{0,499})$`)
)

// ParseDriftAck reads `ack drift <form> <text>`; the text (a reason, or the
// new direction for task) is required and loses one pair of quotes.
func ParseDriftAck(prompt string) (form, text string, ok bool) {
	_, form, text, problem := ParseDriftReply(prompt)
	return form, text, problem == ""
}

// ParseDriftReply reads a private drift reply with an optional question ID.
// Its problem identifies an invalid form or an overlong reason.
func ParseDriftReply(prompt string) (id, form, reason, problem string) {
	m := driftAckPattern.FindStringSubmatch(joinAckLines(prompt))
	if m == nil {
		return "", "", "", DriftInvalid
	}
	reason = unquoteReason(strings.TrimSpace(m[3]))
	if reason == "" {
		return "", "", "", DriftInvalid
	}
	if utf8.RuneCountInString(reason) > MaxAckReason {
		return "", "", "", DriftTooLong
	}
	return strings.ToUpper(m[1]), strings.ToLower(m[2]), reason, ""
}

// ParseReuseAck reads `ack reuse exception|wrong <reason>`.
func ParseReuseAck(prompt string) (kind, reason string, ok bool) {
	return parseFormAck(reuseAckPattern, prompt)
}

func parseFormAck(re *regexp.Regexp, prompt string) (string, string, bool) {
	m := re.FindStringSubmatch(joinAckLines(prompt))
	if m == nil {
		return "", "", false
	}
	text := unquoteReason(strings.TrimSpace(m[2]))
	if text == "" {
		return "", "", false
	}
	return strings.ToLower(m[1]), text, true
}
