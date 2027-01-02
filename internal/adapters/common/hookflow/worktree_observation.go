package hookflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	worktreeDigestVersion = 2 // Version one normalized whitespace before hashing.
	observationTTL        = time.Hour
	observationClose      = 50 * time.Millisecond
	maxObservedPaths      = 16_000
	maxObservedChanges    = 128
	maxObservedText       = 1500 << 10
	maxObservedRead       = 48 << 20
	maxObservedFile       = 512 << 10
	maxWorktreeRegistry   = 12 << 20
	maxWorktreeCalls      = 64
)

var observationDeadline = 750 * time.Millisecond

// UseObservationDeadlineForTest keeps a slow machine from deciding a test.
func UseObservationDeadlineForTest(d time.Duration) (restore func()) {
	old := observationDeadline
	observationDeadline = d
	return func() { observationDeadline = old }
}

// WorktreeTool identifies a native invocation. Capture permits retained,
// redacted text; pairing and path evidence need no captured tool bodies.
type WorktreeTool struct {
	MCP                                *constraints.MCPInvocation `json:"-"`
	Class                              ToolClass
	Scope                              constraints.Scope
	Thread, Agent, Turn, Cwd, Tool, ID string
	Input                              json.RawMessage
	Response                           json.RawMessage
	Capture                            bool
	// InProgress is a provider result that does not close execution (a
	// yielded or background shell, for example).
	InProgress bool
	Failed     bool
}

func (t WorktreeTool) key() string { return nativeToolKey(t.Scope, t.Thread, t.Agent, t.ID) }
func (t WorktreeTool) fingerprint() string {
	return constraints.NewAttempt(t.Tool, t.Input, t.Cwd, t.ID).Fingerprint
}

func observedShell(tool string) bool {
	return check.KindOf(tool) == check.KindShell || tool == "bash_input"
}

func (t WorktreeTool) observationKind() string {
	if t.Class.Kind == client.ToolFile {
		if t.Class.Sem == "file_write" {
			return check.KindFileWrite
		}
		return check.KindFile
	}
	if observedShell(t.Tool) {
		return check.KindShell
	}
	return check.KindOf(t.Tool)
}

type worktreeFile struct {
	Mode   fs.FileMode
	Size   int64
	Stamp  int64
	Digest string  `json:",omitempty"`
	Text   *string `json:",omitempty"`
	Reason string  `json:",omitempty"`
}

type worktreeSnapshot struct {
	Files map[string]worktreeFile
	Gap   string `json:",omitempty"`
}

type worktreeRegistry struct {
	Version  int
	Checkout string
	Active   *window `json:",omitempty"`
	// A background job outlives its native result. Rotation can likewise leave
	// members of a previous window running.
	Background []windowMember `json:",omitempty"`
	Carry      []windowMember `json:",omitempty"`
}

func observationRoots(t WorktreeTool, declared []string) ([]string, string) {
	dirs, ok := constraints.RunDirs(t.Tool, t.Input, t.Cwd)
	if !ok {
		return nil, "run_directory_unknown"
	}
	for _, path := range declared {
		parent := filepath.Dir(path)
		for filepath.IsAbs(parent) {
			if _, err := os.Stat(parent); err == nil {
				dirs = append(dirs, parent)
				break
			}
			next := filepath.Dir(parent)
			if next == parent {
				break
			}
			parent = next
		}
	}
	var roots []string
	for _, dir := range dirs {
		root, err := sessionstate.CanonicalCheckout(dir)
		if err != nil || slices.Contains(roots, root) {
			continue
		}
		if _, err = os.Lstat(filepath.Join(root, ".git")); err != nil {
			continue
		}
		if len(roots) == 3 {
			return sortRegistryRoots(roots), "checkout_limit"
		}
		roots = append(roots, root)
	}
	if len(roots) == 0 {
		return nil, "no_checkout"
	}
	return sortRegistryRoots(roots), ""
}

func sortRegistryRoots(roots []string) []string {
	slices.SortFunc(roots, func(a, b string) int { return strings.Compare(constraints.TextHash(a), constraints.TextHash(b)) })
	return roots
}

func worktreeObservationDir() (string, error) {
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "worktree-observation"), nil
}

func worktreeObservationLock(dir, key string) *flock.Flock {
	// A fixed set of stripes avoids leaving one lock inode per checkout.
	return flock.New(filepath.Join(dir, key[:2]+".lock"))
}

type worktreeRegistryUpdate func(*worktreeRegistry, time.Time) bool

func editWorktreeRegistry(ctx context.Context, key string, update worktreeRegistryUpdate) error {
	return withWorktreeRegistry(ctx, key, false, update)
}

func withWorktreeRegistry(ctx context.Context, key string, finishing bool, update worktreeRegistryUpdate) error {
	dir, err := worktreeObservationDir()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock := worktreeObservationLock(dir, key)
	acquired, err := lock.TryLockContext(ctx, 5*time.Millisecond)
	if !acquired && finishing && errors.Is(err, context.DeadlineExceeded) {
		// A previous checkout may have used the entire scan deadline. A
		// terminal event can still settle an uncontended registry without
		// waiting or starting another scan.
		acquired, err = lock.TryLock()
	}
	if !acquired {
		if err != nil {
			return err
		}
		return ctx.Err()
	}
	defer lock.Close()
	path := filepath.Join(dir, key+".json")
	reg := worktreeRegistry{}
	raw, err := devconfig.ReadRegularNoFollow(path, maxWorktreeRegistry)
	switch {
	case err == nil:
		if err = json.Unmarshal(raw, &reg); err != nil {
			return err
		}
		if reg.Version != 1 && reg.Version != worktreeDigestVersion {
			reg = worktreeRegistry{}
		} else if constraints.TextHash(reg.Checkout) != key {
			return errors.New("invalid checkout registry")
		} else if reg.Version == 1 && reg.Active != nil {
			// Membership remains valid across an upgrade. A normalized digest
			// cannot prove equality with a digest of the original bytes.
			reg.Active.Before = nil
			reg.Active.gap("baseline_digest_version")
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	now := time.Now().UTC()
	if !update(&reg, now) {
		return nil
	}
	if reg.Active == nil && len(reg.Carry) == 0 && len(reg.Background) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	reg.Version = worktreeDigestVersion
	raw, err = json.Marshal(reg)
	if err != nil {
		return err
	}
	if len(raw) > maxWorktreeRegistry {
		return errors.New("worktree observation registry exceeds size limit")
	}
	return atomicWriteFile(path, raw, 0600)
}

func beginWindowEvent(t WorktreeTool, res ApplyResult) windowEvent {
	kind := t.observationKind()
	ev := windowEvent{Kind: "begin", Member: t.key(), ID: t.ID, Session: t.Scope.Key(), Agent: t.Agent, Turn: correlationID(t.Turn), ToolKind: kind,
		Fingerprint: t.fingerprint(), Rewritten: res.Redacted}
	if res.Redacted && res.WriteState == "complete" && res.rewrittenInput != nil {
		ev.RewriteFingerprint = constraints.NewAttempt(t.Tool, *res.rewrittenInput, t.Cwd, t.ID).Fingerprint
	}
	if ev.Member == "" {
		ev.Member = constraints.NewUID()
	}
	ev.DeclaredPaths = declaredWorktreePaths(t)
	return ev
}

func declaredWorktreePaths(t WorktreeTool) []string {
	if t.observationKind() != check.KindFileWrite {
		return nil
	}
	var paths []string
	for _, change := range constraints.Normalise(t.Tool, t.Input, t.Cwd, func(string) ([]byte, error) { return nil, fs.ErrPermission }) {
		for _, path := range []string{change.Path, change.OldPath} {
			if filepath.IsAbs(path) && !slices.Contains(paths, path) && len(paths) < maxObservedChanges {
				paths = append(paths, path)
			}
		}
	}
	return paths
}

type worktreeCapturePlan struct {
	readLimit int // Zero uses the ordinary per-tool budget.
	private   bool
	targets   []string
	readOnly  bool
}

// shellCapturePlan selects candidate before-images. Membership, checkout
// discovery and comparison still depend on the observed window.
func shellCapturePlan(t WorktreeTool) worktreeCapturePlan {
	command, ok := shellcmd.FromToolInput(t.Input)
	if !ok || !observedShell(t.Tool) {
		return worktreeCapturePlan{}
	}
	dir, ok := constraints.ShellRunDir(t.Tool, t.Input, t.Cwd)
	if !ok || !filepath.IsAbs(dir) {
		return worktreeCapturePlan{}
	}
	home, _ := os.UserHomeDir()
	effect := shellcmd.Effect(shellcmd.Parse(command, constraints.Canonical(dir), home))
	var paths []string
	for _, change := range effect.Changes {
		if !change.Possible && change.Coverage != check.CoverageUnavailable && filepath.IsAbs(change.Path) {
			paths = append(paths, change.Path)
			if len(paths) == maxObservedChanges {
				break
			}
		}
	}
	return worktreeCapturePlan{targets: paths, readOnly: effect.Kind == shellcmd.EffectReadsOnly}
}

// BeginWorktreeObservation registers native members before reading a baseline.
// A concurrent join is therefore visible even when the initial scan is slow.
func BeginWorktreeObservation(ctx context.Context, t WorktreeTool, res ApplyResult) {
	if !localConstraintsOn() || t.Scope.SessionID == "" || responsePhase(res) == constraints.AttemptRefused {
		return
	}
	ev := beginWindowEvent(t, res)
	ev.Provider = t.Scope.Provider
	ev.Invocation = TraceActivityFrom(ctx).InvocationID
	if ev.ToolKind == check.KindFile {
		return
	}
	roots, gap := observationRoots(t, ev.DeclaredPaths)
	if len(roots) == 0 {
		return
	}
	state, stateErr := constraints.Load(t.Scope)
	if stateErr == nil {
		rev := observedGoalRevision(state, ev.Member, ev.Fingerprint)
		ev.GoalRevision = &rev
	}
	ctx, cancel := context.WithTimeout(ctx, observationDeadline)
	defer cancel()
	type opening struct{ root, id string }
	var openings []opening
	var closed []WorktreeEffect
	for _, root := range roots {
		key := constraints.TextHash(root)
		var opened string
		var settled []WorktreeEffect
		err := editWorktreeRegistry(ctx, key, func(reg *worktreeRegistry, now time.Time) bool {
			ev.At = now
			reg.Checkout = root
			changed := reg.expire(ctx, now, t.Scope.Key(), &settled)
			w := reg.Active
			rotated := false
			if w != nil && len(w.Members) >= maxWorktreeCalls && w.member(ev.Member) == nil {
				w.apply(ev)
				for _, m := range w.Members {
					if !m.Done {
						reg.Carry = append(reg.Carry, m)
					}
				}
				settled = append(settled, reg.close(ctx, t.Capture))
				w = nil
				rotated = true
			}
			if w == nil {
				if ev.ToolKind != check.KindShell && !rotated {
					return changed
				}
				w = &window{ID: constraints.NewUID(), Checkout: root, Capture: t.Capture}
				w.Overlapping = append(slices.Clone(reg.Carry), reg.Background...)
				if rotated && ev.ToolKind != check.KindShell {
					w.AllowJoin = true
				}
				if len(reg.Carry) > 0 {
					w.BaselineUncertain = true
					w.gap("baseline_uncertain")
				}
				if len(reg.Background) > 0 {
					w.gap("background_member")
				}
				reg.Active = w
				opened = w.ID
			}
			if w.member(ev.Member) != nil {
				return changed
			}
			w.apply(ev)
			if responsePhase(res) == constraints.AttemptUnresolved && ev.RewriteFingerprint == "" {
				w.BaselineUncertain = true
				w.gap("baseline_uncertain")
			}
			if !t.Capture {
				w.Capture = false
				discardSnapshotText(w.Before)
			}
			if gap != "" {
				w.gap(gap)
			}
			if t.key() == "" {
				w.BaselineUncertain = true
				w.gap("missing_native_identity")
			}
			return true
		})
		if err != nil {
			traceRegistrationFailure(ctx, "member", err)
			continue
		}
		closed = append(closed, settled...)
		if opened != "" {
			openings = append(openings, opening{root, opened})
		}
	}
	var plan worktreeCapturePlan
	if len(openings) > 0 && t.Capture && !res.Redacted {
		plan = shellCapturePlan(t)
	}
	for _, opening := range openings {
		var before *worktreeSnapshot
		revision := 0
		if ev.GoalRevision != nil {
			revision = *ev.GoalRevision
			before = scanWorktreeSnapshot(ctx, opening.root, t.Capture, nil, plan)
		}
		closeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), observationClose)
		err := editWorktreeRegistry(closeCtx, constraints.TextHash(opening.root), func(reg *worktreeRegistry, _ time.Time) bool {
			w := reg.Active
			if w == nil || w.ID != opening.id {
				return false
			}
			if !w.Capture {
				discardSnapshotText(before)
			}
			w.Before, w.GoalRevision = before, revision
			w.apply(windowEvent{Kind: "scan_done"})
			return true
		})
		done()
		if err != nil {
			traceRegistrationFailure(ctx, "baseline", err)
		}
	}
	for _, e := range closed {
		settleClosedWindow(TraceActivityFrom(ctx), t.Scope, e)
	}
}

// Report structural failure only. Registry and Git errors may contain paths.
func traceRegistrationFailure(ctx context.Context, phase string, err error) {
	reason := "observation_state"
	if errors.Is(err, context.DeadlineExceeded) {
		reason = "deadline"
	} else if errors.Is(err, context.Canceled) {
		reason = "canceled"
	}
	TraceActivityFrom(ctx).Emit(trace.Record{Stage: "worktree.registration", Outcome: "unavailable", Detail: map[string]any{"phase": phase, "reason": reason}})
}

func discardSnapshotText(s *worktreeSnapshot) {
	if s == nil {
		return
	}
	for path, f := range s.Files {
		f.Text = nil
		f.Reason = "content_capture_off"
		s.Files[path] = f
	}
}

func observedGoalRevision(state constraints.State, key, fingerprint string) int {
	for _, staged := range state.PostJudgements {
		if staged.ID == key && staged.Status == constraints.PostJudgeStaged && staged.Fingerprint == fingerprint {
			return staged.GoalRevision
		}
	}
	if attempt, ok := state.ToolAttempts[key]; ok && attempt.Fingerprint == fingerprint {
		return attempt.Revision
	}
	return state.EffectiveGoal().Revision
}

// boundedPathOutput refuses oversized Git output before allocation or parsing.
type boundedPathOutput struct{ bytes.Buffer }

func (b *boundedPathOutput) Write(p []byte) (int, error) {
	if len(p) > (2<<20)-b.Len() {
		return 0, errors.New("worktree path listing exceeds size limit")
	}
	return b.Buffer.Write(p)
}

func scanWorktree(ctx context.Context, root string, capture bool) *worktreeSnapshot {
	return scanWorktreeWithBaseline(ctx, root, capture, nil)
}

func scanWorktreeWithBaseline(ctx context.Context, root string, capture bool, prior *worktreeSnapshot) *worktreeSnapshot {
	return scanWorktreeSnapshot(ctx, root, capture, prior, worktreeCapturePlan{})
}

func scanWorktreeSnapshot(ctx context.Context, root string, capture bool, prior *worktreeSnapshot, plan worktreeCapturePlan) *worktreeSnapshot {
	start := time.Now()
	snapshot := &worktreeSnapshot{Files: make(map[string]worktreeFile)}
	seen := make(map[string]struct{})
	measurementFinishedInTime := false
	// Each duration is structural. No filenames, command text or captured bytes
	// are needed to distinguish Git startup from file measurement or redaction.
	phase, phaseStart := "open", start
	phases := make(map[string]int64)
	next := func(name string) {
		now := time.Now()
		phases[phase] += now.Sub(phaseStart).Milliseconds()
		phase, phaseStart = name, now
	}
	budget := int64(-1)
	if deadline, ok := ctx.Deadline(); ok {
		budget = max(0, deadline.Sub(start).Milliseconds())
	}
	defer func() {
		next("done")
		if !measurementFinishedInTime && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			snapshot.Gap = "snapshot_deadline"
		}
		outcome := "complete"
		detail := map[string]any{"elapsed_ms": time.Since(start).Milliseconds(), "paths": len(seen), "phases_ms": phases, "budget_ms": budget}
		if snapshot.Gap != "" {
			outcome = "partial"
			detail["reason"] = snapshot.Gap
		}
		if !plan.private {
			TraceActivityFrom(ctx).Emit(trace.Record{Stage: "worktree.snapshot", Outcome: outcome, Detail: detail})
		}
	}()
	dir, err := os.OpenRoot(root)
	if err != nil {
		snapshot.Gap = "worktree_unavailable"
		return snapshot
	}
	defer dir.Close()
	next("git")
	git := gitexec.CommandContext(ctx, "--no-optional-locks", "-C", root,
		"ls-files", "--cached", "--others", "--exclude-standard", "-z")
	git.Env = slices.DeleteFunc(git.Env, func(v string) bool { return strings.HasPrefix(strings.ToUpper(v), "GIT_") })
	var output boundedPathOutput
	git.Stdout = &output
	if git.Run() != nil {
		snapshot.Gap = "path_listing_unavailable"
		return snapshot
	}
	next("redactor")
	var redactor *decision.Redactor
	if capture {
		redactor = decision.NewRedactor()
	}
	next("prepare")
	readBudget, textBudget := plan.readLimit, maxObservedText
	if readBudget == 0 {
		readBudget = maxObservedRead
	}
	recaptureBudget := maxObservedText
	named := make(map[string]bool, len(plan.targets))
	for _, path := range plan.targets {
		if rel, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(rel) {
			named[rel] = true
		}
	}
	stamps, cachePath := make(map[string]worktreeStamp), ""
	if !plan.private {
		stamps, cachePath = loadWorktreeStamps(root)
	}
	// On the first known read, establish exact file digests before spending
	// the scan deadline checking optional before-text. Candidates share the
	// retention budget and never enter a snapshot until redaction succeeds.
	var candidates *[]worktreeTextCandidate
	if capture && plan.readOnly && len(stamps) == 0 {
		candidates = new([]worktreeTextCandidate)
	}
	dirty := false
	var scratch []byte
	if plan.private && !capture {
		scratch = make([]byte, worktreeHashChunk)
	}
	statDir := worktreeStatDirectory{root: dir}
	next("measure")
	for raw := range bytes.SplitSeq(output.Bytes(), []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		if ctx.Err() != nil || len(seen) >= maxObservedPaths {
			snapshot.Gap = "snapshot_limit"
			break
		}
		rel := filepath.FromSlash(string(raw))
		if _, ok := seen[rel]; ok {
			continue
		}
		seen[rel] = struct{}{}
		if !filepath.IsLocal(rel) || !utf8.Valid(raw) || len(raw) > 4096 {
			snapshot.Gap = "unreadable_path"
			continue
		}
		info, err := statDir.stat(rel)
		if err != nil {
			switch {
			case errors.Is(err, errWorktreeParentChanged):
				snapshot.Files = nil
				snapshot.Gap = "path_listing_unavailable"
				return snapshot
			case errors.Is(err, errWorktreeLinkedParent):
				snapshot.Files[rel] = worktreeFile{Reason: "unverified_parent"}
				snapshot.Gap = "incomplete_snapshot"
			case !errors.Is(err, fs.ErrNotExist):
				snapshot.Files[rel] = worktreeFile{Reason: "unreadable_file"}
				snapshot.Gap = "incomplete_snapshot"
			}
			continue
		}
		id := ""
		var changed int64
		if info.Mode().IsRegular() {
			id, changed = worktreeFileID(dir, rel, info)
		}
		old, cached := stamps[rel]
		if cached {
			if file, ok := cachedWorktreeFile(old, id, changed, info, start, prior, rel, capture, &textBudget); ok {
				// A stamp has no before-text. Read named targets and recently
				// edited files under the same bounded capture policy.
				recent := old.EditedInWindow && start.Sub(time.Unix(0, changed)) < observationTTL
				recapture := capture && prior == nil && (named[rel] || recent) &&
					info.Size() <= int64(min(maxObservedFile, textBudget, readBudget, recaptureBudget))
				if !recapture {
					snapshot.Files[rel] = file
					continue
				}
				recaptureBudget -= int(info.Size())
			}
			delete(stamps, rel)
			dirty = true
		}
		captureFile := capture
		if prior != nil {
			// A missing before-image cannot support an edit diff. An absent
			// entry can establish creation only with a complete listing.
			before, listed := prior.Files[rel]
			captureFile = capture && (listed && before.Text != nil || !listed && !prior.incompleteListing())
		}
		readRoot, readPath := dir, rel
		if scratch != nil {
			// Hash through the same pinned directory used for the initial stat.
			// Its identity and canonical path are checked again on release.
			readRoot, readPath = statDir.dir, filepath.Base(rel)
		}
		file := measureWorktreeFile(ctx, readRoot, readPath, info, changed, redactor, captureFile, &readBudget, &textBudget, candidates, scratch)
		snapshot.Files[rel] = file
		if file.Digest == "" {
			snapshot.Gap = "incomplete_snapshot"
		} else if !plan.private && id != "" && len(stamps) < maxObservedPaths {
			edited := old.EditedInWindow
			if prior != nil && prior.Gap == "" {
				before, existed := prior.Files[rel]
				edited = edited || !existed || before.Digest != "" && before.Digest != file.Digest
			}
			stamps[rel] = worktreeStamp{EditedInWindow: edited, Mode: file.Mode, Size: file.Size, Stamp: file.Stamp, Changed: changed, Inode: id, Digest: file.Digest}
			dirty = true
		}
	}
	if !statDir.release() {
		snapshot.Files = nil
		snapshot.Gap = "path_listing_unavailable"
		return snapshot
	}
	// All required path and digest checks have finished. Cache housekeeping and
	// optional text filtering must not invalidate evidence measured in time.
	measurementFinishedInTime = ctx.Err() == nil
	if measurementFinishedInTime && snapshot.Gap != "snapshot_limit" {
		for rel := range stamps {
			if _, exists := snapshot.Files[rel]; !exists {
				delete(stamps, rel)
				dirty = true
			}
		}
	}
	next("save_cache")
	if dirty && !plan.private {
		persistWorktreeStamps(cachePath, stamps)
	}
	next("retain_text")
	if candidates != nil && ctx.Err() == nil {
		for _, candidate := range *candidates {
			if ctx.Err() != nil {
				break
			}
			file := snapshot.Files[candidate.path]
			file.Text, file.Reason = retainedWorktreeText(redactor, candidate.text)
			snapshot.Files[candidate.path] = file
		}
	}
	return snapshot
}

type worktreeTextCandidate struct{ path, text string }

var retainedWorktreeText = func(redactor *decision.Redactor, text string) (*string, string) {
	if RedactText(redactor, text) != text {
		return nil, "sensitive_content"
	}
	return &text, ""
}

var persistWorktreeStamps = saveWorktreeStamps
var readWorktreeBytes = devconfig.ReadRegularInRoot

func measureWorktreeFile(ctx context.Context, root *os.Root, path string, info os.FileInfo, changed int64, redactor *decision.Redactor, capture bool, readBudget, textBudget *int, candidates *[]worktreeTextCandidate, scratch []byte) worktreeFile {
	// A tracked file can remain in the index after an ancestor was replaced
	// by a symlink. Do not read through it.
	if scratch == nil {
		parent := filepath.Join(root.Name(), filepath.Dir(path))
		if constraints.Canonical(parent) != parent {
			return worktreeFile{Reason: "unverified_parent"}
		}
	}
	file := worktreeFile{Mode: info.Mode(), Size: info.Size(), Stamp: info.ModTime().UnixNano(), Reason: "non_regular_file"}
	if file.Mode&fs.ModeSymlink != 0 {
		// Measure the link entry itself. Its target may point outside the
		// worktree or contain private path information, so keep only a digest.
		target, err := root.Readlink(path)
		after, statErr := root.Lstat(path)
		switch {
		case err != nil:
			file.Reason = "unreadable_link"
		case statErr != nil || !os.SameFile(info, after) || after.Mode() != file.Mode ||
			after.Size() != file.Size || after.ModTime().UnixNano() != file.Stamp:
			file.Reason = "file_changed_during_snapshot"
		default:
			file.Digest = worktreeBytesDigest([]byte(target))
			file.Reason = "symlink_target"
		}
		return file
	}
	if !file.Mode.IsRegular() {
		return file
	}
	if file.Size > int64(*readBudget) {
		file.Reason = "file_read_limit"
		return file
	}
	// Charge the attempted read even when a race invalidates its result.
	*readBudget -= int(file.Size)
	var raw []byte
	var digest string
	var err error
	if file.Size > maxObservedFile || scratch != nil {
		digest, err = streamWorktreeDigest(ctx, root, path, info, scratch)
	} else {
		raw, err = readWorktreeBytes(root, path, file.Size)
		if err == nil && int64(len(raw)) != file.Size {
			err = io.ErrUnexpectedEOF
		}
	}
	if err != nil {
		file.Reason = "unreadable_file"
		return file
	}
	after, err := root.Lstat(path)
	if err != nil || !os.SameFile(info, after) || after.Mode() != file.Mode ||
		after.Size() != file.Size || after.ModTime().UnixNano() != file.Stamp {
		file.Reason = "file_changed_during_snapshot"
		return file
	}

	if changed != 0 {
		if _, current := worktreeFileID(root, path, after); current != changed {
			file.Reason = "file_changed_during_snapshot"
			return file
		}
	}
	if digest != "" {
		file.Digest = digest
		file.Reason = "content_capture_off"
		if file.Size > maxObservedFile {
			file.Reason = "retained_content_limit"
		}
		return file
	}
	file.Digest = worktreeBytesDigest(raw)
	switch {
	case !capture:
		file.Reason = "content_capture_off"
	case !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0:
		file.Reason = "non_text_file"
	case len(raw) > *textBudget:
		file.Reason = "retained_content_limit"
	default:
		text := string(raw)
		if candidates != nil {
			*candidates = append(*candidates, worktreeTextCandidate{path, text})
			file.Reason = "content_unavailable"
		} else {
			file.Text, file.Reason = retainedWorktreeText(redactor, text)
			if file.Text == nil {
				return file
			}
		}
		*textBudget -= len(text)
	}
	return file
}

func worktreeBytesDigest(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

const worktreeHashChunk = 32 << 10

// streamWorktreeDigest hashes the inspected descriptor, honoring the shared
// snapshot deadline between chunks. The caller validates the path again.
func streamWorktreeDigest(ctx context.Context, root *os.Root, path string, info os.FileInfo, buffer []byte) (string, error) {
	f, opened, err := devconfig.OpenRegularInRoot(root, path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if !os.SameFile(info, opened) || opened.Size() != info.Size() || !opened.ModTime().Equal(info.ModTime()) {
		return "", errors.New("file changed before hashing")
	}
	h := sha256.New()
	if len(buffer) == 0 {
		buffer = make([]byte, worktreeHashChunk)
	}
	for left := opened.Size(); left > 0; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := io.ReadFull(f, buffer[:min(int64(len(buffer)), left)])
		if err != nil {
			return "", err
		}
		h.Write(buffer[:n])
		left -= int64(n)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sameWorktreeFile(a, b worktreeFile) bool {
	if a.Mode != b.Mode || a.Size != b.Size {
		return false
	}
	if a.Digest != "" && b.Digest != "" {
		return a.Digest == b.Digest
	}
	return a.Stamp == b.Stamp
}

func (s *worktreeSnapshot) incompleteListing() bool {
	return s.Gap == "path_listing_unavailable" || s.Gap == "snapshot_limit" || s.Gap == "snapshot_deadline"
}

func compareWorktree(root string, a, b *worktreeSnapshot) ([]constraints.FileChange, bool) {
	var keys []string
	created, removed := map[string][]string{}, map[string][]string{}
	// Restrict rename inference to unambiguous identical bytes and mode.
	identity := func(f worktreeFile) string {
		if !f.Mode.IsRegular() || f.Digest == "" {
			return ""
		}
		return f.Mode.String() + f.Digest
	}
	for p, f := range a.Files {
		if _, ok := b.Files[p]; !ok {
			if b.incompleteListing() {
				continue
			}
			removed[identity(f)] = append(removed[identity(f)], p)
		}
		keys = append(keys, p)
	}
	for p, f := range b.Files {
		if _, ok := a.Files[p]; !ok {
			if a.incompleteListing() {
				continue
			}
			created[identity(f)] = append(created[identity(f)], p)
			keys = append(keys, p)
		}
	}
	slices.Sort(keys)
	var changes []constraints.FileChange
	for _, p := range keys {
		before, had := a.Files[p]
		after, has := b.Files[p]
		if had && has && sameWorktreeFile(before, after) {
			continue
		}
		op, from := constraints.OpEdit, ""
		switch {
		case !has:
			if b.incompleteListing() {
				continue
			}
			id := identity(before)
			if id != "" && len(removed[id]) == 1 && len(created[id]) == 1 {
				continue
			}
			op = constraints.OpDelete
		case !had:
			op = constraints.OpWrite
			id := identity(after)
			if id != "" && len(removed[id]) == 1 && len(created[id]) == 1 {
				op, from = constraints.OpRename, filepath.Join(root, removed[id][0])
				before, had = a.Files[removed[id][0]], true
			}
		}
		var reason, oldText, newText string
		if had && before.Text != nil {
			oldText = *before.Text
		}
		if has && after.Text != nil {
			newText = *after.Text
		}
		switch {
		case had && before.Text == nil || has && after.Text == nil:
			reason = devconfig.FirstNonEmpty(before.Reason, after.Reason, "content_unavailable")
		case had && has && before.Digest != "" && after.Digest != "" && before.Digest != after.Digest && oldText == newText:
			// Identical retained text cannot account for different raw bytes.
			reason = "redacted_content_gap"
		}
		if len(changes) == maxObservedChanges {
			return changes, true
		}
		change := constraints.ObservedChange(filepath.Join(root, p), from, op, reason, oldText, newText)
		if tooManyObservedLines(change.Added) || tooManyObservedLines(change.Removed) {
			change.Coverage, change.Reason = constraints.CoveragePathOnly, "diff_line_limit"
			change.Added, change.Removed = nil, nil
		}
		changes = append(changes, change)
	}
	return changes, false
}

func tooManyObservedLines(lines []string) bool {
	return len(lines) > checkinput.MaxLines || slices.ContainsFunc(lines, func(line string) bool {
		return len(line) > checkinput.MaxLineBytes
	})
}

// WorktreeEffect is measured over a native tool's observation window.
// Unhooked changes can occur in the same window.
type WorktreeEffect struct {
	before, after        *worktreeSnapshot
	independentJudgement bool
	evaluated            bool
	sets                 []windowRuleSet
	root                 string                      // The checkout, also without a window.
	owed                 []constraints.LateRuleCheck // As they were before this result.
	Window               *WindowEffect
	Additional           []WorktreeEffect
	Changes              []constraints.FileChange
	Outcome, Reason      string
	Findings, Gaps       []AgentNotice
	goalRevision         int
	pathGap              bool
	capture              bool
	failed               bool
}

func (e WorktreeEffect) attributableWindow() bool {
	return (e.Window == nil || e.Window.Single) && e.Outcome != "" && e.Outcome != "unavailable" && e.Reason != "missing_completion" && e.Reason != "execution_in_progress"
}

// FinishWorktreeObservation closes a matching window, preserving failure
// effects. An explicit native refusal never compares filesystem state.
func FinishWorktreeObservation(ctx context.Context, t WorktreeTool, refused bool) WorktreeEffect {
	if !localConstraintsOn() || t.Scope.SessionID == "" || t.observationKind() == check.KindFile {
		return WorktreeEffect{}
	}
	roots, gap := observationRoots(t, declaredWorktreePaths(t))
	shell := observedShell(t.Tool) && !refused
	if len(roots) == 0 {
		if shell {
			return WorktreeEffect{Outcome: "unavailable", Reason: gap}
		}
		return WorktreeEffect{}
	}
	key := t.key()
	if key == "" {
		if shell {
			return WorktreeEffect{Outcome: "unavailable", Reason: "missing_native_identity"}
		}
		return WorktreeEffect{}
	}
	// All roots share one scan budget and one short grace for registering
	// a proved completion when another process briefly holds a checkout lock.
	deadline := time.Now().Add(observationDeadline)
	settleCtx, settled := context.WithDeadline(ctx, deadline.Add(observationClose))
	defer settled()
	ctx, done := context.WithDeadline(ctx, deadline)
	defer done()
	var effects, closed []WorktreeEffect
	for _, root := range roots {
		var effect WorktreeEffect
		matched := false
		err := withWorktreeRegistry(settleCtx, constraints.TextHash(root), true, func(reg *worktreeRegistry, now time.Time) bool {
			changed := reg.expire(ctx, now, t.Scope.Key(), &closed)
			w := reg.Active
			carried := slices.IndexFunc(reg.Carry, func(m windowMember) bool { return m.Key == key })
			var m *windowMember
			if carried >= 0 {
				m = &reg.Carry[carried]
			} else if w != nil {
				m = w.member(key)
			}
			if m == nil || m.Done {
				return changed
			}
			matched = true
			fp := t.fingerprint()
			if m.Fingerprint != fp && (m.RewriteFingerprint == "" || m.RewriteFingerprint != fp) {
				effect = WorktreeEffect{Outcome: "unavailable", Reason: "input_mismatch"}
				return changed
			}
			background := !refused && (t.InProgress || shellIsAsync(t))
			if background {
				reg.Background = append(reg.Background, *m)
			}
			if carried >= 0 {
				reg.Carry = slices.Delete(reg.Carry, carried, carried+1)
				return true
			}
			if !t.Capture {
				w.Capture = false
				discardSnapshotText(w.Before)
			}
			if w.apply(windowEvent{Kind: "finish", Member: key, Background: background}) {
				if refused && len(w.Members) == 1 {
					reg.Active = nil
					return true
				}
				effect = reg.close(ctx, t.Capture)
				effect.failed = t.Failed
			}
			return true
		})
		if err != nil {
			effect = WorktreeEffect{Outcome: "unavailable", Reason: "observation_state"}
		} else if !matched && shell {
			effect = WorktreeEffect{Outcome: "unavailable", Reason: "missing_baseline"}
		}
		if effect.Outcome != "" {
			effect.root = root
			// Keep the structural receipt before processing another checkout or
			// evaluating rules for a window that expired alongside this one.
			emitWorktreeMembers(TraceActivityFrom(ctx), effect)
			effects = append(effects, effect)
		}
	}
	for _, e := range closed {
		settleClosedWindow(TraceActivityFrom(ctx), t.Scope, e)
	}
	if len(effects) == 0 {
		return WorktreeEffect{}
	}
	result := effects[0]
	result.Additional = effects[1:]
	return result
}

func (reg *worktreeRegistry) expire(ctx context.Context, now time.Time, session string, closed *[]WorktreeEffect) bool {
	stale := func(m windowMember) bool { return m.Session != session && now.Sub(m.At) >= memberLifetime }
	previous := len(reg.Background) + len(reg.Carry)
	reg.Background = slices.DeleteFunc(reg.Background, stale)
	reg.Carry = slices.DeleteFunc(reg.Carry, stale)
	changed := previous != len(reg.Background)+len(reg.Carry)
	if w := reg.Active; w != nil {
		pending := slices.ContainsFunc(w.Members, func(m windowMember) bool { return !m.Done && stale(m) })
		if w.apply(windowEvent{Kind: "expire", Session: session, At: now}) {
			*closed = append(*closed, reg.close(ctx, false))
		}
		changed = changed || pending
	}
	return changed
}

func (reg *worktreeRegistry) close(ctx context.Context, capture bool) WorktreeEffect {
	w := reg.Active
	reg.Active = nil
	result := finishWorktreeSnapshot(ctx, reg.Checkout, w, capture && w.Capture)
	out := &WindowEffect{ID: w.ID, Checkout: reg.Checkout, Single: w.single(), Gaps: slices.Clone(w.Gaps), Paths: result.Changes, DeclaredBy: map[string]string{}}
	for _, m := range w.Overlapping {
		out.OtherRunning = append(out.OtherRunning, m.ID)
	}
	if result.Reason == "snapshot_deadline" || result.Reason == "snapshot_limit" {
		out.Gaps = append(out.Gaps, result.Reason)
	}
	for _, m := range w.Members {
		out.Members = append(out.Members, m.ID)
		out.nativeMembers = append(out.nativeMembers, m)
		for _, p := range m.DeclaredPaths {
			if id, found := out.DeclaredBy[p]; found && id != m.ID {
				out.DeclaredBy[p] = ""
			} else {
				out.DeclaredBy[p] = m.ID
			}
		}
	}
	if len(w.Gaps) > 0 {
		if slices.Contains(w.Gaps, "missing_completion") {
			result.Reason = "missing_completion"
		} else {
			result.Reason = w.Gaps[0]
		}
		if result.Outcome != "unavailable" {
			result.Outcome = "partial"
		}
		result.pathGap = true
	}
	result.Window = out
	return result
}

func shellIsAsync(t WorktreeTool) bool {
	if t.Tool == "bash_input" {
		return true
	}
	var input struct {
		RunInBackground bool `json:"run_in_background"`
		Background      bool `json:"background"`
	}
	_ = json.Unmarshal(t.Input, &input)
	return input.RunInBackground || input.Background
}

func finishWorktreeSnapshot(ctx context.Context, root string, pending *window, capture bool) WorktreeEffect {
	e := WorktreeEffect{Outcome: "unavailable", goalRevision: pending.GoalRevision, capture: capture}
	if pending.Before == nil {
		e.Reason = devconfig.FirstNonEmpty(e.Reason, "baseline_unavailable")
		return e
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		e.Reason, e.pathGap = "snapshot_deadline", true
		return e
	}
	if !capture {
		for p, file := range pending.Before.Files {
			file.Text, file.Reason = nil, "content_capture_off"
			pending.Before.Files[p] = file
		}
	}
	after := scanWorktreeWithBaseline(ctx, root, capture, pending.Before)
	e.before, e.after = pending.Before, after
	var capped bool
	e.Changes, capped = compareWorktree(root, pending.Before, after)
	e.Outcome = "no_change"
	e.Reason = devconfig.FirstNonEmpty(pending.Before.Gap, after.Gap)
	e.pathGap = e.Reason != "" || capped
	if capped {
		e.Reason = "change_limit"
	}
	if pending.Before.Gap == "worktree_unavailable" || after.Gap == "worktree_unavailable" ||
		pending.Before.Gap == "path_listing_unavailable" || after.Gap == "path_listing_unavailable" {
		e.Outcome = "unavailable"
		return e
	}
	if len(e.Changes) != 0 {
		e.Outcome = "verified"
		for _, c := range e.Changes {
			if c.Coverage != constraints.CoverageFull {
				e.Reason = devconfig.FirstNonEmpty(e.Reason, c.Reason)
			}
		}
	}
	if e.Reason != "" {
		e.Outcome = "partial"
	}
	return e
}

// CodexShellStillRunning reads Codex exec_command's returned execution-session
// identifier. Such a post hook closes the tool request, not the process.
func CodexShellStillRunning(response json.RawMessage) bool {
	var result struct {
		SessionID json.RawMessage `json:"session_id"`
		Output    string          `json:"output"`
	}
	if json.Unmarshal(response, &result) == nil {
		if len(result.SessionID) > 0 && string(result.SessionID) != "null" && string(result.SessionID) != `""` {
			return true
		}
	}
	if result.Output == "" {
		_ = json.Unmarshal(response, &result.Output)
	}
	// Inspect the runner header only. Output after the final output boundary
	// is tool content and can contain arbitrary look-alike text.
	for _, line := range strings.SplitN(result.Output, "\n", 8) {
		if strings.HasPrefix(line, "Output:") || strings.HasPrefix(line, "Final output:") {
			break
		}
		if strings.HasPrefix(line, "Process running with session ID ") {
			return true
		}
	}
	return false
}

// pruneWorktreeObservations drops abandoned registries under the same lock
// as the hook writers, including registries in other worktrees. Run at the
// existing session-start retention boundary.
func pruneWorktreeObservations() {
	dir, err := worktreeObservationDir()
	if err != nil {
		return
	}
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	now := time.Now()
	for ctx.Err() == nil {
		entries, err := d.ReadDir(64)
		for _, entry := range entries {
			key, ok := strings.CutSuffix(entry.Name(), ".json")
			key, stamps := strings.CutPrefix(key, "stamps-")
			stale := now.Add(-memberLifetime)
			if stamps {
				stale = now.Add(-observationTTL)
			}
			if !ok || !worktreeRegistryKey.MatchString(key) {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.ModTime().Before(stale) {
				continue
			}
			lock := worktreeObservationLock(dir, key)
			if acquired, err := lock.TryLock(); err == nil && acquired {
				path := filepath.Join(dir, entry.Name())
				if current, err := os.Lstat(path); err == nil && current.ModTime().Before(stale) {
					_ = os.Remove(path)
				}
			}
			_ = lock.Close()
		}
		if err != nil {
			return
		}
	}
}

var worktreeRegistryKey = regexp.MustCompile(`^[a-f0-9]{64}$`)
