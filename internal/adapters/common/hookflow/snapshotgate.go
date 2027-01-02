package hookflow

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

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

// snapshotLocalDiscard saves a backup before an allowed command discards work
// or deletes files in a Git work tree, whatever else the command does. The
// command runs either way, so a backup that cannot be taken is only recorded.
func (r *safetyRun) snapshotLocalDiscard(ctx context.Context) {
	if r.in.Tool == "" || !snapshotsEnabled() {
		return
	}
	in := r.checkInput()
	found := snapshot.FindDiscards(in)
	removals := snapshot.Removals(in)
	for _, why := range found.Missed {
		r.snapshotTrace("skipped", map[string]any{"reason": why})
	}
	if len(found.Targets) == 0 && len(removals) == 0 {
		return
	}
	// The snapshot runs git without the variables that point it elsewhere
	// (GIT_DIR, GIT_WORK_TREE, GIT_CONFIG_COUNT and the rest), but the command
	// inherits them: the tree saved, or the submodule setting read below, would
	// not be the one the command acts on.
	if name, bad := snapshot.EnvRedirectsGit(); bad {
		r.snapshotTrace("skipped", map[string]any{"reason": "env_redirects_git", "var": name})
		return
	}
	saved := r.snapshotDiscards(ctx, found, removals)
	r.snapshotRemovals(ctx, slices.DeleteFunc(removals, func(rm snapshot.Removal) bool { return slices.Contains(saved, rm.Root) }))
}

// snapshotDiscards saves each work tree that the command discards work in,
// with the files that it deletes there, and returns the folders of those trees.
func (r *safetyRun) snapshotDiscards(ctx context.Context, found snapshot.Discards, removals []snapshot.Removal) (saved []string) {
	type work struct {
		dir, tree string
		options   snapshot.Options
	}
	var trees []work
	commands := map[string][][]string{}
	if found.Exact {
		commands = r.discardCommands()
	}
	for _, t := range found.Targets {
		tree := workTreeOf(t.Dir)
		i := slices.IndexFunc(trees, func(w work) bool { return w.tree == tree && tree != "" || w.dir == t.Dir })
		if i < 0 {
			i = len(trees)
			w := work{dir: t.Dir, tree: tree, options: snapshot.Options{Home: r.home, Session: r.in.SessionRef, ToolUseID: r.in.ToolUseID, Discards: commands[t.Dir]}}
			for _, rm := range removals {
				if rm.Root == tree {
					w.options.Ignored = append(w.options.Ignored, snapshot.IgnoredFiles{Dir: rm.Root, Paths: rm.Paths, Literal: true})
					w.options.Discards = nil // two changes: what is left is not known
				}
			}
			trees = append(trees, w)
		} else if trees[i].dir != t.Dir {
			trees[i].options.Discards = nil // paths of two folders of one tree
		}
		o := &trees[i].options
		if !slices.Contains(o.Trigger, t.Rule) {
			o.Trigger = append(o.Trigger, t.Rule)
		}
		if t.Ignored != nil {
			o.Ignored = append(o.Ignored, *t.Ignored)
		}
	}
	for _, w := range trees {
		if snapshot.RecursesSubmodules(ctx, w.dir) {
			r.snapshotTrace("skipped", map[string]any{"reason": "submodule_recurse"})
			continue
		}
		s, err := takeSnapshot(ctx, w.options, w.dir)
		if r.snapshotTaken(s, err) {
			saved = append(saved, w.tree)
		}
	}
	return saved
}

// snapshotRemovals saves a backup before an allowed command deletes files in a
// Git work tree. A deletion that a backup does not cover runs all the same.
func (r *safetyRun) snapshotRemovals(ctx context.Context, removals []snapshot.Removal) {
	if len(removals) == 0 {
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
		r.snapshotTaken(s, err)
	}
}

// snapshotTaken records the result of one snapshot.
func (r *safetyRun) snapshotTaken(s snapshot.Snapshot, err error) bool {
	if err != nil {
		r.logger.Printf("safety: snapshot unavailable: %v", err)
		r.snapshotTrace("failed", map[string]any{"reason": snapshotFailure(err)})
		return false
	}
	// Pruning old snapshots takes a gc: it runs in a process of its own, at
	// most once an hour, never inside this hook's budget.
	SpawnDetached(r.logger, "snapshot prune", snapshot.PruneLockPath(r.home), time.Hour, "safety", "snapshots-prune")
	r.snapshotTrace("ok", map[string]any{"id": s.ID, "files": s.Files, "new_bytes": s.NewBytes, "millis": s.Millis,
		"over_time_cap": s.Millis > snapshot.SoftTime.Milliseconds(), "rules": s.Trigger})
	if s.Missed != "" {
		r.snapshotTrace("skipped", map[string]any{"reason": s.Missed})
	}
	return true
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
