package constraints

import (
	"slices"
	"time"
)

// Limits of the rule checks a session leaves for after an action. An action
// that would exceed them is held as before, so nothing is dropped.
const (
	maxLateChecks = 64
	MaxLatePaths  = 32
)

// LateRuleCheck is an exact file rule that could not read an action
// beforehand and let it run. It is owed until the files show that the rule
// is kept; a commit or a push waits for it.
type LateRuleCheck struct {
	// Key is a digest of the action's identifier.
	Key  string `json:"key"`
	Rule string `json:"rule"`
	// Root is the checkout whose files the rule reads, and Base its commit
	// before the action ran ("" in a repository without one).
	Root string    `json:"root"`
	Base string    `json:"base,omitempty"`
	At   time.Time `json:"at"`
	// Paths are the files that were seen to break the rule. Without them the
	// result of the action is not known, and every change since Base counts.
	Paths []LatePath `json:"paths,omitempty"`
}

// LatePath is one file that broke a rule: its path in the checkout, and the
// digest it had before the action ("" for a file that was not there).
type LatePath struct {
	Path   string `json:"path"`
	Before string `json:"before,omitempty"`
}

// LateKey is the key of one action's checks.
func LateKey(toolUseID string) string { return pastKey(toolUseID) }

// OweRuleChecks records the checks one action owes. It reports false, and
// records nothing, when they cannot be kept.
func OweRuleChecks(s *State, owed []LateRuleCheck) bool {
	kept := slices.DeleteFunc(slices.Clone(s.LateChecks), func(l LateRuleCheck) bool {
		return slices.ContainsFunc(owed, l.same)
	})
	if len(kept)+len(owed) > maxLateChecks || slices.ContainsFunc(owed, func(l LateRuleCheck) bool { return l.Key == "" }) {
		return false
	}
	s.LateChecks = append(kept, owed...)
	return true
}

func (l LateRuleCheck) same(o LateRuleCheck) bool {
	return l.Key == o.Key && l.Rule == o.Rule && l.Root == o.Root
}

// SettleRuleChecks removes the checks that are kept.
func SettleRuleChecks(s *State, kept []LateRuleCheck) {
	s.LateChecks = slices.DeleteFunc(slices.Clone(s.LateChecks), func(l LateRuleCheck) bool {
		return slices.ContainsFunc(kept, l.same)
	})
}

// DropRuleChecks forgets what a call owed that never ran.
func DropRuleChecks(s *State, toolUseID string) {
	key := LateKey(toolUseID)
	s.LateChecks = slices.DeleteFunc(slices.Clone(s.LateChecks), func(l LateRuleCheck) bool { return l.Key == key })
}

// BreakRuleCheck records the files in which an owed check found a break.
func BreakRuleCheck(s *State, broken LateRuleCheck) {
	s.LateChecks = slices.Clone(s.LateChecks)
	for i, l := range s.LateChecks {
		if l.same(broken) {
			s.LateChecks[i].Paths = broken.Paths
		}
	}
}
