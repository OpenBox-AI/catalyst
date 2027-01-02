// Package snapshot saves a git work tree before a local destructive change and
// puts files back afterwards.
//
// A snapshot is a git commit of the work tree (tracked and untracked files,
// ignored files left out). Each file is saved as the bytes on disk: git's
// content conversions (end-of-line attributes, working-tree-encoding) are not
// applied, so a restore writes back exactly what was there. Files git itself
// reports as unchanged keep the index's own entry, so only files whose stat data
// changed are read. The commit lives in a private bare repository under the
// OpenBox home that reads the real repository's objects through an alternate.
// New objects go to a scratch folder first, are measured against the size cap and
// move into the private store only when they fit. Objects the snapshot needs
// that no ref of the real repository reaches (staged content that was never
// committed) are copied into the private store too, so a later gc of the real
// repository cannot take them.
//
// A snapshot writes no file, ref, index or new object in the real repository,
// and no shared index even with core.splitIndex on. The only thing git may still
// do there is refresh the modification time of an existing loose object it finds
// through the alternate instead of writing it again.
//
// The snapshot is taken just before the command runs. A change made by anything
// else between the snapshot and the command (a few milliseconds) is not in it.
//
// Snapshots of a work tree with a content filter (a clean or smudge filter,
// git-lfs) are not taken at all, because taking one would run the filter, and a
// restore is not planned while one applies, for the same reason.
package snapshot

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // a store key, not a security boundary
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
)

// The caps G4 measured: a snapshot is worth taking only while it is cheap.
const (
	// MaxNewBytes is the most new object data one snapshot may add.
	MaxNewBytes = 50 << 20
	// SoftTime is the time a snapshot should take; a slower one is recorded
	// as over the cap but kept.
	SoftTime = 300 * time.Millisecond
	// Cooldown is how long a work tree that was over a cap is not tried again.
	Cooldown = 10 * time.Minute
	// HardTime stops a snapshot that is taking too long: the gate asks as it
	// did before snapshots existed.
	HardTime = 3 * time.Second
	// Retention is how long a snapshot is kept.
	Retention = 7 * 24 * time.Hour
	// MaxStoreBytes caps the whole store; the oldest snapshots go first.
	MaxStoreBytes = 1 << 30
)

// Errors a caller falls back to asking on.
var (
	ErrNotGit   = errors.New("snapshot: not inside a git work tree")
	ErrTooLarge = errors.New("snapshot: the change is larger than the snapshot cap")
	ErrTimeout  = errors.New("snapshot: taking the snapshot took too long")
	ErrNoGit    = errors.New("snapshot: git is not available")
	// ErrBusy is another snapshot of the same work tree still running: not a
	// reason to think the work tree is too large, so it starts no cooldown.
	ErrBusy = errors.New("snapshot: another snapshot of this work tree is in progress")
	// ErrFiltered is a work tree where a content filter applies to a file:
	// taking the snapshot would run the filter in the real repository, and a
	// restore is not planned while one applies, for the same reason.
	ErrFiltered = errors.New("snapshot: a content filter applies to a file in this work tree")
	// ErrCooldown is a refusal to try again so soon after a snapshot of the
	// same work tree was over a cap: the work tree is still too large or slow.
	ErrCooldown = errors.New("snapshot: this work tree was over the snapshot cap a moment ago")
)

// Options say where the store is and who the snapshot is for.
type Options struct {
	// Home is the OpenBox home; the store is <Home>/snapshots.
	Home string
	// Session is the agent session's id; it names the snapshot's ref.
	Session string
	// ToolUseID is the call the snapshot was taken for.
	ToolUseID string
	// Trigger names what asked for it: rule ids or "restore".
	Trigger []string
	// Discards are the git command lines (argv, "git" first) of the discarding
	// calls the snapshot is taken for, when the caller could read them. They
	// let the snapshot record what the commands are expected to leave in the
	// work tree (Snapshot.Outcome). Left empty, or when the command is not one
	// whose result is known, nothing is recorded.
	Discards [][]string
	// Ignored are ignored files that the command deletes too. They are saved
	// with the work tree, within the limits of a removal; when they cannot be
	// listed in time, the rest is saved without them.
	Ignored []IgnoredFiles
	// Now is the clock (tests).
	Now func() time.Time
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Snapshot is one saved work tree.
type Snapshot struct {
	// ID is the first 12 hex characters of the snapshot commit.
	ID string `json:"id"`
	// Commit is the full snapshot commit.
	Commit string `json:"commit"`
	// Repo is the work tree's top directory.
	Repo      string    `json:"repo"`
	Session   string    `json:"session,omitempty"`
	N         int       `json:"n"`
	ToolUseID string    `json:"tool_use_id,omitempty"`
	Trigger   []string  `json:"trigger,omitempty"`
	Created   time.Time `json:"created"`
	// Head is the commit HEAD pointed at ("" in a repository with none), and
	// Branch the branch it was on.
	Head   string `json:"head,omitempty"`
	Branch string `json:"branch,omitempty"`
	// HeadTree and IndexTree are the trees of HEAD and of the real index when
	// the snapshot was taken: what a destructive git command leaves behind.
	HeadTree  string `json:"head_tree,omitempty"`
	IndexTree string `json:"index_tree,omitempty"`
	Tree      string `json:"tree"`
	// Missed is why ignored files that the command deletes are not in the
	// snapshot; empty when none was left out. Only Take and TakeRemoval set it.
	Missed string `json:"-"`
	// Outcome is what the discarding command was expected to leave in the work
	// tree, resolved when the snapshot was taken. It is absent when that is not
	// known (see Outcome).
	Outcome  *Outcome `json:"outcome,omitempty"`
	Files    int      `json:"files"`
	NewBytes int64    `json:"new_bytes"`
	// Millis is how long taking it took.
	Millis int64 `json:"millis"`
}

// sizeCap is MaxNewBytes; a test lowers it.
var sizeCap int64 = MaxNewBytes

// storeRoot is where everything lives.
func storeRoot(home string) string { return filepath.Join(home, "snapshots") }

func repoKey(top string) string {
	sum := sha1.Sum([]byte(top)) //nolint:gosec
	return hex.EncodeToString(sum[:])[:12]
}

func privateDir(home, top string) string {
	return filepath.Join(storeRoot(home), "repos", repoKey(top)+".git")
}

func metaDir(home, top string) string {
	return filepath.Join(storeRoot(home), "meta", repoKey(top))
}

// runGit runs git with extra environment and returns its stdout.
func runGit(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return runGitIn(ctx, dir, env, nil, args...)
}

// runGitInput is runGit with standard input.
func runGitInput(ctx context.Context, dir, input string, args ...string) ([]byte, error) {
	return runGitIn(ctx, dir, nil, strings.NewReader(input), args...)
}

// runGitIn is the one place this package starts git. core.fsmonitor is always
// off (gitexec.Args): the checkout's own configuration names that program, and
// git starts it on most reads of the index.
func runGitIn(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := gitexec.CommandContext(ctx, args...)
	cmd.Stdin = stdin
	cmd.Dir = dir
	cmd.Env = append(cleanGitEnv(gitexec.Environ()), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	cmd.Env = append(cmd.Env, env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, ErrNoGit
		}
		if ctx.Err() != nil {
			return nil, ErrTimeout
		}
		return out.Bytes(), fmt.Errorf("git %s: %w: %s", subcommand(args), err, strings.TrimSpace(firstLine(errb.String())))
	}
	return out.Bytes(), nil
}

// subcommand is the git command in an argument list that may start with -c
// settings.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		if strings.HasPrefix(args[i], "--config-env=") {
			continue
		}
		return args[i]
	}
	return ""
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

type repoInfo struct {
	top, gitDir, objects, index string
	head, headTree, branch      string
}

// inspect finds the work tree a directory belongs to.
func inspect(ctx context.Context, dir string) (repoInfo, error) {
	var r repoInfo
	out, err := runGit(ctx, dir, nil, "rev-parse", "--show-toplevel", "--absolute-git-dir", "--git-path", "objects", "--git-path", "index")
	if err != nil {
		if errors.Is(err, ErrNoGit) || errors.Is(err, ErrTimeout) {
			return r, err
		}
		return r, ErrNotGit
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) < 4 {
		return r, ErrNotGit
	}
	abs := func(p string) string {
		p = strings.TrimSpace(p)
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(dir, p)
	}
	r.top, r.gitDir, r.objects, r.index = abs(lines[0]), abs(lines[1]), abs(lines[2]), abs(lines[3])
	if top, err := filepath.EvalSymlinks(r.top); err == nil {
		r.top = top
	}
	var wg sync.WaitGroup
	for _, q := range []struct {
		into *string
		args []string
	}{
		{&r.head, []string{"rev-parse", "--verify", "-q", "HEAD"}},
		{&r.headTree, []string{"rev-parse", "--verify", "-q", "HEAD^{tree}"}},
		{&r.branch, []string{"symbolic-ref", "-q", "--short", "HEAD"}},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := runGit(ctx, r.top, nil, q.args...); err == nil {
				*q.into = strings.TrimSpace(string(out))
			}
		}()
	}
	wg.Wait()
	return r, nil
}

// ensurePrivate creates the private bare repository for a work tree and points
// its alternates at the real object store.
func ensurePrivate(ctx context.Context, home string, r repoInfo) (string, error) {
	pd := privateDir(home, r.top)
	if _, err := os.Stat(filepath.Join(pd, "HEAD")); err != nil {
		if err := os.MkdirAll(filepath.Dir(pd), 0o700); err != nil {
			return "", err
		}
		if _, err := runGit(ctx, "", nil, "init", "--bare", "-q", pd); err != nil {
			return "", err
		}
	}
	alt := filepath.Join(pd, "objects", "info", "alternates")
	want := filepath.ToSlash(r.objects) + "\n"
	if cur, err := os.ReadFile(alt); err != nil || string(cur) != want {
		if err := os.MkdirAll(filepath.Dir(alt), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(alt, []byte(want), 0o600); err != nil {
			return "", err
		}
	}
	return pd, nil
}

// Take snapshots the work tree that contains dir. It returns ErrNotGit outside
// a work tree, ErrTooLarge when the change would add more than MaxNewBytes, and
// ErrTimeout when git is slower than HardTime (counted from when the work tree's
// lock is held, so a wait for another snapshot never eats the budget), ErrBusy
// when another snapshot of the work tree is still running after a short wait,
// ErrFiltered when a content filter applies to a file; the caller then asks as
// it would without snapshots. No file, ref or index in the real repository is
// written and no object is added to it; git may refresh the modification time
// of an existing object it finds through the alternate (see the package doc).
func Take(ctx context.Context, o Options, dir string) (Snapshot, error) {
	ignored, missed := ignoredIn(ctx, dir, o.Ignored)
	snap, err := take(ctx, o, dir, ignored)
	snap.Missed = missed
	return snap, err
}

// ignoredIn lists the ignored files of a discard, in a part of the time that a
// snapshot has. missed says why some are not in the list.
func ignoredIn(ctx context.Context, dir string, sets []IgnoredFiles) (files []string, missed string) {
	if len(sets) == 0 {
		return nil, ""
	}
	ctx, cancel := context.WithTimeout(ctx, hardTime/3)
	defer cancel()
	out, err := runGit(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, "ignored_unlisted"
	}
	top := strings.TrimRight(string(out), "\r\n")
	files, missed, err = worthSaving(ctx, top, sets)
	if err != nil && ctx.Err() == nil {
		// A path that Git does not take: the whole folders hold more, not less.
		whole := make([]IgnoredFiles, 0, len(sets))
		for _, s := range sets {
			whole = append(whole, IgnoredFiles{Dir: s.Dir, FilesOnly: s.FilesOnly, Except: s.Except})
		}
		files, missed, err = worthSaving(ctx, top, whole)
	}
	if err != nil {
		missed = "ignored_unlisted"
	}
	return files, missed
}

// hardTime is HardTime; a test lowers it.
var hardTime = HardTime

// take is Take, with paths that are saved even when an ignore rule covers them:
// the files a restore is about to overwrite.
func take(ctx context.Context, o Options, dir string, force []string) (snap Snapshot, err error) {
	ictx, icancel := context.WithTimeout(ctx, hardTime)
	r, err := inspect(ictx, dir)
	icancel()
	if err != nil {
		return Snapshot{}, err
	}
	// A work tree that was too large or too slow a moment ago still is: do not
	// make every destructive call wait for the same failure.
	if cooling(o.Home, r.top, o.now()) {
		return Snapshot{}, ErrCooldown
	}
	defer func() {
		if errors.Is(err, ErrTooLarge) || errors.Is(err, ErrTimeout) {
			startCooldown(o.Home, r.top, o.now())
		}
	}()
	// The wait for another snapshot of this work tree has a limit of its own;
	// the time budget starts once the lock is held.
	unlock, err := lock(o.Home, r.top)
	if err != nil {
		return Snapshot{}, err
	}
	defer unlock()
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, hardTime)
	defer cancel()
	pd, err := ensurePrivate(ctx, o.Home, r)
	if err != nil {
		return Snapshot{}, err
	}
	drivers, fileMode, err := configFacts(ctx, r.top)
	if err != nil {
		return Snapshot{}, err
	}
	if filtered, err := filterApplies(ctx, r.top, drivers); err != nil {
		return Snapshot{}, err
	} else if filtered {
		return Snapshot{}, ErrFiltered
	}

	scratch, err := os.MkdirTemp(filepath.Join(storeRoot(o.Home)), "tmp-")
	if err != nil {
		return Snapshot{}, err
	}
	defer os.RemoveAll(scratch)
	st := &stager{
		ctx: ctx, top: r.top, scratch: scratch, fileMode: fileMode,
		objs: filepath.Join(scratch, "objects"),
		real: filepath.Join(scratch, "index-real"),
		next: filepath.Join(scratch, "index-next"),
	}
	st.env = []string{
		"GIT_OBJECT_DIRECTORY=" + st.objs,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(pd, "objects") + string(os.PathListSeparator) + r.objects,
		"GIT_AUTHOR_NAME=OpenBox", "GIT_AUTHOR_EMAIL=snapshots@openbox.invalid",
		"GIT_COMMITTER_NAME=OpenBox", "GIT_COMMITTER_EMAIL=snapshots@openbox.invalid",
	}
	if err := os.MkdirAll(st.objs, 0o700); err != nil {
		return Snapshot{}, err
	}
	// The temporary index starts as a copy of the real one, so git only re-reads
	// files whose stat data changed.
	if data, err := os.ReadFile(r.index); err == nil {
		if err := os.WriteFile(st.real, data, 0o600); err != nil {
			return Snapshot{}, err
		}
	}

	snap = Snapshot{Repo: r.top, Session: o.Session, ToolUseID: o.ToolUseID, Trigger: o.Trigger, Head: r.head, Branch: r.branch, HeadTree: r.headTree}
	// What the real index holds, before the work tree is staged over it.
	var wg sync.WaitGroup
	if _, err := os.Stat(st.real); err == nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := st.git(st.real, "write-tree"); err == nil {
				snap.IndexTree = strings.TrimSpace(string(out))
			}
		}()
	}
	entries, same, err := st.workTreeEntries(force)
	wg.Wait()
	if err != nil {
		return Snapshot{}, err
	}
	snap.Outcome = resolveOutcome(ctx, r.top, dir, snap, o.Discards)
	if same && snap.IndexTree != "" {
		snap.Tree = snap.IndexTree // nothing differs from the index
	} else if snap.Tree, err = st.writeTree(entries); err != nil {
		return Snapshot{}, err
	}
	snap.Files = len(entries)
	// The private repository reads the real object store through an alternate,
	// and the real repository's gc may prune what no ref reaches (staged content
	// that was never committed, among it). Everything the snapshot needs that a
	// ref of the real repository does not reach is copied into the new objects.
	known := []string{r.headTree}
	if prev, ok := lastSnapshot(o.Home, r.top); ok {
		known = append(known, prev.Tree, prev.IndexTree)
	}
	outcomeTree := ""
	if snap.Outcome != nil {
		outcomeTree = snap.Outcome.Tree
	}
	if err := st.keepUnreachable(known, snap.Tree, snap.IndexTree, outcomeTree); err != nil {
		return Snapshot{}, err
	}
	snap.N = nextN(ctx, pd, o.Session)
	// The message makes every snapshot's commit its own, even of an unchanged
	// tree taken in the same second. The commit has no parent in the real
	// repository (a later history rewrite and gc there must not leave this one
	// with a missing commit). The index's tree, when it is neither the snapshot's
	// nor HEAD's, hangs off it as a parent of its own, so the private repository
	// keeps it too.
	msg := "openbox snapshot " + safeRefPart(o.Session) + " " + strconv.Itoa(snap.N) + " " + strconv.FormatInt(time.Now().UnixNano(), 10)
	args := []string{"commit-tree", snap.Tree, "-m", msg}
	kept := map[string]bool{snap.Tree: true, snap.HeadTree: true}
	for _, extra := range []struct{ tree, what string }{{snap.IndexTree, "index"}, {outcomeTree, "outcome"}} {
		if extra.tree == "" || kept[extra.tree] {
			continue
		}
		kept[extra.tree] = true
		out, err := st.git(st.next, "commit-tree", extra.tree, "-m", "openbox snapshot "+extra.what+" of "+msg)
		if err != nil {
			return Snapshot{}, err
		}
		args = append(args, "-p", strings.TrimSpace(string(out)))
	}
	out, err := st.git(st.next, args...)
	if err != nil {
		return Snapshot{}, err
	}
	snap.Commit = strings.TrimSpace(string(out))
	snap.ID = snap.Commit[:12]

	size, err := dirSize(st.objs)
	if err != nil {
		return Snapshot{}, err
	}
	if size > sizeCap {
		return Snapshot{}, ErrTooLarge
	}
	snap.NewBytes = size
	if err := adopt(st.objs, filepath.Join(pd, "objects")); err != nil {
		return Snapshot{}, err
	}
	ref := "refs/openbox/snapshots/" + safeRefPart(o.Session) + "/" + strconv.Itoa(snap.N)
	if _, err := runGit(ctx, "", nil, "--git-dir="+pd, "update-ref", ref, snap.Commit); err != nil {
		return Snapshot{}, err
	}
	snap.Created = o.now().UTC()
	snap.Millis = time.Since(start).Milliseconds()
	if err := writeMeta(o.Home, snap); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

func safeRefPart(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			b.WriteRune(c)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "none"
	}
	return b.String()
}

// nextN is the next number under a session's refs.
func nextN(ctx context.Context, pd, session string) int {
	out, err := runGit(ctx, "", nil, "--git-dir="+pd, "for-each-ref", "--format=%(refname)", "refs/openbox/snapshots/"+safeRefPart(session)+"/")
	if err != nil {
		return 1
	}
	max := 0
	for _, l := range strings.Split(string(out), "\n") {
		if i := strings.LastIndexByte(l, '/'); i >= 0 {
			if n, err := strconv.Atoi(l[i+1:]); err == nil && n > max {
				max = n
			}
		}
	}
	return max + 1
}

func dirSize(root string) (int64, error) {
	var n int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			n += info.Size()
		}
		return nil
	})
	return n, err
}

// adopt moves the loose objects and packs of one object directory into another.
// A pack's index goes last: git reads a pack only through its index, so the pack
// is never missing while its index can be seen.
func adopt(from, to string) error {
	var files []string
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		return err
	}
	sort.SliceStable(files, func(i, j int) bool {
		return !strings.HasSuffix(files[i], ".idx") && strings.HasSuffix(files[j], ".idx")
	})
	for _, p := range files {
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		if _, err := os.Stat(dst); err == nil {
			continue // already stored
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := os.Rename(p, dst); err != nil {
			if _, serr := os.Stat(dst); serr == nil {
				continue // another snapshot stored it first
			}
			return err
		}
	}
	return nil
}

func writeMeta(home string, s Snapshot) error {
	dir := metaDir(home, s.Repo)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+s.ID+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, s.ID+".json"))
}

// lastSnapshot is the newest snapshot of a work tree, read from its record
// without reading the others.
func lastSnapshot(home, top string) (Snapshot, bool) {
	dir := metaDir(home, top)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return Snapshot{}, false
	}
	var newest string
	var when time.Time
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if info, err := e.Info(); err == nil && (newest == "" || info.ModTime().After(when)) {
			newest, when = e.Name(), info.ModTime()
		}
	}
	if newest == "" {
		return Snapshot{}, false
	}
	b, err := os.ReadFile(filepath.Join(dir, newest))
	if err != nil {
		return Snapshot{}, false
	}
	var s Snapshot
	return s, json.Unmarshal(b, &s) == nil && s.Tree != ""
}

// List returns every stored snapshot, newest first.
func List(home string) ([]Snapshot, error) {
	var out []Snapshot
	root := filepath.Join(storeRoot(home), "meta")
	ents, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	for _, e := range ents {
		files, _ := os.ReadDir(filepath.Join(root, e.Name()))
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(root, e.Name(), f.Name()))
			if err != nil {
				continue
			}
			var s Snapshot
			if json.Unmarshal(b, &s) == nil && s.ID != "" {
				out = append(out, s)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Find returns the snapshot whose id starts with prefix, or an error naming
// the problem when none or several do.
func Find(home, prefix string) (Snapshot, error) {
	prefix = strings.TrimSpace(strings.ToLower(prefix))
	if len(prefix) < 4 {
		return Snapshot{}, fmt.Errorf("snapshot id %q is too short (use at least 4 characters)", prefix)
	}
	all, err := List(home)
	if err != nil {
		return Snapshot{}, err
	}
	var hit []Snapshot
	for _, s := range all {
		if strings.HasPrefix(s.ID, prefix) || strings.HasPrefix(s.Commit, prefix) {
			hit = append(hit, s)
		}
	}
	switch len(hit) {
	case 0:
		return Snapshot{}, fmt.Errorf("no snapshot starts with %q (run `openbox restore --list`)", prefix)
	case 1:
		return hit[0], nil
	}
	return Snapshot{}, fmt.Errorf("%d snapshots start with %q; use more characters", len(hit), prefix)
}

// strippedGitEnv are the variables cleanGitEnv drops: the ones that point git
// at another repository, work tree, index, object store or configuration than
// the directory it is run in.
var strippedGitEnv = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true, "GIT_OBJECT_DIRECTORY": true,
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_COMMON_DIR": true, "GIT_PREFIX": true, "GIT_NAMESPACE": true,
	"GIT_COMMIT": true, "GIT_CONFIG_PARAMETERS": true, "GIT_CONFIG_COUNT": true,
}

// cleanGitEnv drops the variables that point git at another repository, work
// tree or index than the directory it is run in: a snapshot is of the work
// tree that contains the directory it is given, whatever the calling process
// had exported.
func cleanGitEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if strippedGitEnv[strings.ToUpper(name)] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// EnvRedirectsGit reports whether the process's own environment carries a
// variable that changes where git looks or what it reads, and names it. A
// snapshot runs git without these variables (cleanGitEnv), but the command it
// precedes inherits them: a GIT_DIR or GIT_WORK_TREE would send the command to
// another repository than the one saved, and GIT_CONFIG_COUNT with its
// KEY/VALUE pairs or GIT_CONFIG_PARAMETERS can set what the snapshot never
// sees (submodule.recurse among them). Such a call is not covered.
func EnvRedirectsGit() (name string, redirected bool) { return envRedirectsGit(os.Environ()) }

func envRedirectsGit(env []string) (string, bool) {
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		u := strings.ToUpper(name)
		if strippedGitEnv[u] || strings.HasPrefix(u, "GIT_CONFIG_KEY_") || strings.HasPrefix(u, "GIT_CONFIG_VALUE_") {
			return u, true
		}
	}
	return "", false
}

// configFacts reads, in one git call, the content filter drivers configured
// (a clean, smudge or process driver, git-lfs included) and whether core.fileMode
// is on.
func configFacts(ctx context.Context, top string) (drivers map[string]bool, fileMode bool, err error) {
	fileMode = true
	out, err := runGit(ctx, top, nil, "config", "-z", "--get-regexp", gitexec.FilterKeys+`|^core\.filemode$`)
	if err != nil {
		if errors.Is(err, ErrNoGit) || errors.Is(err, ErrTimeout) {
			return nil, true, err
		}
		return nil, true, nil // no match
	}
	drivers = map[string]bool{}
	// With -z a record is key, a newline, the value, a NUL: a driver whose name
	// holds a space is read as it is spelled.
	for _, rec := range strings.Split(string(out), "\x00") {
		key, val, _ := strings.Cut(rec, "\n")
		if key == "core.filemode" {
			switch strings.ToLower(strings.TrimSpace(val)) {
			case "false", "no", "off", "0":
				fileMode = false
			}
		} else if name, ok := gitexec.FilterDriver(key); ok {
			drivers[name] = true
		}
	}
	return drivers, fileMode, nil
}

// filterApplies reports whether any of the drivers is selected by the filter
// attribute of a file git lists in the work tree.
func filterApplies(ctx context.Context, top string, drivers map[string]bool) (bool, error) {
	if len(drivers) == 0 {
		return false, nil
	}
	files, err := runGit(ctx, top, nil, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return false, err
	}
	if len(files) == 0 {
		return false, nil
	}
	attrs, err := runGitInput(ctx, top, string(files), "check-attr", "-z", "--stdin", "filter")
	if err != nil {
		return false, err
	}
	// Output is path NUL attribute NUL value NUL, repeated.
	fields := strings.Split(string(attrs), "\x00")
	for i := 2; i < len(fields); i += 3 {
		if drivers[fields[i]] {
			return true, nil
		}
	}
	return false, nil
}

// RecursesSubmodules reports whether git is configured (repository, user or
// system) to recurse into submodules for the commands that discard work-tree
// changes: such a command reaches submodule trees, which a snapshot never
// holds.
func RecursesSubmodules(ctx context.Context, dir string) bool {
	out, err := runGit(ctx, dir, nil, "config", "--type=bool", "--get", "submodule.recurse")
	return err == nil && strings.TrimSpace(string(out)) == "true"
}
