package celcheck

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

// Outcomes of one evaluation.
const (
	OutcomeBreaks = "breaks"
	OutcomeOK     = "ok"
	OutcomeError  = "error"
)

// Call is what one evaluation reads: the check input, the canonical
// repository root, and the raw changes the input's changes were built from,
// one for one and in the same order.
type Call struct {
	Input   checkinput.Input
	Root    string
	Changes []constraints.FileChange
	// Running are the session's calls that were allowed and have no result
	// yet. They are not in the history, and a check they would change the
	// answer of is an error.
	Running []checkinput.Call
}

// Result is one evaluation. An error (a helper that could not inspect a
// change, a bad regex, a cost overrun) is never a block: the caller asks
// the developer instead.
type Result struct {
	Breaks bool
	Err    error
}

// Outcome is breaks, ok or error.
func (r Result) Outcome() string {
	switch {
	case r.Err != nil:
		return OutcomeError
	case r.Breaks:
		return OutcomeBreaks
	}
	return OutcomeOK
}

// Eval evaluates the expression for one call.
func (c *Checked) Eval(call Call) Result {
	if !ReadsHistory(c.Expr) {
		return c.eval(call)
	}
	history := call.Input.Session.History
	if slices.ContainsFunc(slices.Concat(history, call.Running), func(h checkinput.Call) bool { return !h.Known() }) && c.comparesCalls() {
		return Result{Err: ErrHistoryGap}
	}
	res := c.eval(call)
	if len(call.Running) == 0 || res.Err != nil {
		return res
	}
	call.Input.Session.History = slices.Concat(history, call.Running)
	if with := c.eval(call); with.Err != nil || with.Breaks != res.Breaks {
		return Result{Err: ErrHistoryRunning}
	}
	return res
}

func (c *Checked) eval(call Call) (res Result) {
	defer func() {
		if r := recover(); r != nil {
			res = Result{Err: fmt.Errorf("the check failed: %v", r)}
		}
	}()
	e, err := env()
	if err != nil {
		return Result{Err: err}
	}
	prg, err := e.Program(c.ast, cel.CostLimit(CostLimit), cel.Functions(call.bindings()...))
	if err != nil {
		return Result{Err: fmt.Errorf("the check cannot run: %w", err)}
	}
	out, _, err := prg.Eval(map[string]any{
		"action": call.Input.Action, "session": call.Input.Session, "repo": call.Input.Repo,
	})
	if err != nil {
		if strings.Contains(err.Error(), "cost limit") {
			return Result{Err: ErrCostLimit}
		}
		return Result{Err: err}
	}
	b, ok := out.(types.Bool)
	if !ok {
		return Result{Err: errors.New("the check did not answer true or false")}
	}
	return Result{Breaks: bool(b)}
}

// Touches reports whether a rule scoped to globs applies to the call: a
// change inside the repository under one of the globs, or a change whose
// path is not known at all.
func (c Call) Touches(globs []string) bool {
	for _, ch := range c.Input.Action.Changes {
		if ch.Path == "" && ch.Coverage == constraints.CoverageUnavailable {
			return true
		}
		if checkinput.IsInRepo(ch.Path) && matchAny(globs, ch.Path) {
			return true
		}
	}
	return false
}

// Scoped keeps the changes a rule scoped to globs looks at: those inside the
// repository under a glob (a rename counts when its new path is) and those
// whose path is not known.
func (c Call) Scoped(globs []string) Call { return c.scoped(globs, false) }

// ScopedEndpoints also keeps a rename whose old path is within scope.
// Observed effects attest both endpoints independently of tool input.
func (c Call) ScopedEndpoints(globs []string) Call { return c.scoped(globs, true) }

func (c Call) scoped(globs []string, includeOld bool) Call {
	out := c
	out.Input.Action.Changes = nil
	out.Changes = nil
	for i, ch := range c.Input.Action.Changes {
		keep := (ch.Path == "" && ch.Coverage == constraints.CoverageUnavailable) ||
			(checkinput.IsInRepo(ch.Path) && matchAny(globs, ch.Path)) ||
			(includeOld && checkinput.IsInRepo(ch.OldPath) && matchAny(globs, ch.OldPath))
		if keep {
			out.Input.Action.Changes = append(out.Input.Action.Changes, ch)
			if i < len(c.Changes) {
				out.Changes = append(out.Changes, c.Changes[i])
			}
		}
	}
	if out.Input.Action.Changes == nil {
		out.Input.Action.Changes = []checkinput.Change{}
	}
	return out
}

func matchAny(globs []string, p string) bool {
	for _, g := range globs {
		if constraints.Match(g, p) {
			return true
		}
	}
	return false
}
