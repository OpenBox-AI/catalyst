package snapshot

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // git's own object id
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Action is what restoring does to one file.
type Action string

const (
	// ActionRestore writes the snapshot's version of the file.
	ActionRestore Action = "restore"
	// ActionDelete removes a file the snapshot did not have.
	ActionDelete Action = "delete"
	// ActionConflict is a file changed since the snapshot's command ran: its
	// current content is neither the snapshot's nor what the command left.
	ActionConflict Action = "conflict"
)

// Change is one file a restore would touch.
type Change struct {
	Path   string `json:"path"`
	Action Action `json:"action"`
	Mode   string `json:"mode,omitempty"`
	Blob   string `json:"blob,omitempty"`
	// Current is set on a conflict: the git object id of what the file holds
	// now (CurrentAbsent when it is missing). It is what a developer saw when
	// they were shown the conflict, and what ConflictsDigest covers.
	Current string `json:"current,omitempty"`
	// Reason says why the change is safe or a conflict: ReasonLeftByCommand for
	// a restore or a delete, ReasonChangedAfterCommand or ReasonUnverified for a
	// conflict.
	Reason string `json:"reason,omitempty"`
}

// What a Change's Reason says.
const (
	// ReasonLeftByCommand: the file is what the discarding command left (the
	// content it wrote, or nothing for a file it removed), so putting the
	// snapshot's version back replaces nothing newer.
	ReasonLeftByCommand = "left_by_command"
	// ReasonChangedAfterCommand: the command's result was known when the
	// snapshot was taken, and the file holds neither that nor the snapshot's
	// version, so it was changed after the command.
	ReasonChangedAfterCommand = "changed_after_command"
	// ReasonUnverified: the command's result was not known, and the file differs
	// from the snapshot and from HEAD and the index as they were. It may be the
	// command's own output or newer work; nothing says which.
	ReasonUnverified = "unverified"
)

// CurrentAbsent is Change.Current of a conflict whose file is missing now.
const CurrentAbsent = "absent"

// Plan is what restoring a snapshot would do now. Files that already equal the
// snapshot are not listed.
type Plan struct {
	Snapshot Snapshot `json:"snapshot"`
	Changes  []Change `json:"changes"`
	// StagedRemovals are files the plan restores whose removal is staged in the
	// real index (git rm): restoring puts the file back in the work tree and
	// leaves the index alone, so git still lists the file as deleted and
	// untracked until the removal is unstaged (git restore --staged <path>).
	StagedRemovals []string `json:"staged_removals,omitempty"`
}

// Conflicts are the changes that would overwrite newer work.
func (p Plan) Conflicts() []Change { return p.byAction(ActionConflict) }

// ConflictsDigest identifies the conflict set: which files are conflicts and
// what each holds now. It is empty when there are none. A developer who is shown
// the conflicts and agrees to replace them passes the digest back, and the
// restore replaces them only while the set is still exactly that one.
func (p Plan) ConflictsDigest() string {
	cs := p.Conflicts()
	if len(cs) == 0 {
		return ""
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Path < cs[j].Path })
	h := sha256.New()
	for _, c := range cs {
		fmt.Fprintf(h, "%s\x00%s\x00", c.Path, c.Current)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Safe are the changes that touch nothing newer than the command.
func (p Plan) Safe() []Change {
	var out []Change
	for _, c := range p.Changes {
		if c.Action != ActionConflict {
			out = append(out, c)
		}
	}
	return out
}

func (p Plan) byAction(a Action) []Change {
	var out []Change
	for _, c := range p.Changes {
		if c.Action == a {
			out = append(out, c)
		}
	}
	return out
}

type entry struct{ mode, sha string }

// tree reads a tree's files, keyed by path.
func tree(ctx context.Context, gitDir, id string) (map[string]entry, error) {
	m := map[string]entry{}
	if id == "" {
		return m, nil
	}
	out, err := runGit(ctx, "", nil, "--git-dir="+gitDir, "ls-tree", "-r", "-z", "--full-tree", id)
	if err != nil {
		return nil, err
	}
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		meta, path, ok := bytes.Cut(rec, []byte{'\t'})
		if !ok {
			continue
		}
		f := strings.Fields(string(meta))
		if len(f) < 3 || f[1] != "blob" {
			continue // submodules and anything else git stores as a link are left alone
		}
		m[string(path)] = entry{mode: f[0], sha: f[2]}
	}
	return m, nil
}

// PlanRestore compares the work tree now with the snapshot. A file is
// restored when it still holds exactly what the destructive command left: the
// version in HEAD or in the index when the snapshot was taken (what reset
// --hard and a checkout or restore of the work tree write), the version in the
// tree the command was expected to write (Snapshot.Outcome: the target of a
// reset --hard, or the tree-ish a checkout or restore takes paths from), or
// nothing for a file the command deleted or was expected to remove. It is a
// conflict when it holds anything else, including a version that is in HEAD or
// the index only now: someone staged or committed newer work after the command,
// and that is not what the command left.
//
// Planning never runs a content filter: the files are hashed with every
// configured filter driver switched off.
func PlanRestore(ctx context.Context, home string, s Snapshot) (Plan, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	plan := Plan{Snapshot: s}
	r, err := inspect(ctx, s.Repo)
	if err != nil {
		return plan, fmt.Errorf("the work tree %s is not available: %w", s.Repo, err)
	}
	// A snapshot is never taken where a content filter applies. If one does now,
	// a file written back would be filtered the next time git touches it: plan
	// nothing.
	drivers, _, err := configFacts(ctx, r.top)
	if err != nil {
		return plan, err
	}
	if filtered, err := filterApplies(ctx, r.top, drivers); err != nil {
		return plan, err
	} else if filtered {
		return plan, fmt.Errorf("a content filter (a clean or smudge filter, or git-lfs) now applies to a file in %s, and none did when the snapshot was taken, so restoring is refused: remove the filter or its .gitattributes entry first: %w", s.Repo, ErrFiltered)
	}
	pd := privateDir(home, s.Repo)
	snap, err := tree(ctx, pd, s.Tree)
	if err != nil {
		return plan, err
	}
	head, err := tree(ctx, pd, s.HeadTree)
	if err != nil {
		return plan, err
	}
	idx, err := tree(ctx, pd, s.IndexTree)
	if err != nil {
		return plan, err
	}
	// What the command was expected to leave. A tree that can no longer be read
	// (the commit it came from was collected) makes the result unknown again.
	//
	// The command only reached the files its pathspec named (Outcome.covers);
	// a record that does not say which, made before the pathspec was recorded,
	// is not trusted: a discard that named one path would otherwise make every
	// later change to another look like the command's own output.
	var exp map[string]entry
	var outcome *Outcome
	known, removes := false, false
	if o := s.Outcome; o != nil && o.scoped() {
		if m, err := tree(ctx, pd, o.Tree); err == nil {
			exp, known, removes, outcome = m, true, o.Removes, o
		}
	}
	// reached is whether the command was expected to have written or removed p.
	reached := func(p string) bool { return known && outcome.covers(p) }
	// limited is an outcome that writes or removes tracked files, but only some.
	limited := known && (outcome.Tree != "" || outcome.Removes) && !outcome.Whole
	tracked := func(p string) bool { return head[p] != (entry{}) || idx[p] != (entry{}) }

	var cand []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			cand = append(cand, p)
		}
	}
	for p, e := range snap {
		if head[p] != e || idx[p] != e {
			add(p)
		}
	}
	for p, e := range head {
		if snap[p] != e {
			add(p)
		}
	}
	for p, e := range idx {
		if snap[p] != e {
			add(p)
		}
	}
	if known {
		// A file the snapshot held that the command rewrote or removed, clean or
		// not: it is in neither of the loops above when it was unchanged.
		for p, e := range snap {
			if !reached(p) {
				continue
			}
			if x, ok := exp[p]; ok {
				if x != e {
					add(p)
				}
			} else if removes && tracked(p) {
				if _, err := os.Lstat(longPath(filepath.Join(r.top, filepath.FromSlash(p)))); err != nil {
					add(p)
				}
			}
		}
	}
	sort.Strings(cand)

	// A file HEAD has, the index does not and the snapshot lacks is either a
	// file that was not in the work tree, or an ignored untracked file that the
	// snapshot never takes (an index entry removed with `git rm --cached`, then
	// ignored). The snapshot cannot tell them apart; deleting the second kind
	// would remove a file that was never part of the snapshot, so one an ignore
	// rule covers is left alone.
	var unsaved []string
	for _, p := range cand {
		if _, inSnap := snap[p]; !inSnap {
			if _, inHead := head[p]; inHead {
				if _, inIdx := idx[p]; !inIdx {
					unsaved = append(unsaved, p)
				}
			}
		}
	}
	ignored, err := ignoredAtSnapshot(ctx, pd, r.top, snap, unsaved)
	if err != nil {
		return plan, err
	}

	cur, err := currentBlobs(ctx, r.top, cand, drivers)
	if err != nil {
		return plan, err
	}
	for _, p := range cand {
		if ignored[p] {
			continue
		}
		want := snap[p]
		have := cur[p]
		if have.raw == want.sha {
			continue // already as it was
		}
		leftByCommand := have.is(func(id string) bool {
			if id == "" {
				// Nothing there: what the command left for a file it removed,
				// which HEAD does not have, or that it was expected to remove.
				if head[p].sha == "" {
					return true
				}
				_, written := exp[p]
				return reached(p) && removes && tracked(p) && !written
			}
			// A scoped command wrote nothing at a path it did not name, so a
			// file there that is neither as the snapshot held it nor as the
			// command left it is someone's later work, HEAD's version or not.
			if (id == head[p].sha || id == idx[p].sha) && (!limited || reached(p)) {
				return true
			}
			x, written := exp[p]
			return reached(p) && written && id == x.sha
		})
		c := Change{Path: p, Mode: want.mode, Blob: want.sha}
		switch {
		case !leftByCommand:
			c.Action = ActionConflict
			c.Reason = ReasonUnverified
			if known {
				c.Reason = ReasonChangedAfterCommand
			}
			c.Current = have.raw
			if c.Current == "" {
				c.Current = CurrentAbsent
			}
		case want.sha == "":
			c.Action, c.Reason = ActionDelete, ReasonLeftByCommand
		default:
			c.Action, c.Reason = ActionRestore, ReasonLeftByCommand
		}
		plan.Changes = append(plan.Changes, c)
	}
	plan.StagedRemovals = stagedRemovals(ctx, r.top, plan.Changes)
	return plan, nil
}

// stagedRemovals are the files a plan restores whose removal is staged in the
// real index, against HEAD. A repository with no commit, or any failure, has
// none to report.
func stagedRemovals(ctx context.Context, top string, changes []Change) []string {
	want := map[string]bool{}
	for _, c := range changes {
		if c.Action == ActionRestore {
			want[c.Path] = true
		}
	}
	if len(want) == 0 {
		return nil
	}
	out, err := runGit(ctx, top, nil, "diff", "--cached", "--name-only", "--diff-filter=D", "-z")
	if err != nil {
		return nil
	}
	var staged []string
	for _, p := range strings.Split(string(out), "\x00") {
		if want[p] {
			staged = append(staged, p)
		}
	}
	sort.Strings(staged)
	return staged
}

// ignoredAtSnapshot reports which of the paths an ignore rule covered when the
// snapshot was taken. The command may itself have rewritten a .gitignore (reset
// --hard and a checkout of the work tree both do), so the rules are read from the
// snapshot's own copies of the .gitignore files, in a scratch directory, plus the
// repository's info/exclude and the user's global ignore file (core.excludesFile).
func ignoredAtSnapshot(ctx context.Context, pd, top string, snap map[string]entry, paths []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(paths) == 0 {
		return out, nil
	}
	scratch, err := os.MkdirTemp("", "openbox-ignore-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	if _, err := runGit(ctx, "", nil, "init", "-q", scratch); err != nil {
		return nil, err
	}
	if exclude, err := runGit(ctx, top, nil, "rev-parse", "--git-path", "info/exclude"); err == nil {
		p := strings.TrimSpace(string(exclude))
		if !filepath.IsAbs(p) {
			p = filepath.Join(top, p)
		}
		if b, err := os.ReadFile(p); err == nil {
			_ = os.WriteFile(filepath.Join(scratch, ".git", "info", "exclude"), b, 0o600)
		}
	}
	placed := map[string]bool{}
	for _, p := range paths {
		dir := ""
		parts := strings.Split(p, "/")
		for i := 0; i < len(parts); i++ {
			rel := filepath.FromSlash(dir)
			if err := os.MkdirAll(filepath.Join(scratch, rel), 0o755); err != nil {
				return nil, err
			}
			ig := dir + ".gitignore"
			if e, ok := snap[ig]; ok && !placed[ig] {
				placed[ig] = true
				body, err := runGit(ctx, "", nil, "--git-dir="+pd, "cat-file", "blob", e.sha)
				if err != nil {
					return nil, err
				}
				if err := os.WriteFile(filepath.Join(scratch, filepath.FromSlash(ig)), body, 0o600); err != nil {
					return nil, err
				}
			}
			if i < len(parts)-1 {
				dir += parts[i] + "/"
			}
		}
	}
	// The user's global ignore file is core.excludesFile wherever it is set (the
	// repository's config, the user's, an include) and, when none is, git's own
	// default location, which the scratch repository finds as the work tree does.
	args := []string{"check-ignore", "--no-index", "-z", "--stdin"}
	if p, err := runGit(ctx, top, nil, "config", "--type=path", "--get", "core.excludesFile"); err == nil {
		if f := strings.TrimSpace(string(p)); f != "" {
			if !filepath.IsAbs(f) {
				f = filepath.Join(top, f)
			}
			args = append([]string{"-c", "core.excludesFile=" + f}, args...)
		}
	}
	res, err := runGitInput(ctx, scratch, strings.Join(paths, "\x00")+"\x00", args...)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return out, nil // none of them is ignored
		}
		return nil, err
	}
	for _, p := range bytes.Split(res, []byte{0}) {
		if len(p) > 0 {
			out[string(p)] = true
		}
	}
	return out, nil
}

// content is the git object id a path's current content has: raw as the
// snapshot stored it (the bytes on disk, no conversion), and norm as git would
// stage it with the repository's own configuration (end-of-line attributes,
// autocrlf, working-tree-encoding). They differ for a file the checkout
// converted (core.autocrlf=true writes CRLF for an LF blob), where the blob in
// HEAD or the index is the norm one.
type content struct{ raw, norm string }

// is reports whether either form of the content satisfies match.
func (c content) is(match func(id string) bool) bool { return match(c.raw) || match(c.norm) }

// currentBlobs returns the git object ids each path's content has now: "" for a
// missing file, a link's target for a symlink, and git's own hash for a regular
// file, both as the snapshot stored it and as the repository's configuration
// stores it. No content filter runs: the caller has refused a work tree where
// one applies, and the raw form is hashed with --no-filters whatever the
// attributes say. Paths are passed to git as arguments, never one per line, so a
// name with a newline or a quote is hashed like any other.
func currentBlobs(ctx context.Context, top string, paths []string, drivers map[string]bool) (map[string]content, error) {
	out := map[string]content{}
	var files []string
	for _, p := range paths {
		abs := filepath.Join(top, filepath.FromSlash(p))
		info, err := os.Lstat(longPath(abs))
		switch {
		case err != nil:
			out[p] = content{}
		case info.Mode()&fs.ModeSymlink != 0:
			t, err := os.Readlink(longPath(abs))
			if err != nil {
				out[p] = content{"unreadable", "unreadable"}
				continue
			}
			h := sha1.New() //nolint:gosec
			fmt.Fprintf(h, "blob %d\x00%s", len(t), filepath.ToSlash(t))
			id := hex.EncodeToString(h.Sum(nil))
			out[p] = content{id, id}
		case info.IsDir():
			out[p] = content{"directory", "directory"}
		case !info.Mode().IsRegular():
			out[p] = content{"special", "special"} // a pipe or device is never read
		default:
			files = append(files, p)
		}
	}
	if len(files) == 0 {
		return out, nil
	}
	raw, err := hashObjects(ctx, top, nil, nil, []string{"--no-filters"}, files)
	if err != nil {
		return nil, err
	}
	// The normalised form applies git's end-of-line and encoding conversions
	// but no filter driver: each configured driver is switched off for the call,
	// whatever file it is attributed to (an ignored file is outside the check
	// that refuses a work tree where a filter applies), and "required" with it,
	// so that a driver that is off is not an error.
	norm, err := hashObjects(ctx, top, nil, driversOff(drivers), nil, files)
	if err != nil {
		return nil, err
	}
	for i, p := range files {
		out[p] = content{raw[i], norm[i]}
	}
	return out, nil
}

// driversOff is the git configuration that disables every filter driver.
func driversOff(drivers map[string]bool) []string {
	names := make([]string, 0, len(drivers))
	for n := range drivers {
		names = append(names, n)
	}
	sort.Strings(names)
	var cfg []string
	for _, n := range names {
		for _, k := range []string{"clean", "smudge", "process"} {
			cfg = append(cfg, "-c", "filter."+n+"."+k+"=")
		}
		cfg = append(cfg, "-c", "filter."+n+".required=false")
	}
	return cfg
}

// Result is what applying a plan did.
type Result struct {
	Restored  []string `json:"restored"`
	Deleted   []string `json:"deleted"`
	Refused   []string `json:"refused"`
	Failed    []string `json:"failed"`
	Safety    string   `json:"safety_snapshot,omitempty"`
	HeadMoved string   `json:"head_was,omitempty"`
	// StalePreview is set when the conflicts are no longer the ones the
	// developer was shown: nothing was written.
	StalePreview bool `json:"stale_preview,omitempty"`
}

func emptyResult() Result {
	// Every list is an array in the JSON the desktop app reads, never null.
	return Result{Restored: []string{}, Deleted: []string{}, Refused: []string{}, Failed: []string{}}
}

// ApplyIfUnchanged plans the restore now and carries it out. When overwriteChanged
// is set the conflicts are replaced only while their digest (Plan.ConflictsDigest)
// is still previewed, the one the developer was shown; if they have changed, or a
// new one has appeared, nothing at all is written and the result says so.
func ApplyIfUnchanged(ctx context.Context, o Options, s Snapshot, overwriteChanged bool, previewed string) (Plan, Result, error) {
	p, err := PlanRestore(ctx, o.Home, s)
	if err != nil {
		return p, emptyResult(), err
	}
	if overwriteChanged && p.ConflictsDigest() != previewed {
		res := emptyResult()
		res.StalePreview = true
		return p, res, nil
	}
	res, err := Apply(ctx, o, p, overwriteChanged)
	return p, res, err
}

// Apply carries out a plan. Conflicting files are refused unless
// overwriteChanged is set; before any is overwritten the work tree as it is
// now is itself snapshotted, so the restore can be undone.
func Apply(ctx context.Context, o Options, p Plan, overwriteChanged bool) (Result, error) {
	res := emptyResult()
	r, err := inspect(ctx, p.Snapshot.Repo)
	if err != nil {
		return res, err
	}
	pd := privateDir(o.Home, p.Snapshot.Repo)
	changes := p.Safe()
	if overwriteChanged {
		changes = p.Changes
	} else {
		for _, c := range p.Conflicts() {
			res.Refused = append(res.Refused, c.Path)
		}
	}
	if len(changes) == 0 {
		return res, nil
	}
	if overwriteChanged && len(p.Conflicts()) > 0 {
		o2 := o
		o2.Trigger = []string{"restore"}
		// What is about to be overwritten is saved even if an ignore rule covers
		// it, and checked to be in the saved tree: a backup that lacks the file it
		// is for is no backup.
		var force []string
		for _, c := range p.Conflicts() {
			force = append(force, c.Path)
		}
		s, err := take(ctx, o2, r.top, force)
		if err != nil {
			return res, fmt.Errorf("could not save the current state before overwriting newer work: %w", err)
		}
		if err := backupHolds(ctx, pd, s, p.Conflicts()); err != nil {
			return res, fmt.Errorf("could not save the current state before overwriting newer work: %w", err)
		}
		res.Safety = s.ID
	}
	top, err := filepath.EvalSymlinks(r.top)
	if err != nil {
		return res, err
	}
	symlinks := symlinksConfigured(ctx, r.top)
	for _, c := range changes {
		abs, err := safeJoin(top, c.Path)
		if err != nil {
			res.Failed = append(res.Failed, c.Path)
			continue
		}
		switch {
		case c.Action == ActionDelete || c.Blob == "":
			// A conflict whose file the snapshot did not have is replaced by removing it.
			if err := os.Remove(longPath(abs)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				res.Failed = append(res.Failed, c.Path)
				continue
			}
			res.Deleted = append(res.Deleted, c.Path)
		default:
			if err := writeBlob(ctx, pd, c, abs, symlinks); err != nil {
				res.Failed = append(res.Failed, c.Path)
				continue
			}
			res.Restored = append(res.Restored, c.Path)
		}
	}
	if p.Snapshot.Head != "" && r.head != p.Snapshot.Head {
		res.HeadMoved = p.Snapshot.Head
	}
	return res, nil
}

// backupHolds checks that every file a restore is about to overwrite is in the
// saved tree. A file that is gone, a directory or unreadable has nothing to save.
func backupHolds(ctx context.Context, pd string, s Snapshot, conflicts []Change) error {
	saved, err := tree(ctx, pd, s.Tree)
	if err != nil {
		return err
	}
	for _, c := range conflicts {
		if c.Current == CurrentAbsent || len(c.Current) < 40 {
			continue // missing, a directory, a special file or unreadable
		}
		if _, ok := saved[c.Path]; !ok {
			return fmt.Errorf("%s is not in the saved state", c.Path)
		}
	}
	return nil
}

// The calls writeBlob makes that fail differently by platform; a test replaces
// them to reach the paths a Windows work tree takes.
var (
	osSymlink   = os.Symlink
	osRename    = os.Rename
	restoreGOOS = runtime.GOOS
)

// symlinksConfigured reports whether git writes a symbolic link as a link in
// this repository: core.symlinks, true when it says nothing. Where it is false
// (git for Windows sets it when the account may not create links) git writes the
// link's target as a plain file, and so does a restore.
func symlinksConfigured(ctx context.Context, top string) bool {
	out, err := runGit(ctx, top, nil, "config", "--type=bool", "--get", "core.symlinks")
	return err != nil || strings.TrimSpace(string(out)) != "false"
}

// errNoSymlink is a link that could not be created at all.
var errNoSymlink = errors.New("symbolic links are not available here")

func writeBlob(ctx context.Context, pd string, c Change, abs string, symlinks bool) error {
	data, err := runGit(ctx, "", nil, "--git-dir="+pd, "cat-file", "blob", c.Blob)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(longPath(filepath.Dir(abs)), 0o755); err != nil {
		return err
	}
	if c.Mode == "120000" && symlinks {
		err := writeLink(string(data), abs)
		if !errors.Is(err, errNoSymlink) {
			return err
		}
		// No privilege or no file system support for links: git writes the
		// target as a plain file where it cannot make a link, and so does this.
	}
	perm := os.FileMode(0o644)
	if c.Mode == "100755" {
		perm = 0o755
	} else if c.Mode != "120000" {
		if info, err := os.Lstat(longPath(abs)); err == nil && info.Mode().IsRegular() {
			perm = info.Mode().Perm()
		}
	}
	// The temporary file is created exclusively with a name nobody can predict,
	// so a file or a symlink an agent left beside the target is neither written
	// through nor clobbered; the rename then replaces the target itself, never
	// what a symlink at the target points to.
	f, err := os.CreateTemp(longPath(filepath.Dir(abs)), ".openbox-restore-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, perm)
	}
	if werr == nil {
		werr = replaceFile(tmp, longPath(abs))
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	return nil
}

// writeLink puts a symbolic link at abs. It is made beside the target under a
// name of its own and renamed over it, so that a link that cannot be made
// leaves what is at abs where it is. A link that cannot be created at all is
// errNoSymlink.
func writeLink(target, abs string) error {
	f, err := os.CreateTemp(longPath(filepath.Dir(abs)), ".openbox-restore-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	f.Close()
	if err := os.Remove(tmp); err != nil {
		return err
	}
	if err := osSymlink(target, tmp); err != nil {
		return fmt.Errorf("%w: %v", errNoSymlink, err)
	}
	if err := replaceFile(tmp, longPath(abs)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// replaceFile moves tmp onto abs. The file at abs is never removed before its
// replacement is in place: where a rename over an existing file can fail on
// Windows (a read-only target, one another process is closing), the target is
// moved aside, the replacement renamed into place, and the target put back if
// that fails too. The caller removes tmp when this fails.
func replaceFile(tmp, abs string) error {
	err := osRename(tmp, abs)
	if err == nil || restoreGOOS != "windows" {
		return err
	}
	aside := tmp + ".old"
	if aerr := osRename(abs, aside); aerr != nil {
		return err
	}
	if err2 := osRename(tmp, abs); err2 != nil {
		if rerr := osRename(aside, abs); rerr != nil {
			return fmt.Errorf("%w (the original file is kept as %s)", err2, aside)
		}
		return err2
	}
	_ = os.Remove(aside)
	return nil
}

// safeJoin joins a repository-relative path onto the work tree and refuses a
// path that leaves it, by ".." or through a symlink, and one that names git's
// own directory under any spelling a file system folds onto it.
func safeJoin(top, rel string) (string, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") && runtime.GOOS != "windows" {
		return "", fmt.Errorf("unsafe path")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(rel, "\\", "/"), "/") {
		if seg == "" || seg == ".." || isGitDirName(seg) {
			return "", fmt.Errorf("unsafe path")
		}
	}
	if resolved, err := filepath.EvalSymlinks(top); err == nil {
		top = resolved
	}
	abs := filepath.Join(top, filepath.FromSlash(rel))
	dir := filepath.Dir(abs)
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			if rel, err := filepath.Rel(top, resolved); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("path leaves the work tree")
			}
			break
		}
		next := filepath.Dir(dir)
		if next == dir {
			break
		}
		dir = next
	}
	return abs, nil
}

// isGitDirName reports whether a path segment is git's directory under a name a
// file system treats as the same: any case (.GIT), the NTFS short name (git~1),
// trailing dots and spaces that NTFS and Windows drop (".git.", ".git "), an
// alternate data stream suffix (".git::$INDEX_ALLOCATION"), and the code points
// HFS+ ignores. It applies on every platform: the work tree may live on a
// shared or removable volume, and the check costs nothing.
func isGitDirName(seg string) bool {
	var b strings.Builder
	for _, r := range seg {
		switch {
		case r >= 0x200c && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x206a && r <= 0x206f, r == 0xfeff:
			continue // ignorable on HFS+
		}
		b.WriteRune(r)
	}
	s := strings.ToLower(b.String())
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimRight(s, ". ")
	return s == ".git" || s == "git~1"
}
