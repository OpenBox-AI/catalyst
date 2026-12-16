package git

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// isolated reads r with no global or system git config, so the developer's own
// settings cannot add a base.
func (r *historyRepo) isolated() Git {
	return Git{Dir: r.dir, Env: append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")}
}

// featureRepo has main with one commit and a feature branch with two more,
// returned oldest first.
func featureRepo(t *testing.T) (*historyRepo, []string) {
	t.Helper()
	r := newHistoryRepo(t)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	r.commit(at, "base.txt", "base\n", "base")
	r.git(time.Time{}, "checkout", "-q", "-b", "feature")
	one := r.commit(at.Add(time.Minute), "one.txt", "one\n", "one", "sess")
	two := r.commit(at.Add(2*time.Minute), "two.txt", "two\n", "two", "sess")
	r.git(time.Time{}, "checkout", "-q", "main")
	return r, []string{one, two}
}

func landedFor(t *testing.T, g Git, bases []string, shas []string) map[string]bool {
	t.Helper()
	got, err := g.Landed(context.Background(), bases, shas)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLandedFollowsAMergeCommit(t *testing.T) {
	r, shas := featureRepo(t)
	g := r.isolated()
	if got := landedFor(t, g, []string{"main"}, shas); got[shas[0]] || got[shas[1]] {
		t.Fatalf("before the merge: %v, want nothing landed", got)
	}
	r.git(time.Time{}, "merge", "-q", "--no-ff", "-m", "merge feature", "feature")
	if got := landedFor(t, g, []string{"main"}, shas); !got[shas[0]] || !got[shas[1]] {
		t.Fatalf("after the merge: %v, want both landed", got)
	}
}

func TestLandedRecognisesARebasedCommit(t *testing.T) {
	r, shas := featureRepo(t)
	r.commit(time.Time{}, "other.txt", "other\n", "main moves")
	r.git(time.Time{}, "cherry-pick", shas[0])
	got := landedFor(t, r.isolated(), []string{"main"}, shas)
	if !got[shas[0]] || got[shas[1]] {
		t.Fatalf("got %v, want only the cherry-picked commit landed", got)
	}
}

func TestLandedOnAnyOfSeveralBases(t *testing.T) {
	r, shas := featureRepo(t)
	r.git(time.Time{}, "branch", "integration", "feature")
	got := landedFor(t, r.isolated(), []string{"main", "integration"}, shas)
	if !got[shas[0]] || !got[shas[1]] {
		t.Fatalf("got %v, want both landed on the second base", got)
	}
}

func TestLandedRefusesAnArgumentThatReadsAsAnOption(t *testing.T) {
	r, shas := featureRepo(t)
	if _, err := r.isolated().Landed(context.Background(), []string{"--output=x"}, shas); err == nil {
		t.Fatal("an option-shaped base was accepted")
	}
	if _, err := r.isolated().Landed(context.Background(), []string{"main"}, []string{"HEAD"}); err == nil {
		t.Fatal("a non-sha revision was accepted")
	}
}

func TestBaseRefsReadsConfiguredBasesAndReportsMissingOnes(t *testing.T) {
	r, _ := featureRepo(t)
	r.git(time.Time{}, "config", "--add", BaseConfigKey, "feature")
	r.git(time.Time{}, "config", "--add", BaseConfigKey, "gone")
	r.git(time.Time{}, "config", "--add", BaseConfigKey, "feature")
	bases, missing, err := r.isolated().BaseRefs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"feature"}, bases); diff != "" {
		t.Fatalf("bases (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"gone"}, missing); diff != "" {
		t.Fatalf("missing (-want +got):\n%s", diff)
	}
}

func TestBaseRefsFallsBackToOriginsDefaultBranch(t *testing.T) {
	origin, _ := featureRepo(t)
	clone := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", origin.dir, clone).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	bases, missing, err := Git{Dir: clone, Env: append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")}.BaseRefs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"origin/main"}, bases); diff != "" || len(missing) != 0 {
		t.Fatalf("bases (-want +got):\n%s\nmissing %v", diff, missing)
	}
}

func TestBaseRefsWithNoConfigAndNoOriginIsEmpty(t *testing.T) {
	r, _ := featureRepo(t)
	bases, missing, err := r.isolated().BaseRefs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bases) != 0 || len(missing) != 0 {
		t.Fatalf("bases %v missing %v, want none", bases, missing)
	}
}

func TestLandingChecksWriteNothing(t *testing.T) {
	r, shas := featureRepo(t)
	r.git(time.Time{}, "config", "--add", BaseConfigKey, "main")
	before := gitDirState(t, r.dir)
	g := r.isolated()
	if _, _, err := g.BaseRefs(context.Background()); err != nil {
		t.Fatal(err)
	}
	landedFor(t, g, []string{"main"}, shas)
	if after := gitDirState(t, r.dir); after != before {
		t.Fatalf("the git directory changed:\nbefore %s\nafter  %s", before, after)
	}
}

// gitDirState lists every entry under .git with its size and modification time.
func gitDirState(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(filepath.Join(dir, ".git"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %d %s\n", path, info.Size(), info.ModTime())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestBaseRefsReportsADanglingOriginHead(t *testing.T) {
	origin, _ := featureRepo(t)
	clone := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", origin.dir, clone).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	g := Git{Dir: clone, Env: append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")}
	if out, err := exec.Command("git", "-C", clone, "update-ref", "-d", "refs/remotes/origin/main").CombinedOutput(); err != nil {
		t.Fatalf("drop origin/main: %v\n%s", err, out)
	}
	bases, missing, err := g.BaseRefs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bases) != 0 || !slices.Equal(missing, []string{"origin/main"}) {
		t.Fatalf("bases %v missing %v, want none and origin/main missing", bases, missing)
	}
}
