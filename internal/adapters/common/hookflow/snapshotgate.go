package hookflow

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// EnvSnapshots turns pre-execution snapshots off when set to 0, off or false.
const EnvSnapshots = "OPENBOX_SNAPSHOTS"

// takeSnapshot is where a snapshot is taken; a test substitutes its own.
var takeSnapshot = snapshot.Take

func snapshotsEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvSnapshots))) {
	case "0", "off", "false", "no":
		return false
	}
	return true
}

// snapshotLocalDiscard saves a backup for an ATR-allowed worktree discard.
// Discard recognition limits what is backed up, without changing security
// or organization policy. The command must not be able to redirect Git or
// change what it reads between the snapshot and execution.
func (r *safetyRun) snapshotLocalDiscard(ctx context.Context) {
	if r.in.Tool == "" || !snapshotsEnabled() {
		return
	}
	targets, ok := snapshot.DiscardTargets(r.checkInput())
	if !ok || len(targets) == 0 {
		r.snapshotRemovals(ctx)
		return
	}
	if reason, bad := safety.Irreversibility(r.in.Tool, r.in.Input, r.in.Cwd, r.userHome); bad {
		r.snapshotTrace("skipped", map[string]any{"reason": "irreversible", "why": reason})
		r.snapshotRemovals(ctx)
		return
	}
	rules := make([]string, 0, len(targets))
	seen := map[string]bool{}
	var dirs []string
	for _, t := range targets {
		rules = append(rules, t.Rule)
		if !seen[t.Dir] {
			seen[t.Dir] = true
			dirs = append(dirs, t.Dir)
		}
	}
	// The snapshot runs git without the variables that point it elsewhere
	// (GIT_DIR, GIT_WORK_TREE, GIT_CONFIG_COUNT and the rest), but the command
	// inherits them: the tree saved, or the submodule setting read below, would
	// not be the one the command acts on.
	if name, bad := snapshot.EnvRedirectsGit(); bad {
		r.snapshotTrace("skipped", map[string]any{"reason": "env_redirects_git", "var": name})
		return
	}
	discards := r.discardCommands()
	for _, dir := range dirs {
		if snapshot.RecursesSubmodules(ctx, dir) {
			r.snapshotTrace("skipped", map[string]any{"reason": "submodule_recurse"})
			return
		}
	}
	for _, dir := range dirs {
		s, err := takeSnapshot(ctx, snapshot.Options{Home: r.home, Session: r.in.SessionRef,
			ToolUseID: r.in.ToolUseID, Trigger: rules, Discards: discards[dir]}, dir)
		if err != nil {
			r.logger.Printf("safety: snapshot unavailable: %v", err)
			r.snapshotTrace("failed", map[string]any{"reason": snapshotFailure(err)})
			return
		}
		// Pruning old snapshots takes a gc: it runs in a process of its own, at
		// most once an hour, never inside this hook's budget.
		SpawnDetached(r.logger, "snapshot prune", snapshot.PruneLockPath(r.home), time.Hour, "safety", "snapshots-prune")
		slow := s.Millis > snapshot.SoftTime.Milliseconds()
		r.snapshotTrace("ok", map[string]any{"id": s.ID, "files": s.Files, "new_bytes": s.NewBytes, "millis": s.Millis,
			"over_time_cap": slow, "rules": rules, "tool_use_id": r.in.ToolUseID})
	}
}

// snapshotRemovals saves a backup before an allowed command deletes files in a
// Git work tree. A deletion that a backup does not cover runs all the same.
func (r *safetyRun) snapshotRemovals(ctx context.Context) {
	removals := snapshot.Removals(r.checkInput())
	if len(removals) == 0 {
		return
	}
	if name, bad := snapshot.EnvRedirectsGit(); bad {
		r.snapshotTrace("skipped", map[string]any{"reason": "env_redirects_git", "var": name})
		return
	}
	// A command that also discards work leaves more than the deletion shows.
	var discards [][]string
	for _, d := range r.discardCommands() {
		discards = append(discards, d...)
	}
	for _, rm := range removals {
		s, err := snapshot.TakeRemoval(ctx, snapshot.Options{Home: r.home, Session: r.in.SessionRef, ToolUseID: r.in.ToolUseID, Discards: discards}, rm)
		if errors.Is(err, snapshot.ErrNothingToSave) || errors.Is(err, snapshot.ErrNotGit) {
			continue
		}
		if err != nil {
			r.logger.Printf("safety: snapshot unavailable: %v", err)
			r.snapshotTrace("failed", map[string]any{"reason": snapshotFailure(err)})
			return
		}
		SpawnDetached(r.logger, "snapshot prune", snapshot.PruneLockPath(r.home), time.Hour, "safety", "snapshots-prune")
		r.snapshotTrace("ok", map[string]any{"id": s.ID, "files": s.Files, "new_bytes": s.NewBytes, "millis": s.Millis,
			"over_time_cap": s.Millis > snapshot.SoftTime.Milliseconds(), "rules": s.Trigger, "tool_use_id": r.in.ToolUseID})
	}
}

func snapshotFailure(err error) string {
	switch {
	case errors.Is(err, snapshot.ErrNotGit):
		return "not_git"
	case errors.Is(err, snapshot.ErrTooLarge):
		return "too_large"
	case errors.Is(err, snapshot.ErrTimeout):
		return "timeout"
	case errors.Is(err, snapshot.ErrNoGit):
		return "no_git"
	case errors.Is(err, snapshot.ErrCooldown):
		return "cooldown"
	case errors.Is(err, snapshot.ErrBusy):
		return "busy"
	case errors.Is(err, snapshot.ErrFiltered):
		return "filtered"
	}
	return "error"
}

func (r *safetyRun) snapshotTrace(outcome string, detail map[string]any) {
	// Every outcome names its call, so the timeline can tell a call that was
	// only partly saved from one that was saved whole.
	detail["tool_use_id"] = r.in.ToolUseID
	trace.Emit(trace.Record{SessionID: r.in.SessionRef, Provider: r.in.Provider, Stage: trace.StageSnapshot, Outcome: outcome, Detail: detail})
}
