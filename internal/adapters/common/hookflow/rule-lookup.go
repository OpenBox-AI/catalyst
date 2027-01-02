package hookflow

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

var (
	errUnknownLocation  = errors.New("the action's working directory is unknown")
	errConflictingRoots = errors.New("the action spans multiple rule scopes")
)

// Only these fixed diagnoses may cross the hook boundary. File errors may
// include paths, rule text, or output from a failed repository query.
type lookupFailure string

const (
	unknownCleanupLocation lookupFailure = "unknown_cleanup_location"
	unverifiedCleanup      lookupFailure = "unverified_cleanup"
	unknownLocation        lookupFailure = "unknown_location"
	conflictingRoots       lookupFailure = "conflicting_roots"
	permissionDenied       lookupFailure = "permission_denied"
	invalidRules           lookupFailure = "invalid_rules"
	transientRead          lookupFailure = "transient_read"
	gitOtherOwner          lookupFailure = "git_other_owner"
	gitUnusable            lookupFailure = "git_unusable"
	unavailableRules       lookupFailure = "rules_unavailable"
)

func lookupCause(err error) lookupFailure {
	var invalid *localcore.InvalidRuleError
	var file *localcore.RuleFileError
	var op *os.PathError
	var git *localcore.GitProblem
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errUnknownCleanupLocation):
		return unknownCleanupLocation
	case errors.Is(err, errUnverifiedCleanup):
		return unverifiedCleanup
	case errors.Is(err, errUnknownLocation):
		return unknownLocation
	case errors.Is(err, errConflictingRoots):
		return conflictingRoots
	case errors.As(err, &git) && git.OtherOwner:
		return gitOtherOwner
	case errors.As(err, &git):
		return gitUnusable
	case errors.Is(err, os.ErrPermission):
		return permissionDenied
	case errors.As(err, &invalid):
		return invalidRules
	case errors.As(err, &file) && errors.As(file.Err, &op) && (op.Op == "open" || op.Op == "read") && transientRuleRead(op.Err):
		return transientRead
	}
	return unavailableRules
}

func (f lookupFailure) reason() string {
	switch f {
	case unknownCleanupLocation:
		return "Catalyst could not determine the working directory or backup destination for worktree cleanup."
	case unverifiedCleanup:
		return "Catalyst could not verify that the worktree, branch and backup belong to the same rule scope."
	case unknownLocation:
		return "The rule files could not be verified because Catalyst could not determine the action's working directory."
	case conflictingRoots:
		return "The rule files could not be verified because the action spans multiple rule scopes."
	case gitOtherOwner:
		return "Git refuses this project because its folder belongs to another user, and Catalyst could not read the project's rules without Git. Ask the developer to make the folder theirs, or, if they trust it, to run `git config --global --add safe.directory` with the folder's path in their own terminal."
	case gitUnusable:
		return "Git cannot open this project, and Catalyst could not read the project's rules without Git. Ask the developer to run `git status` in the project folder in their own terminal and repair what it reports."
	case permissionDenied:
		return "Catalyst was denied access while locating or reading the local rules."
	case invalidRules:
		return "A local rule file or its compiled checks are invalid."
	case transientRead:
		return "A temporary read error prevented Catalyst from loading the local rules."
	}
	return "The local rule files could not be verified."
}

// One retry shared by initial evaluation and every final validation.
type ruleReadBudget struct{ retried atomic.Bool }

// Retry the entire lookup, never the action. A late result cannot authorize
// dispatch, even if the filesystem operation succeeded.
func (b *ruleReadBudget) load(ctx context.Context, load func() (string, []orgconstraints.Rule, error)) (string, []orgconstraints.Rule, error) {
	root, rules, err := load()
	if lookupCause(err) != transientRead || ctx.Err() != nil {
		return root, rules, err
	}
	deadline, bounded := ctx.Deadline()
	if bounded && time.Until(deadline) <= autonomousReserve || !b.retried.CompareAndSwap(false, true) {
		return root, nil, err
	}
	retryRoot, retryRules, retryErr := load()
	if ctx.Err() != nil || bounded && time.Until(deadline) <= autonomousReserve {
		return root, nil, err
	}
	return retryRoot, retryRules, retryErr
}

// A correction can precede the ordinary hard-block route only when location
// is the sole obstacle. Independent holds retain their normal precedence.
func (e CatalystActionEvaluation) locationOnly() bool {
	return (e.lookup == unknownLocation || e.lookup == conflictingRoots) && e.lookupOnly()
}

// gitOnly is a hold that lasts until Git can open the project: every action
// there has the same one, so nobody is asked to release them one by one.
func (e CatalystActionEvaluation) gitOnly() bool {
	return (e.lookup == gitOtherOwner || e.lookup == gitUnusable) && e.lookupOnly()
}

// lookupOnly reports that no check but the failed rule lookup holds the action.
func (e CatalystActionEvaluation) lookupOnly() bool {
	for _, c := range e.Checks {
		if c.Verdict == catalystDeny && c.lookup == "" {
			return false
		}
	}
	return true
}
