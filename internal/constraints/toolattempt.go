package constraints

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"time"
)

var ErrAttemptUnavailable = errors.New("tool attempt state is unavailable")

// Terminal IDs need only their digest to prevent delayed preflight replay.
const maxTerminalToolAttempts = 4096

type AttemptPhase string

const (
	AttemptProposed   AttemptPhase = "proposed"
	AttemptAuthorized AttemptPhase = "authorized"
	AttemptUnresolved AttemptPhase = "unresolved"
	AttemptRefused    AttemptPhase = "refused"
	AttemptConfirmed  AttemptPhase = "confirmed"
)

// ToolAttempt binds one hook action to its original goal. The tool arguments
// are never kept here.
type ToolAttempt struct {
	Owner          string       `json:"owner,omitempty"`
	Fingerprint    string       `json:"fingerprint"`
	PromptRevision int          `json:"prompt_revision,omitempty"`
	Revision       int          `json:"revision,omitempty"`
	Segment        int          `json:"segment,omitempty"`
	Phase          AttemptPhase `json:"phase"`
	// Paths continue to count against admission while their effects are unknown.
	ActionKey   string              `json:"action_key,omitempty"`
	Paths       []string            `json:"paths,omitempty"`
	Deferred    []string            `json:"deferred,omitempty"`
	Rechecked   []string            `json:"rechecked,omitempty"`
	DriftGrants []DriftConfirmation `json:"drift_grants,omitempty"`
	AskGrants   []string            `json:"ask_grants,omitempty"`
	Dispatched  bool                `json:"dispatched,omitempty"`
	Unknown     bool                `json:"unknown,omitempty"`
}

func attemptMatches(a ToolAttempt, s State, fingerprint string) bool {
	return a.Fingerprint == fingerprint && a.PromptRevision == s.PromptRevision && a.Revision == s.EffectiveGoal().Revision && a.Segment == s.Drift.Segment
}

// ProposeToolAttempt runs under the same session lock as the budget decision.
func ProposeToolAttempt(s *State, key, owner, fingerprint string) (ToolAttempt, error) {
	if key == "" || owner == "" || fingerprint == "" || s.Recovery != nil {
		return ToolAttempt{}, ErrAttemptUnavailable
	}
	if a, ok := s.ToolAttempts[key]; ok {
		if a.Owner != owner || a.Phase != AttemptProposed || !attemptMatches(a, *s, fingerprint) {
			return ToolAttempt{}, ErrAttemptUnavailable
		}
		return a, nil
	}
	if s.ToolAttemptHistoryGap || slices.Contains(s.TerminalToolAttempts, key) {
		return ToolAttempt{}, ErrAttemptUnavailable
	}
	return ToolAttempt{Owner: owner, Fingerprint: fingerprint, PromptRevision: s.PromptRevision, Revision: s.EffectiveGoal().Revision, Segment: s.Drift.Segment, Phase: AttemptProposed}, nil
}

func PutToolAttempt(s *State, key string, a ToolAttempt) {
	if s.ToolAttempts == nil {
		s.ToolAttempts = make(map[string]ToolAttempt)
	}
	s.ToolAttempts[key] = a
}

// ReserveDriftEffects stages paths and deferred state without claiming the
// provider executed the call. Exact budget evaluation includes this row.
func ReserveDriftEffects(s *State, a *ToolAttempt, r DriftResult, coverageUnknown bool) {
	a.ActionKey = r.ActionKey
	a.Paths = r.Files
	a.Deferred = r.Defer
	a.Unknown = coverageUnknown
	if r.Rechecked {
		a.Rechecked = slices.Clone(s.Drift.Deferred)
	}
	if !s.Drift.CoverageExact && len(s.Drift.FilesInSegment) >= maxSegmentFiles {
		s.Drift.CoverageGap = true
	}
	s.Drift.CoverageExact = true
	s.Drift.DecisionRevision++
}

func ReserveHeld(s *State, a *ToolAttempt, r DriftResult, toolUseID, pending string, now time.Time) {
	if i := heldIndex(*s, r.ActionKey, r.HeldAttempt); i >= 0 {
		a.DriftGrants = append(a.DriftGrants, s.Drift.Confirmations[i])
		SpendHeld(s, r, toolUseID, pending, now)
	}
}

// SettleToolResponse records only OpenBox's own completed response.
func SettleToolResponse(s *State, key, owner, fingerprint string, phase AttemptPhase, now time.Time) {
	a, ok := s.ToolAttempts[key]
	if !ok || a.Owner != owner || a.Fingerprint != fingerprint || a.Phase != AttemptProposed {
		return
	}
	if phase == AttemptRefused {
		releaseToolAttempt(s, key, a, now)
		return
	}
	a.Phase, a.Owner = phase, ""
	PutToolAttempt(s, key, a)
}

func releaseToolAttempt(s *State, key string, a ToolAttempt, now time.Time) {
	if attemptMatches(a, *s, a.Fingerprint) {
		// A held pass the refused call reserved goes back, signature and
		// all; one that does not check for this session never does.
		for _, c := range a.DriftGrants {
			if c.Scope == ScopeHeld && heldIndex(*s, c.ActionKey, c.Attempt) < 0 && c.valid(*s) {
				s.Drift.Confirmations = append(s.Drift.Confirmations, c)
			}
		}
	}
	releaseAskGrants(s, key, a)
	if a.Segment == s.Drift.Segment && (len(a.Paths) > 0 || a.Unknown) {
		s.Drift.DecisionRevision++
	}
	retireToolAttempt(s, key)
}

func releaseAskGrants(s *State, key string, a ToolAttempt) {
	for i := range s.Asks.Records {
		q := &s.Asks.Records[i]
		if q.ReservedBy == key && slices.Contains(a.AskGrants, q.ID) {
			q.ReservedBy = ""
		}
	}
}

// ObserveToolAttempt uses only a correlated provider result. The result may
// arrive before the preflight hook finishes recording its response.
func ObserveToolAttempt(s *State, key, fingerprint string, refused bool, paths []string, complete bool, now time.Time) {
	a, ok := s.ToolAttempts[key]
	if !ok || a.Fingerprint != fingerprint || a.Phase == AttemptRefused || a.Phase == AttemptConfirmed {
		return
	}
	if refused {
		if !a.Dispatched {
			releaseToolAttempt(s, key, a, now)
		}
		return
	}
	a.Dispatched, a.Owner = true, ""
	releaseAskGrants(s, key, a)
	a.DriftGrants, a.AskGrants = nil, nil
	confirmed := func(path string) bool { return slices.Contains(paths, path) && filepath.IsAbs(path) }
	if a.Segment == s.Drift.Segment {
		if a.Revision == s.EffectiveGoal().Revision && a.ActionKey != "" {
			retireDriftQuestion(s, a.ActionKey)
		}
		for _, path := range a.Paths {
			if confirmed(path) && !slices.Contains(s.Drift.FilesInSegment, path) {
				s.Drift.FilesInSegment = append(s.Drift.FilesInSegment, path)
			}
		}
		for _, path := range a.Deferred {
			if confirmed(path) && !slices.Contains(s.Drift.Deferred, path) {
				s.Drift.Deferred = append(s.Drift.Deferred, path)
			}
		}
		if a.Revision == s.EffectiveGoal().Revision && complete {
			s.Drift.Deferred = slices.DeleteFunc(s.Drift.Deferred, func(path string) bool {
				return slices.Contains(a.Rechecked, path) && !slices.Contains(a.Deferred, path)
			})
		}
	}
	a.Paths = slices.DeleteFunc(a.Paths, confirmed)
	a.Deferred = slices.DeleteFunc(a.Deferred, confirmed)
	if complete && len(a.Paths) == 0 && !a.Unknown {
		retireToolAttempt(s, key)
	} else {
		a.Phase = AttemptUnresolved
		PutToolAttempt(s, key, a)
	}
}

func retireToolAttempt(s *State, key string) {
	delete(s.ToolAttempts, key)
	if len(s.TerminalToolAttempts) == maxTerminalToolAttempts {
		s.ToolAttemptHistoryGap = true
		return
	}
	s.TerminalToolAttempts = append(s.TerminalToolAttempts, key)
}

func hasUnsettledToolAttempts(s State) bool { return len(s.ToolAttempts) > 0 }

// DecisionBasis binds a model result to the prompt, goal, segment,
// protection revision, exact rule definitions and inference selection.
func DecisionBasis(s State) string {
	b, _ := json.Marshal([]any{s.PromptRevision, s.EffectiveGoal(), s.Drift.Segment,
		ProtectionViewOf(s).Revision, s.AllConstraints(), s.Selection})
	return TextHash(string(b))
}

// ApprovalBasis binds a developer's answer to what they answered about: the
// goal, the words of the rules and the protections. Unlike DecisionBasis it
// does not change with a message that changes none of them, nor when a rule's
// check is compiled later. What a check then finds is bound on its own.
func ApprovalBasis(s State) string {
	type rule struct {
		UID, Text, Source string
		Released          bool
	}
	var rules []rule
	for _, c := range s.AllConstraints() {
		rules = append(rules, rule{c.UID, c.Text, c.Source, c.Released})
	}
	b, _ := json.Marshal([]any{s.EffectiveGoal().Revision, goalFingerprint(s.EffectiveGoal()), rules, ProtectionViewOf(s).Revision})
	return TextHash(string(b))
}

func (d Decision) UsesOverride() bool { return len(d.overrides) > 0 }

// carryDriftLedger preserves exposure to the carried goal across /clear.
// The predecessor retains authority over its old native calls. An unresolved
// exposure in a carried segment remains reserved until the task changes.
func carryDriftLedger(dst *State, src State) {
	d := &dst.Drift
	d.FilesInSegment = appendUniquePaths(d.FilesInSegment, src.Drift.FilesInSegment)
	d.Deferred = appendUniquePaths(d.Deferred, src.Drift.Deferred)
	d.CoverageExact = src.Drift.CoverageExact
	d.CoverageGap = d.CoverageGap || src.Drift.CoverageGap
	d.CarriedReservations = appendUniquePaths(d.CarriedReservations, src.Drift.CarriedReservations)
	for _, a := range src.ToolAttempts {
		if a.Segment == src.Drift.Segment {
			d.CarriedReservations = appendUniquePaths(d.CarriedReservations, a.Paths)
			d.CoverageGap = d.CoverageGap || a.Unknown
		}
	}
}

func appendUniquePaths(dst, src []string) []string {
	for _, path := range src {
		if !slices.Contains(dst, path) {
			dst = append(dst, path)
		}
	}
	return dst
}

// ReplayedToolAttempt allows a trace-only preflight to repeat its checks
// without adding a second reservation or borrowing a pending grant.
func ReplayedToolAttempt(s State, key, fingerprint string) bool {
	if a, ok := s.ToolAttempts[key]; ok {
		return attemptMatches(a, s, fingerprint) && len(a.DriftGrants)+len(a.AskGrants) == 0
	}
	return slices.Contains(s.TerminalToolAttempts, key)
}
