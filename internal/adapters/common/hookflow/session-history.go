package hookflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// sessionCalls are the session's earlier calls as a rule of the repository
// at root reads them: those that ran, and those still without a result.
// toolUseID is the call being checked, which is not one of them.
func sessionCalls(s constraints.State, root, toolUseID string) (ran, running []checkinput.Call) {
	if s.Calls.Lost || s.Recovery != nil || !localConstraintsOn() {
		// With local constraints off no result is recorded, so nothing is
		// known of any earlier call.
		ran = append(ran, checkinput.UnknownCalls())
	}
	roots := []string{root}
	if s.Calls.Recording() {
		if c := constraints.Canonical(root); c != root {
			roots = append(roots, c)
		}
	}
	read := func(out []checkinput.Call, calls []constraints.PastCall) []checkinput.Call {
		for _, c := range calls {
			call := checkinput.Call{Tool: c.Tool, Kind: c.Kind, Target: c.Target}
			if c.Withheld {
				call = checkinput.UnknownTarget(c.Tool, c.Kind)
			} else if c.Kind == checkinput.KindChange || c.Kind == checkinput.KindRead {
				call.Target = repoTarget(roots, c.Target)
			}
			if c.Failed {
				call = call.AsFailed()
			}
			out = append(out, call)
		}
		return out
	}
	return read(ran, s.Calls.Finished()), read(nil, s.Calls.Unfinished(toolUseID))
}

// errNoFailedCall leaves the session as it is.
var errNoFailedCall = errors.New("no failed call to mark")

// MarkFailedCalls marks the session's earlier calls that failed, for an agent
// that tells its hook nothing about the outcome. read finds their identifiers
// and runs only in a session that keeps calls for a rule.
func MarkFailedCalls(ctx context.Context, logger *log.Logger, scope constraints.Scope, read func() []string) {
	if !localConstraintsOn() || scope.SessionID == "" {
		return
	}
	state, err := constraints.Load(scope)
	if err != nil || len(state.Calls.Ran) == 0 {
		return
	}
	failed := read()
	if !constraints.MarkFailedCalls(&state, failed) {
		return
	}
	if _, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if !constraints.MarkFailedCalls(s, failed) {
			return errNoFailedCall
		}
		return nil
	}); err != nil && !errors.Is(err, errNoFailedCall) {
		logger.Printf("record failed calls: %v", err)
	}
}

func repoTarget(roots []string, path string) string {
	if filepath.IsAbs(path) {
		for _, root := range roots {
			if rel, err := filepath.Rel(root, path); err == nil && rel != "." && filepath.IsLocal(rel) {
				return filepath.ToSlash(rel)
			}
		}
	}
	return filepath.ToSlash(path)
}

// pastCall is the call of f as the history keeps it: one entry for each file
// of a change, one entry for any other call. Its text is kept only when the
// session's content may be, it holds no secret and it fits.
func (f perCallFrame) pastCall(in PerCallInput) []constraints.PastCall {
	a := f.call.Input.Action
	targets := []string{a.Target}
	switch a.Kind {
	case checkinput.KindCommand:
		targets[0] = a.Command
	case checkinput.KindRead:
		var given struct {
			File     string `json:"file_path"`
			Notebook string `json:"notebook_path"`
			Path     string `json:"path"`
		}
		_ = json.Unmarshal(in.Input, &given)
		if path := cmp.Or(given.File, given.Notebook, given.Path); path != "" && !filepath.IsAbs(path) {
			targets[0] = filepath.Join(in.Cwd, path)
		} else if path != "" {
			targets[0] = path
		}
	case checkinput.KindChange:
		targets = nil
		for _, c := range f.call.Changes {
			targets = append(targets, firstNonEmptyPath(c.CanonicalPath, c.Path))
			if c.OldPath != "" {
				targets = append(targets, firstNonEmptyPath(c.OldCanonicalPath, c.OldPath))
			}
		}
	}
	capture, err := devconfig.ResolveContentCaptureFor(in.Scope.Provider)
	private := err != nil || !capture || in.Activity.ContentPrivate || in.Scope.RuleDecisionsOnly
	var out []constraints.PastCall
	for _, target := range targets {
		c := constraints.PastCall{Tool: a.Tool, Kind: a.Kind, Target: target}
		unread := target == "" && a.Kind != checkinput.KindRead
		if private || unread || len(target) > constraints.MaxPastTargetBytes || redact(target) != target {
			c.Target, c.Withheld = "", true
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// rulesReadHistory reports whether any active exact rule may read the
// session's earlier calls.
func rulesReadHistory(rules []constraints.ActiveRule) bool {
	return slices.ContainsFunc(rules, func(r constraints.ActiveRule) bool {
		return r.Method == constraints.MethodExact && celcheck.ReadsHistory(r.Expr)
	})
}

// packReadsHistory is rulesReadHistory for the rules of a pack.
func packReadsHistory(rules []orgconstraints.Rule) bool {
	return slices.ContainsFunc(rules, func(r orgconstraints.Rule) bool {
		var c struct {
			Expr string `json:"expr"`
		}
		return json.Unmarshal(r.Check, &c) == nil && celcheck.ReadsHistory(c.Expr)
	})
}
