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
	// line and at choose the command that command_matches tests: command at of
	// the line, or the whole line when line is nil.
	line *commandLine
	at   int
	// anyTrigger takes an unread command that every pattern but an exception
	// matches.
	anyTrigger bool
	// sawTrigger is set when a pattern that is no exception matches the command
	// from its start.
	sawTrigger *bool
}

// Result is one evaluation. An error (a helper that could not inspect a
// change, a bad regex, a cost overrun) is never a block: the caller asks
// the developer instead.
type Result struct {
	Breaks bool
	Err    error
	// OnlyFailed reports a break that an earlier call would have prevented,
	// had it not failed.
	OnlyFailed bool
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

// Eval evaluates the expression for one call. A check that reads the history
// is evaluated with the calls that failed and without them, and breaks when
// either answer does. A failed test run is no test run for "run the tests
// before committing", and a failed upload still counts for "after an upload,
// never push". A check of the command is evaluated for the whole line and for
// each command in it (evalCommands).
func (c *Checked) Eval(call Call) Result {
	if !ReadsHistory(c.Expr) {
		return c.eval(call)
	}
	history := call.Input.Session.History
	if slices.ContainsFunc(slices.Concat(history, call.Running), func(h checkinput.Call) bool { return !h.Known() }) && c.comparesCalls() {
		return Result{Err: ErrHistoryGap}
	}
	res := c.evalHistory(call)
	if len(call.Running) == 0 || res.Err != nil {
		return res
	}
	call.Input.Session.History = slices.Concat(history, call.Running)
	if with := c.evalHistory(call); with.Err != nil || with.Breaks != res.Breaks {
		return Result{Err: ErrHistoryRunning}
	}
	return res
}

func (c *Checked) evalHistory(call Call) Result {
	res := c.eval(call)
	if res.Err != nil || res.Breaks {
		return res
	}
	// A command that failed still ran before a file change: failing tests must
	// not stop the edit that repairs them.
	history := call.Input.Session.History
	succeeded := slices.DeleteFunc(slices.Clone(history), func(h checkinput.Call) bool {
		return h.Failed() && !(h.Kind == checkinput.KindCommand && call.Input.Action.Kind == checkinput.KindChange)
	})
	if len(succeeded) == len(history) {
		return res
	}
	call.Input.Session.History = succeeded
	res = c.eval(call)
	res.OnlyFailed = res.Breaks
	return res
}

// eval evaluates the expression over the history it is given, in which an
// earlier command line also counts as each of the commands in it when the
// check only asks whether some call exists.
func (c *Checked) eval(call Call) Result {
	history := call.Input.Session.History
	if !c.namesCalls() {
		return c.evalCommands(call, false)
	}
	ran, maybe, left := withCommands(history, call.Root)
	call.Input.Session.History = ran
	res := c.evalCommands(call, true)
	if len(maybe) > 0 && (res.Breaks || errors.Is(res.Err, ErrHistoryGap)) {
		// What may also have run has the benefit of the doubt.
		call.Input.Session.History = append(ran, maybe...)
		res = res.or(c.evalCommands(call, true))
	}
	if len(left) > 0 && res.Err == nil {
		// An older line left out could hold the call that decides.
		call.Input.Session.History = append(left, call.Input.Session.History...)
		if res = c.evalCommands(call, true); errors.Is(res.Err, ErrHistoryGap) {
			res.Err = ErrCostLimit
		}
	}
	return res
}

// or is the answer where with is the one that also counts what may have run: it
// settles a break, and a gap in the history only when it is no break.
func (r Result) or(with Result) Result {
	if r.Breaks || with == (Result{}) {
		return with
	}
	return r
}

// evalCommands evaluates the expression for the whole command line and then for
// each command in it that the rule is about, and breaks when one of them breaks
// it. The whole expression is judged for one command at a time, so an exception
// that one command meets does not excuse another. With before, the commands that
// come first in the line count as earlier calls.
func (c *Checked) evalCommands(call Call, before bool) Result {
	whole := c.evalOnce(call)
	if whole.Breaks || !strings.Contains(c.Expr, "command_matches") {
		return whole
	}
	patterns := c.commandPatterns()
	if len(patterns.triggers) == 0 && !patterns.computedTrigger || patterns.unread() {
		return whole
	}
	line := readLine(call.Input.Action, call.Root, patterns)
	if line == nil {
		return whole
	}
	call.line = line
	history, res := call.Input.Session.History, whole
	// reads is how many calls one evaluation reads.
	reads := func(call Call) int {
		if !ReadsHistory(c.Expr) {
			return 0
		}
		return len(call.Input.Session.History)
	}
	if patterns.computedTrigger {
		compared := 0
		for call.at = range line.commands {
			if compared += reads(call); call.at >= maxJudged || compared > maxCompared {
				line.cut = true
				break
			}
			call.sawTrigger = new(bool)
			seen := c.evalOnce(call)
			line.about[call.at] = line.about[call.at] || *call.sawTrigger || errors.Is(seen.Err, ErrCostLimit)
		}
		call.sawTrigger = nil
	}
	tried, judged, limit := map[string]bool{}, 0, maxJudged
	if ReadsHistory(c.Expr) {
		limit = maxJudgedByHistory
	}
	compared := 0
	for i := range line.commands {
		if !line.about[i] {
			continue
		}
		if !ReadsHistory(c.Expr) && !patterns.computedTrigger && !patterns.computedException {
			// Two commands that match the same patterns have the same answer.
			matched := line.matched(i)
			if tried[matched] {
				continue
			}
			tried[matched] = true
		}
		if judged++; judged > limit || compared > maxCompared {
			line.cut = true
			break
		}
		call.at = i
		tool := call.Input.Action.Tool
		var one Result
		if !ReadsHistory(c.Expr) {
			one = c.evalOnce(call)
		} else {
			// What surely ran before this command counts. What else may have has
			// the benefit of the doubt: the rule holds only where it breaks with
			// that too. A check that counts sees one entry for a command, in
			// either form.
			spelled := []int{everySpelling}
			if !before {
				spelled = []int{normalForm, asWritten}
			}
			var earlier [][]checkinput.Call
			for _, form := range spelled {
				earlier = append(earlier, line.calls(tool, i, form))
			}
			for _, form := range spelled {
				if may, more := line.mayCalls(tool, i, form); more {
					earlier = append(earlier, may)
				}
			}
			for k := range earlier {
				if k > 0 && !one.Breaks && !errors.Is(one.Err, ErrHistoryGap) {
					break
				}
				if k > 0 && len(earlier[k]) == 0 {
					continue // the same as without
				}
				call.Input.Session.History = append(slices.Clip(history), earlier[k]...)
				compared += reads(call)
				if got := c.evalOnce(call); k == 0 {
					one = got
				} else {
					one = one.or(got)
				}
			}
		}
		if one.Breaks {
			return one
		}
		if res.Err == nil {
			res.Err = one.Err
		}
	}
	if line.cut && res.Err == nil {
		call.Input.Session.History, call.anyTrigger = history, true
		unread := c.evalOnce(call)
		if slices.ContainsFunc(patterns.triggers, patterns.stops) {
			unread.Err = ErrCostLimit // a pattern used both ways has no one value to try
		}
		if !unread.Breaks && unread.Err == nil && ReadsHistory(c.Expr) {
			// The commands of the line may be the earlier calls that decide.
			var all []checkinput.Call
			for _, command := range line.commands {
				all = append(all, command.calls(call.Input.Action.Tool, everySpelling)...)
			}
			call.Input.Session.History = append(slices.Clip(history), all...)
			unread = c.evalOnce(call)
		}
		if unread.Breaks || unread.Err != nil {
			res.Err = ErrCostLimit
		}
	}
	return res
}

func (c *Checked) evalOnce(call Call) (res Result) {
	defer func() {
		if r := recover(); r != nil {
			res = Result{Err: fmt.Errorf("the check failed: %v", r)}
		}
	}()
	e, err := env()
	if err != nil {
		return Result{Err: err}
	}
	opts := []cel.ProgramOption{cel.CostLimit(CostLimit), cel.Functions(call.bindings()...)}
	if call.sawTrigger != nil {
		// Every pattern is tried, also one that the history of this call keeps
		// from being reached.
		opts = append(opts, cel.EvalOptions(cel.OptExhaustiveEval))
	}
	prg, err := e.Program(c.ast, opts...)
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
