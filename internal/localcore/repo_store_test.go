package localcore

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

const worktreeRuleText = `# keep formatting and comments
version: 2
rules:
  - id: scoped-rule
    text: Keep the private file unchanged
    scope: { paths: ["fixtures/**"] }
    on_violation: warn
`

func repoStoreTestCommand(checkout string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = checkout
	for _, entry := range cmd.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	return cmd
}

func repoStoreGit(t *testing.T, checkout string, args ...string) {
	t.Helper()
	cmd := repoStoreTestCommand(checkout, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func repoStoreFixture(t *testing.T) (root, linked, legacy, store string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoStoreGit(t, root, "init", "-q", "--template=")
	repoStoreGit(t, root, "-c", "user.email=test@example.org", "-c", "user.name=OpenBox Test",
		"-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "initial")
	linked = filepath.Join(t.TempDir(), "linked worktree")
	repoStoreGit(t, root, "worktree", "add", "--detach", linked)
	legacy = filepath.Join(root, filepath.FromSlash(RepoRuleFile))
	store = filepath.Join(root, ".git", rulefile.PrivateRepoStoreDir)
	return root, linked, legacy, store
}

func seedRepoStoreLegacy(t *testing.T, legacy string) string {
	t.Helper()
	writeFile(t, legacy, worktreeRuleText)
	rules, err := rulefile.Parse([]byte(worktreeRuleText))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	check := map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("fixtures/private.txt")`}
	if err := lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodExact, Check: check}, "test-model", "test-prompt"); err != nil {
		t.Fatal(err)
	}
	if err := rulelock.Write(rulelock.PathFor(legacy), lock); err != nil {
		t.Fatal(err)
	}
	return lock.Entries[0].CheckRevisionUID
}

func assertStoreFile(t *testing.T, path, want string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Fatalf("%s = %q, %v; want %q", path, data, err, want)
	}
}

func TestRepoRuleStoreLinkedFirstMigratesThePair(t *testing.T) {
	root, linked, legacy, store := repoStoreFixture(t)
	wantRevision := seedRepoStoreLegacy(t, legacy)
	before, _, err := readRuleFile(legacy, rulefile.Options{})
	if err != nil || len(before) != 1 {
		t.Fatalf("legacy rules = %v, %v", before, err)
	}
	lockBytes, err := os.ReadFile(rulelock.PathFor(legacy))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := PreviewRepoRulePath(linked); err != nil || got != legacy {
		t.Fatalf("dry run path = %q, %v; want %q", got, err, legacy)
	}
	if _, err := os.Stat(store); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run created the store: %v", err)
	}
	active, err := RepoRulePath(linked)
	if err != nil || active != filepath.Join(store, "active", "constraints.yaml") {
		t.Fatalf("linked path = %q, %v", active, err)
	}
	for _, path := range []string{legacy, active} {
		assertStoreFile(t, path, worktreeRuleText)
		assertStoreFile(t, rulelock.PathFor(path), string(lockBytes))
	}
	for _, checkout := range []string{root, linked} {
		if got, want := CheckoutRepo("developer", checkout), LocalRepo("developer", root); got != want {
			t.Fatalf("local repo for %q = %q; want %q", checkout, got, want)
		}
		got, err := RepoRulePath(checkout)
		if err != nil || got != active {
			t.Fatalf("path for %q = %q, %v; want %q", checkout, got, err, active)
		}
		rules, _, err := (FileSource{RepoRoot: checkout}).readRepoRules()
		if err != nil || !reflect.DeepEqual(rules, before) {
			t.Fatalf("rules for %q = %v, %v; want %v", checkout, rules, err, before)
		}
	}
	lock, err := rulelock.Read(rulelock.PathFor(active))
	if err != nil || len(lock.Entries) != 1 || lock.Entries[0].CheckRevisionUID != wantRevision {
		t.Fatalf("migrated check revision = %+v, %v; want %q", lock.Entries, err, wantRevision)
	}
}

func TestRepoRuleStoreRetriesInterruptedMigrationAndConcurrentStartup(t *testing.T) {
	root, linked, legacy, store := repoStoreFixture(t)
	seedRepoStoreLegacy(t, legacy)
	// An interrupted process left a staging file, before publication.
	staging := filepath.Join(store, "migration-staging")
	writeFile(t, filepath.Join(staging, "constraints.yaml"), "interrupted write")
	active := filepath.Join(store, "active", "constraints.yaml")
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			checkout := root
			if i%2 == 0 {
				checkout = linked
			}
			got, err := RepoRulePath(checkout)
			if err != nil || got != active {
				t.Errorf("path for %q = %q, %v; want %q", checkout, got, err, active)
				return
			}
			for _, path := range []string{active, rulelock.PathFor(active)} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("publication returned before %q was available: %v", path, err)
				}
			}
		})
	}
	wg.Wait()
	assertStoreFile(t, active, worktreeRuleText)
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging directory remained after retry: %v", err)
	}
}

func TestRepoRuleStoreReportsDivergentLegacyPairsBeforeAndAfterMigration(t *testing.T) {
	root, linked, legacy, store := repoStoreFixture(t)
	seedRepoStoreLegacy(t, legacy)
	other := filepath.Join(linked, filepath.FromSlash(RepoRuleFile))
	// A text-only copy must not borrow the compiled lockfile from main.
	writeFile(t, other, worktreeRuleText)
	if _, err := RepoRulePath(root); err == nil || !strings.Contains(err.Error(), "divergent legacy repository rule files") {
		t.Fatalf("expected conflict, got %v", err)
	}
	if _, err := os.Stat(store); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conflict initialized a store: %v", err)
	}
	assertStoreFile(t, legacy, worktreeRuleText)
	assertStoreFile(t, other, worktreeRuleText)
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	active, err := RepoRulePath(linked)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(worktreeRuleText, "on_violation: warn", "on_violation: acknowledge", 1)
	writeFile(t, active, edited)
	if _, err := RepoRulePath(linked); err != nil {
		t.Fatalf("retained legacy originals block edits to shared rules: %v", err)
	}
	writeFile(t, other, edited)
	if _, err := RepoRulePath(root); err == nil || !strings.Contains(err.Error(), "divergent legacy repository rule files") {
		t.Fatalf("new conflict was not reported: %v", err)
	}
	assertStoreFile(t, active, edited)
	assertStoreFile(t, other, edited)
}

func TestRepoRuleStoreCustomCommonDirectoryCannotBeStaged(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(root, "git-metadata")
	repoStoreGit(t, root, "init", "-q", "--template=", "--separate-git-dir", meta)
	file, err := PrepareRepoRulePath(root)
	if err != nil || file != filepath.Join(meta, ".git", rulefile.PrivateRepoStoreDir, "active", "constraints.yaml") {
		t.Fatalf("custom store = %q, %v", file, err)
	}
	writeFile(t, file, worktreeRuleText)
	for _, path := range []string{file, rulelock.PathFor(file)} {
		if path != file {
			writeFile(t, path, "version: 1\nentries: []\n")
		}
		if !ProtectedRepoRulePath(path) {
			t.Fatalf("private path was not protected: %q", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		// Git may silently skip the reserved .git component when asked to
		// add it. The index, rather than its exit status, proves privacy.
		_ = repoStoreTestCommand(root, "add", "-f", "--", filepath.ToSlash(rel)).Run()
	}
	out, err := repoStoreTestCommand(root, "ls-files", "-z").Output()
	if err != nil || len(out) != 0 {
		t.Fatalf("private file entered the Git index: %q (%v)", out, err)
	}
}

func TestRepoRuleStoreIdentity(t *testing.T) {
	root, linked, _, _ := repoStoreFixture(t)
	if !SharesRuleStore(t.Context(), root, linked) || !SharesRuleStore(t.Context(), linked, root) {
		t.Fatal("worktrees must share the same Git directory")
	}
	other := t.TempDir()
	repoStoreGit(t, other, "init", "-q", "--template=")
	if SharesRuleStore(t.Context(), root, other) {
		t.Fatal("independent repository matched")
	}
	// Exercise case-insensitive volumes without assuming the filesystem type.
	alternate := filepath.Join(filepath.Dir(linked), strings.ToUpper(filepath.Base(linked)))
	if _, err := os.Stat(alternate); err == nil && !SharesRuleStore(t.Context(), root, alternate) {
		t.Fatal("equivalent worktree path changed the rule store identity")
	}
}

// What Git's own files say is what Git says, for each kind of checkout.
func TestRulePathWithoutGitIsGits(t *testing.T) {
	root, linked, legacy, store := repoStoreFixture(t)
	separate := filepath.Join(t.TempDir(), "separate")
	repoStoreGit(t, filepath.Dir(separate), "init", "-q", "--template=", "--separate-git-dir", separate+".git", separate)
	seedRepoStoreLegacy(t, legacy)
	check := func() {
		t.Helper()
		for _, checkout := range []string{root, linked, separate} {
			want, err := PreviewRepoRulePath(checkout)
			if err != nil {
				t.Fatal(err)
			}
			got, err := rulePathWithoutGit(checkout, filepath.Join(checkout, filepath.FromSlash(RepoRuleFile)), migrateRepoStore)
			if err != nil || got != want {
				t.Errorf("%s = %q, %v; want %q", checkout, got, err, want)
			}
		}
	}
	check()
	if _, err := os.Stat(store); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("looking wrote the store: %v", err)
	}
	if _, err := RepoRulePath(root); err != nil { // moves the rules into the store
		t.Fatal(err)
	}
	check()
	// Files that Git does not put there change nothing.
	writeFile(t, filepath.Join(root, ".git", "worktrees", ".DS_Store"), "x")
	check()
	// A worktree that Git pruned still has the rules of its repository.
	want, err := PreviewRepoRulePath(linked)
	if err != nil {
		t.Fatal(err)
	}
	record, err := os.ReadFile(filepath.Join(linked, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(strings.TrimSpace(strings.TrimPrefix(string(record), "gitdir:"))); err != nil {
		t.Fatal(err)
	}
	if got, err := RepoRulePath(linked); err != nil || got != want {
		t.Errorf("a pruned worktree = %q, %v; want %q", got, err, want)
	}
	if _, err := rulePathWithoutGit(root, legacy, createRepoStore); err == nil {
		t.Error("a rule can be saved without Git")
	}
	for _, text := range []string{"", "gitdir:", "nonsense"} {
		bad := t.TempDir()
		writeFile(t, filepath.Join(bad, ".git"), text)
		var problem *GitProblem
		if _, err := RepoRulePath(bad); !errors.As(err, &problem) || problem.OtherOwner {
			t.Errorf("a .git file with %q = %v", text, err)
		}
	}
}
