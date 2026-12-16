package git

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// historyRepo is a plain temporary repository with no OpenBox hook, so every
// trailer in it is one the test wrote.
type historyRepo struct {
	t   *testing.T
	dir string
}

func newHistoryRepo(t *testing.T) *historyRepo {
	t.Helper()
	r := &historyRepo{t: t, dir: t.TempDir()}
	r.git(time.Time{}, "init", "-q", "-b", "main")
	return r
}

func (r *historyRepo) git(at time.Time, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=Dev", "-c", "user.email=dev@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0")
	if !at.IsZero() {
		stamp := at.UTC().Format(time.RFC3339)
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE="+stamp, "GIT_COMMITTER_DATE="+stamp)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes content to name and commits it with the given trailers.
func (r *historyRepo) commit(at time.Time, name, content, subject string, sessions ...string) string {
	r.t.Helper()
	if err := os.WriteFile(r.dir+"/"+name, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git(at, "add", name)
	args := []string{"commit", "-q", "-m", subject}
	if len(sessions) > 0 {
		lines := make([]string, len(sessions))
		for i, s := range sessions {
			lines[i] = TrailerKey + ": " + s
		}
		args = append(args, "-m", strings.Join(lines, "\n"))
	}
	r.git(at, args...)
	return r.git(time.Time{}, "rev-parse", "HEAD")
}

func TestStampedCommitsReadsTrailersAndSkipsUnstampedAndMerges(t *testing.T) {
	r := newHistoryRepo(t)
	base := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	stamped := r.commit(base, "a.txt", "one\n", "stamped work", "sess-A")
	r.commit(base.Add(time.Minute), "b.txt", "two\n", "by hand")
	r.git(time.Time{}, "checkout", "-q", "-b", "side")
	side := r.commit(base.Add(2*time.Minute), "c.txt", "three\n", "side work", "sess-B", "sess-C")
	r.git(time.Time{}, "checkout", "-q", "main")
	r.commit(base.Add(3*time.Minute), "d.txt", "four\n", "main moves")
	r.git(base.Add(4*time.Minute), "merge", "-q", "--no-ff", "-m", "merge side\n\nOpenBox-Session: sess-A", "side")

	got, scanned, bounded, err := Git{Dir: r.dir}.StampedCommits(context.Background(), base, 100)
	if err != nil {
		t.Fatal(err)
	}
	if bounded {
		t.Fatal("bounded with 4 commits under a limit of 100")
	}
	if scanned != 4 {
		t.Fatalf("scanned %d non-merge commits, want 4", scanned)
	}
	shas := map[string]StampedCommit{}
	for _, c := range got {
		shas[c.SHA] = c
	}
	if len(got) != 2 {
		t.Fatalf("got %d stamped commits, want the two stamped non-merge ones: %+v", len(got), got)
	}
	if c := shas[stamped]; c.Subject != "stamped work" || !c.AuthorTime.Equal(base) || !cmp.Equal(c.Sessions, []string{"sess-A"}) {
		t.Fatalf("stamped commit read as %+v", c)
	}
	if c := shas[side]; !cmp.Equal(c.Sessions, []string{"sess-B", "sess-C"}) {
		t.Fatalf("side branch commit read as %+v", c)
	}
}

func TestStampedCommitsHonoursSinceAndReportsTheBound(t *testing.T) {
	r := newHistoryRepo(t)
	base := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
	r.commit(base, "old.txt", "x\n", "before the work", "sess-A")
	for i := range 3 {
		r.commit(base.Add(time.Duration(i+1)*time.Hour), "f"+strconv.Itoa(i), "y\n", "work", "sess-A")
	}
	g := Git{Dir: r.dir}
	got, scanned, bounded, err := g.StampedCommits(context.Background(), base.Add(30*time.Minute), 100)
	if err != nil || bounded || scanned != 3 || len(got) != 3 {
		t.Fatalf("since: got %d scanned %d bounded %v err %v", len(got), scanned, bounded, err)
	}
	got, scanned, bounded, err = g.StampedCommits(context.Background(), base, 2)
	if err != nil || !bounded || scanned != 2 || len(got) != 2 {
		t.Fatalf("bound: got %d scanned %d bounded %v err %v", len(got), scanned, bounded, err)
	}
}

func TestStampedCommitsOnAnEmptyRepositoryIsEmpty(t *testing.T) {
	r := newHistoryRepo(t)
	got, scanned, bounded, err := Git{Dir: r.dir}.StampedCommits(context.Background(), time.Now().Add(-time.Hour), 10)
	if err != nil || len(got) != 0 || scanned != 0 || bounded {
		t.Fatalf("empty repo: %v %d %v %v", got, scanned, bounded, err)
	}
}

func TestStampedCommitsFailsOutsideARepository(t *testing.T) {
	if _, _, _, err := (Git{Dir: t.TempDir()}).StampedCommits(context.Background(), time.Now().Add(-time.Hour), 10); err == nil {
		t.Fatal("read history outside a repository")
	}
}

func TestLineCountsMatchShortstat(t *testing.T) {
	r := newHistoryRepo(t)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	first := r.commit(at, "a.txt", "1\n2\n3\n", "add", "sess-A")
	second := r.commit(at.Add(time.Minute), "a.txt", "1\nchanged\n3\n4\n5\n", "edit", "sess-A")
	if err := os.WriteFile(r.dir+"/bin.dat", []byte{0, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	r.git(at.Add(2*time.Minute), "add", "bin.dat")
	r.git(at.Add(2*time.Minute), "commit", "-q", "-m", "binary only")
	binary := r.git(time.Time{}, "rev-parse", "HEAD")

	got, err := Git{Dir: r.dir}.LineCounts(context.Background(), []string{first, second, binary})
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(\d+) insertions?\(\+\)|(\d+) deletions?\(-\)`)
	for _, sha := range []string{first, second, binary} {
		var want LineCount
		for _, m := range re.FindAllStringSubmatch(r.git(time.Time{}, "show", "--shortstat", "--format=", sha), -1) {
			if m[1] != "" {
				want.Added, _ = strconv.ParseInt(m[1], 10, 64)
			} else {
				want.Removed, _ = strconv.ParseInt(m[2], 10, 64)
			}
		}
		if got[sha] != want {
			t.Fatalf("%s: got %+v, want --shortstat %+v", sha, got[sha], want)
		}
	}
	if got[second] != (LineCount{Added: 3, Removed: 1}) {
		t.Fatalf("edit counted %+v, want 3 added 1 removed", got[second])
	}
}

func TestLineCountsRefusesAnythingButAFullSHA(t *testing.T) {
	r := newHistoryRepo(t)
	for _, bad := range []string{"HEAD", "--output=/tmp/x", "abc"} {
		if _, err := (Git{Dir: r.dir}).LineCounts(context.Background(), []string{bad}); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestReadOnlyEnvDropsRepositoryOverridesAndForbidsFetching(t *testing.T) {
	env := readOnlyEnv([]string{"PATH=/bin", "GIT_DIR=/elsewhere", "GIT_WORK_TREE=/w", "GIT_INDEX_FILE=/i", "GIT_COMMON_DIR=/c", "GIT_NO_LAZY_FETCH=0", "LC_ALL=fr_FR.UTF-8"})
	want := []string{"PATH=/bin", "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "LANGUAGE=C"}
	if diff := cmp.Diff(want, env); diff != "" {
		t.Fatalf("env (-want +got):\n%s", diff)
	}
}
