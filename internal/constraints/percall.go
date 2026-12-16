package constraints

import (
	"slices"
	"strings"
)

// Methods a constraint is checked by on each call.
const (
	MethodExact      = "exact"
	MethodJudged     = "judged"
	MethodUncompiled = "uncompiled"
)

// Sources of an active constraint.
const (
	SourceSession  = "session"
	SourcePersonal = "personal"
	SourceRepo     = "repo"
	SourceGroup    = "group"
	SourceOrg      = "org"
)

// Call kinds, as the check input names them.
const (
	CallChange  = "change"
	CallCommand = "command"
	CallRead    = "read"
	CallSearch  = "search"
	CallFetch   = "fetch"
)

var allCallKinds = []string{CallChange, CallCommand, CallRead, CallSearch, CallFetch}

// ActiveRule is one constraint that may apply to a call: a session
// constraint, or a personal, repo, group or org rule, with how it is
// checked. Kinds are a check's applies_to kinds (an exact check's or a
// judged check's) and Paths an exact check's applies_to paths; Scope is the
// rule's own paths (its trigger); Action is an authored rule's
// on_violation. Status is an authored rule's status ("" for a session
// constraint, which is always enforced); CheckRevisionUID identifies an
// authored rule's compiled check, so a recompile is told apart from the
// rule's own revision, which covers its text and settings only.
type ActiveRule struct {
	Selector         *MCPSelector `json:"selector,omitempty"`
	UID              string
	RevisionUID      string
	CheckRevisionUID string
	Status           string
	Label            string
	Text             string
	Source           string
	Method           string
	Expr             string
	Kinds            []string
	Paths            []string
	Scope            []string
	Action           string
}

// RuleProbation is the status of an authored rule in probation: Catalyst
// evaluates it and records what it would have done, and it never asks,
// holds or denies, nor is the agent told of its findings.
const RuleProbation = "probation"

// Probation reports whether r is an authored rule in probation.
func (r ActiveRule) Probation() bool { return r.Status == RuleProbation }

// CallShape is what the pre-filter needs of a call: its kind, the
// repo-relative paths it changes or reads, and whether some change has no
// known path (which every scope covers).
type CallShape struct {
	MCP         *MCPInvocation `json:"-"`
	Kind        string
	Paths       []string
	UnknownPath bool
}

// Applicable splits rules into those that apply to the call and the
// uncompiled ones that would (listed, never checked, and queued for
// compiling). An exact check applies to the kinds and paths it reads; a
// judged rule applies to the kinds its check declares (every kind when it
// declares none, as a check compiled before judged rules declared kinds),
// by its scope: a call with paths must touch the scope, and a call without
// paths only meets an unscoped rule.
func Applicable(rules []ActiveRule, call CallShape) (apply, uncompiled []ActiveRule) {
	for _, r := range rules {
		if SelectRule(r, call).State == SelectionMismatch {
			continue
		}
		if r.Method == MethodUncompiled {
			uncompiled = append(uncompiled, r)
			continue
		}
		apply = append(apply, r)
	}
	return apply, uncompiled
}

// SelectRule applies existing kind and path gates before optional operation scope.
func SelectRule(r ActiveRule, call CallShape) Selection {
	// The typed operation defines its own predicate. A text compiler's
	// inferred file or command kinds cannot exclude a transfer.
	if r.Selector != nil && r.Selector.Version == 2 {
		if len(r.Scope) > 0 && !slices.Equal(r.Scope, []string{"**"}) {
			return Selection{SelectionUnknown, "transfer cannot be restricted by file path"}
		}
		return r.Selector.selectInvocation(call.MCP)
	}
	kinds := r.Kinds
	if len(kinds) == 0 {
		kinds = allCallKinds
		if r.Method == MethodExact {
			kinds = []string{CallChange}
		}
	}
	if !slices.Contains(kinds, call.Kind) {
		return Selection{SelectionMismatch, "different call kind"}
	}
	if !touches(r.Scope, call) || r.Method == MethodExact && call.Kind == CallChange && !touches(r.Paths, call) {
		return Selection{SelectionMismatch, "outside path scope"}
	}

	if r.Selector != nil {
		return r.Selector.selectInvocation(call.MCP)
	}
	return Selection{SelectionMatch, "call kind and paths in scope"}
}

// touches reports whether a call meets globs: no globs or "**" meets every
// call; otherwise a path must match, or a change's path must be unknown.
func touches(globs []string, call CallShape) bool {
	if len(globs) == 0 || slices.Contains(globs, "**") {
		return true
	}
	if call.UnknownPath {
		return true
	}
	for _, p := range call.Paths {
		for _, g := range globs {
			if Match(g, p) {
				return true
			}
		}
	}
	return false
}

// scopeSpecificity is how narrow a rule's scope is: -1 for every path, else
// the longest literal prefix (before the first wildcard) among its globs.
func scopeSpecificity(scope []string) int {
	best := -1
	for _, g := range scope {
		if g == "**" {
			return -1
		}
		lit := g
		if i := strings.IndexAny(g, "*?[{"); i >= 0 {
			lit = g[:i]
		}
		best = max(best, len(lit))
	}
	return best
}

// kindBreadth is how many call kinds a rule declares; none is every kind.
func kindBreadth(kinds []string) int {
	if len(kinds) == 0 {
		return len(allCallKinds)
	}
	return len(kinds)
}
