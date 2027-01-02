package localcore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

const legacySnapshotName = "legacy.json"

// ProtectedRepoRulePath identifies a private store under Git metadata,
// including when Git's common directory is at a separate custom path.
func ProtectedRepoRulePath(path string) bool {
	store := rulefile.PrivateRepoStore(path)
	if store == "" {
		return false
	}
	parent := filepath.Dir(store)
	if filepath.Base(store) != rulefile.PrivateRepoStoreDir {
		// Darwin volumes can be case-insensitive too. Check the filesystem
		// identity so a distinct directory on a case-sensitive volume isn't
		// mistaken for the private rules.
		actual, err := os.Stat(filepath.Join(parent, rulefile.PrivateRepoStoreDir))
		if err != nil {
			return false
		}
		alias, err := os.Stat(store)
		if err != nil || !os.SameFile(actual, alias) {
			return false
		}
	}
	if strings.EqualFold(filepath.Base(parent), ".git") {
		return true
	}
	head, err := os.Stat(filepath.Join(parent, "HEAD"))
	if err != nil || !head.Mode().IsRegular() {
		return false
	}
	objects, err := os.Stat(filepath.Join(parent, "objects"))
	return err == nil && objects.IsDir()
}

type legacyPair struct {
	text, lock []byte
}

type legacySnapshot struct {
	Text string `json:"text,omitempty"`
	Lock string `json:"lock,omitempty"`
}

// CheckoutRepo is the fallback repository identity when Git has no usable
// remote. The main checkout supplies the name so sibling worktrees get the
// same rule IDs. Path and branch matching still use the current checkout.
func CheckoutRepo(osUser, checkout string) string {
	if _, err := os.Lstat(filepath.Join(checkout, ".git")); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := listWorktrees(ctx, checkout)
		if err == nil {
			first, _, _ := strings.Cut(string(out), "\x00")
			if root, ok := strings.CutPrefix(first, "worktree "); ok && root != "" {
				checkout = filepath.FromSlash(root)
			}
		} else if _, err := gitCommonDir(ctx, checkout); err != nil {
			if common, err := commonDirFromFiles(checkout); err == nil && filepath.Base(common) == ".git" {
				checkout = filepath.Dir(common)
			}
		}
	}
	return LocalRepo(osUser, checkout)
}

func (p legacyPair) snapshot() legacySnapshot {
	return legacySnapshot{Text: legacyDigest(p.text), Lock: legacyDigest(p.lock)}
}

func legacyDigest(raw []byte) string {
	if raw == nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// RepoRulePath finds the private rule file for a Git checkout and migrates
// any legacy pair before returning. A directory outside Git keeps its
// checkout-local path. Even on error, a known file path is returned.
func RepoRulePath(checkout string) (string, error) {
	return repoRulePath(checkout, migrateRepoStore)
}

// PrepareRepoRulePath also initializes an empty private store when a rule is
// about to be saved. Reads of a clone with no repository rules need no writes.
func PrepareRepoRulePath(checkout string) (string, error) {
	return repoRulePath(checkout, createRepoStore)
}

// PreviewRepoRulePath resolves existing rules without creating or migrating
// files, for commands that promise no writes.
func PreviewRepoRulePath(checkout string) (string, error) {
	return repoRulePath(checkout, previewRepoStore)
}

type repoStoreMode int

const (
	previewRepoStore repoStoreMode = iota
	migrateRepoStore
	createRepoStore
)

func repoRulePath(checkout string, mode repoStoreMode) (string, error) {
	legacy := filepath.Join(checkout, filepath.FromSlash(RepoRuleFile))
	if _, err := os.Lstat(filepath.Join(checkout, ".git")); errors.Is(err, os.ErrNotExist) {
		return legacy, nil
	} else if err != nil {
		return legacy, &RuleFileError{Path: legacy, Err: err}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	commonDir, err := gitCommonDir(ctx, checkout)
	if err != nil {
		file, readErr := rulePathWithoutGit(checkout, legacy, mode)
		if readErr != nil {
			return file, &RuleFileError{Path: file, Err: gitProblem(err, readErr)}
		}
		return file, nil
	}
	// Git forbids staging a .git path component. A custom common dir
	// can itself lie within a worktree under an otherwise stageable name.
	if filepath.Base(commonDir) != ".git" {
		commonDir = filepath.Join(commonDir, ".git")
		if err := checkStoreDirectory(commonDir); err != nil {
			return legacy, &RuleFileError{Path: legacy, Err: err}
		}
	}
	store := filepath.Join(commonDir, rulefile.PrivateRepoStoreDir)
	file := filepath.Join(store, "active", filepath.Base(legacy))
	if err := checkStoreDirectory(store); err != nil {
		return file, &RuleFileError{Path: file, Err: err}
	}
	roots, err := RegisteredWorktrees(ctx, checkout)
	if err != nil {
		return file, &RuleFileError{Path: file, Err: err}
	}
	resolved, err := resolveRepoStore(ctx, roots, store, file, mode)
	if err != nil {
		return file, &RuleFileError{Path: file, Err: err}
	}
	return resolved, nil
}

// GitProblem is a Git that cannot open a project whose rules could not be read
// without it either.
type GitProblem struct {
	// OtherOwner is Git's refusal of a folder that another user owns.
	OtherOwner bool
	Err        error
}

func (e *GitProblem) Error() string { return e.Err.Error() }
func (e *GitProblem) Unwrap() error { return e.Err }

func gitProblem(git, read error) *GitProblem {
	var exit *exec.ExitError
	return &GitProblem{OtherOwner: errors.As(git, &exit) && bytes.Contains(exit.Stderr, []byte("dubious ownership")), Err: errors.Join(git, read)}
}

var errGitNeeded = errors.New("saving a repository rule needs Git")

// rulePathWithoutGit finds the rules of a checkout that Git refuses to open
// (another owner, a damaged .git, no working Git) from Git's own files. It
// writes nothing. A linked worktree whose main repository is gone has only the
// rules in its own folder.
func rulePathWithoutGit(checkout, legacy string, mode repoStoreMode) (string, error) {
	if mode == createRepoStore {
		return legacy, errGitNeeded
	}
	common, err := commonDirFromFiles(checkout)
	if errors.Is(err, os.ErrNotExist) {
		return legacy, nil
	}
	if err != nil {
		return legacy, err
	}
	private := common
	if filepath.Base(common) != ".git" {
		private = filepath.Join(common, ".git")
		if err := checkStoreDirectory(private); err != nil {
			return legacy, err
		}
	}
	store := filepath.Join(private, rulefile.PrivateRepoStoreDir)
	file := filepath.Join(store, "active", filepath.Base(legacy))
	if err := checkStoreDirectory(store); err != nil {
		return file, err
	}
	roots, err := worktreesFromFiles(checkout, common)
	if err != nil {
		return file, err
	}
	return resolveRepoStore(context.Background(), roots, store, file, previewRepoStore)
}

// commonDirFromFiles is gitCommonDir read from .git, its "gitdir:" line and
// commondir. The error is os.ErrNotExist when the folder they name is gone.
func commonDirFromFiles(checkout string) (string, error) {
	dir := filepath.Join(checkout, ".git")
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	follow := func(file, prefix string) error {
		raw, err := readLegacyFile(file, 64<<10)
		if err != nil {
			return err
		}
		to, ok := strings.CutPrefix(strings.TrimRight(string(raw), "\r\n"), prefix)
		to = filepath.FromSlash(strings.TrimSpace(to))
		if !ok || to == "" {
			return fmt.Errorf("%q names no Git folder", file)
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(filepath.Dir(file), to)
		}
		dir = to
		info, err := os.Stat(dir)
		if err == nil && !info.IsDir() {
			err = fmt.Errorf("%q is not a folder", dir)
		}
		return err
	}
	if !info.IsDir() {
		file, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", err
		}
		if err := follow(file, "gitdir:"); errors.Is(err, os.ErrNotExist) && filepath.Base(filepath.Dir(dir)) == "worktrees" {
			// Git dropped its record of this worktree. The repository can still be there.
			return filepath.EvalSymlinks(filepath.Dir(filepath.Dir(dir)))
		} else if err != nil {
			return "", err
		}
	}
	shared := filepath.Join(dir, "commondir")
	if _, err := os.Lstat(shared); err == nil {
		if err := follow(shared, ""); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// worktreesFromFiles are the checkout, the main checkout and each linked one
// that still belongs to the common directory.
func worktreesFromFiles(checkout, common string) ([]string, error) {
	roots := []string{checkout}
	candidates := []string{}
	if filepath.Base(common) == ".git" {
		candidates = append(candidates, filepath.Dir(common))
	}
	links := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(links)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		raw, err := readLegacyFile(filepath.Join(links, entry.Name(), "gitdir"), 64<<10)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if raw != nil {
			to := filepath.FromSlash(strings.TrimRight(string(raw), "\r\n"))
			if !filepath.IsAbs(to) {
				to = filepath.Join(links, entry.Name(), to)
			}
			candidates = append(candidates, filepath.Dir(to))
		}
	}
	for _, root := range candidates {
		own, err := commonDirFromFiles(root)
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, err
		}
		if err == nil && own == common && !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	return roots, nil
}

// A pre-existing symlink must not redirect the private store into a worktree.
func checkStoreDirectory(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("repository rule storage path %q is not a directory", path)
	}
	return nil
}

func gitRuleQuery(ctx context.Context, checkout string, args ...string) ([]byte, error) {
	cmd := gitexec.CommandContext(ctx, args...)
	cmd.Dir = checkout
	var env []string
	for _, entry := range cmd.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(name) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR":
		default:
			env = append(env, entry)
		}
	}
	cmd.Env = append(env, "LC_ALL=C", "LANGUAGE=C") // listWorktrees reads an error message
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s in %q: %w", args[0], checkout, err)
	}
	return out, nil
}

func resolveRepoStore(ctx context.Context, roots []string, store, file string, mode repoStoreMode) (string, error) {
	snapshotPath := filepath.Join(filepath.Dir(file), legacySnapshotName)
	baseline, initialized, err := readLegacySnapshot(snapshotPath)
	if err != nil {
		return file, err
	}
	_, source, err := findLegacyPair(roots, file, baseline, initialized)
	if err != nil || initialized {
		return file, err
	}
	if mode == previewRepoStore && source != "" {
		return source, nil
	}
	if source == "" && mode != createRepoStore {
		return file, nil
	}

	if err := os.MkdirAll(store, 0o700); err != nil {
		return file, err
	}
	lk := flock.New(filepath.Join(store, "migration.lock"), flock.SetPermissions(0o600))
	ok, err := lk.TryLockContext(ctx, 25*time.Millisecond)
	if err != nil {
		return file, fmt.Errorf("lock repository rule migration: %w", err)
	}
	if !ok {
		return file, errors.New("repository rule migration is busy")
	}
	defer func() { _ = lk.Unlock() }()

	// A different checkout may have initialized it while we waited.
	baseline, initialized, err = readLegacySnapshot(snapshotPath)
	if err != nil {
		return file, err
	}
	// An interrupted process cannot publish a partial pair. Remove its
	// staging directory only while holding the migration lock.
	staging := filepath.Join(store, "migration-staging")
	if err := os.RemoveAll(staging); err != nil {
		return file, err
	}
	pair, source, err := findLegacyPair(roots, file, baseline, initialized)
	if err != nil || initialized || (source == "" && mode != createRepoStore) {
		return file, err
	}
	return file, publishRepoStore(staging, file, pair)
}

func gitCommonDir(ctx context.Context, checkout string) (string, error) {
	common, err := gitRuleQuery(ctx, checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	reported := strings.TrimSuffix(string(common), "\n")
	if runtime.GOOS == "windows" {
		reported = strings.TrimSuffix(reported, "\r")
	}
	commonDir, err := filepath.EvalSymlinks(filepath.FromSlash(reported))
	if err != nil {
		return "", fmt.Errorf("resolve Git common directory: %w", err)
	}
	return commonDir, nil
}

// RegisteredWorktrees returns Git's live checkout candidates. A registration
// alone cannot prove that a directory still belongs to this repository.
func RegisteredWorktrees(ctx context.Context, checkout string) ([]string, error) {
	raw, err := listWorktrees(ctx, checkout)
	if err != nil {
		return nil, err
	}
	return worktreeRoots(raw), nil
}

// listWorktrees returns Git's worktree list with each line ended by NUL. Git
// before 2.36 rejects -z and ends lines with a newline, which a path can hold
// too, so its list is used only when no worktree path has a line break.
func listWorktrees(ctx context.Context, checkout string) ([]byte, error) {
	raw, err := gitRuleQuery(ctx, checkout, "worktree", "list", "--porcelain", "-z")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 129 || !bytes.Contains(exit.Stderr, []byte("unknown switch `z'")) {
		return raw, err
	}
	if err := checkWorktreePaths(ctx, checkout); err != nil {
		return nil, err
	}
	raw, err = gitRuleQuery(ctx, checkout, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" {
		raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	}
	for line := range strings.Lines(string(raw)) {
		if path, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "worktree "); ok && !filepath.IsAbs(filepath.FromSlash(path)) {
			return nil, fmt.Errorf("git worktree in %q: cannot read the path %q", checkout, path)
		}
	}
	return bytes.ReplaceAll(raw, []byte("\n"), []byte("\x00")), nil
}

// checkWorktreePaths refuses a line break in any path that Git's list can
// show: the main checkout's, which Git derives from its common directory, and
// each linked one's, which Git keeps unescaped in that directory.
func checkWorktreePaths(ctx context.Context, checkout string) error {
	common, err := gitCommonDir(ctx, checkout)
	if err != nil {
		return err
	}
	paths := []string{checkout, common}
	links := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(links)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			continue // Not a worktree, such as a file the desktop left.
		}
		raw, err := os.ReadFile(filepath.Join(links, entry.Name(), "gitdir"))
		if errors.Is(err, os.ErrNotExist) {
			continue // Git does not list it either.
		}
		if err != nil {
			return err
		}
		paths = append(paths, strings.TrimSpace(string(raw)))
	}
	for _, path := range paths {
		if strings.ContainsAny(path, "\r\n") {
			return fmt.Errorf("worktree path %q has a line break, which Git before 2.36 cannot list safely", path)
		}
	}
	return nil
}

// SharesRuleStore checks both sides so a stale registration cannot redirect
// rule evaluation into an unrelated clone at the old path.
func SharesRuleStore(ctx context.Context, checkout, other string) bool {
	a, err := gitCommonDir(ctx, checkout)
	if err != nil {
		return false
	}
	b, err := gitCommonDir(ctx, other)
	if err != nil {
		return false
	}
	// Use directory identity even if Git reports different path casing.
	first, err := os.Stat(a)
	if err != nil || !first.IsDir() {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

func worktreeRoots(raw []byte) []string {
	var roots []string
	for record := range strings.SplitSeq(string(raw), "\x00\x00") {
		root, _, _ := strings.Cut(record, "\x00")
		if path, ok := strings.CutPrefix(root, "worktree "); ok && !strings.Contains(record, "\x00bare") &&
			!strings.Contains(record, "\x00prunable ") {
			roots = append(roots, filepath.FromSlash(path))
		}
	}
	return roots
}

func readLegacySnapshot(path string) (legacySnapshot, bool, error) {
	// The directory is published atomically together with its snapshot.
	info, err := os.Lstat(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return legacySnapshot{}, false, nil
	}
	if err != nil {
		return legacySnapshot{}, false, err
	}
	if !info.IsDir() {
		return legacySnapshot{}, false, fmt.Errorf("repository rule store %q is not a directory", filepath.Dir(path))
	}
	raw, err := readLegacyFile(path, 1024)
	if err != nil {
		return legacySnapshot{}, false, fmt.Errorf("read repository rule migration snapshot: %w", err)
	}
	if raw == nil {
		return legacySnapshot{}, false, fmt.Errorf("repository rule store is missing %s", path)
	}
	var snapshot legacySnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return legacySnapshot{}, false, fmt.Errorf("read repository rule migration snapshot: %w", err)
	}
	return snapshot, true, nil
}

func findLegacyPair(roots []string, file string, baseline legacySnapshot, initialized bool) (legacyPair, string, error) {
	var first legacyPair
	var source string
	var firstSnapshot legacySnapshot
	for _, root := range roots {
		path := filepath.Join(root, filepath.FromSlash(RepoRuleFile))
		pair, err := readLegacyPair(path)
		if err != nil {
			return legacyPair{}, "", err
		}
		snapshot := pair.snapshot()
		if snapshot == (legacySnapshot{}) {
			continue
		}
		// Every accepted legacy copy had the same bytes at migration. It
		// remains a recovery copy even after shared rules are edited.
		if initialized {
			if snapshot != baseline {
				return legacyPair{}, "", legacyConflict(path, file)
			}
			continue
		}
		if source == "" {
			first, source, firstSnapshot = pair, path, snapshot
		} else if firstSnapshot != snapshot {
			return legacyPair{}, "", legacyConflict(path, source)
		}
	}
	return first, source, nil
}

func legacyConflict(path, other string) error {
	return fmt.Errorf("divergent legacy repository rule files at %q and %q (including their lockfiles). Review both pairs and move the conflicting legacy files aside to continue; OpenBox left both unchanged", path, other)
}

func readLegacyPair(path string) (legacyPair, error) {
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return legacyPair{}, nil
	}
	if err != nil {
		return legacyPair{}, err
	}
	if !info.IsDir() {
		return legacyPair{}, fmt.Errorf("legacy repository rule directory %q is not a regular directory", dir)
	}
	raw, err := readLegacyFile(path, rulefile.MaxFileBytes)
	if err != nil {
		return legacyPair{}, err
	}
	lock, err := readLegacyFile(rulelock.PathFor(path), rulelock.MaxFileBytes)
	return legacyPair{text: raw, lock: lock}, err
}

func readLegacyFile(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("legacy repository rule file %q is not a regular file within the %d-byte limit", path, limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("legacy repository rule file %q exceeds the %d-byte limit", path, limit)
	}
	return raw, err
}

func publishRepoStore(staging, file string, pair legacyPair) error {
	if err := os.Mkdir(staging, 0o700); err != nil {
		return err
	}
	if pair.text != nil {
		if err := atomicfile.Write(filepath.Join(staging, filepath.Base(file)), pair.text, 0o600); err != nil {
			return err
		}
	}
	if pair.lock != nil {
		if err := atomicfile.Write(filepath.Join(staging, filepath.Base(rulelock.PathFor(file))), pair.lock, 0o600); err != nil {
			return err
		}
	}
	snapshot, err := json.Marshal(pair.snapshot())
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(staging, legacySnapshotName), snapshot, 0o600); err != nil {
		return err
	}
	return os.Rename(staging, filepath.Dir(file))
}
