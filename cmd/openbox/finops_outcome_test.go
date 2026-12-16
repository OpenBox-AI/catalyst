package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// outcomeDoc mirrors the wire shape of `openbox finops outcome`, so these
// tests assert the document the desktop reads rather than a Go struct.
type outcomeDoc struct {
	Version    int    `json:"version"`
	WorkItemID string `json:"work_item_id"`
	Since      string `json:"since"`
	Commits    []struct {
		SHA          string `json:"sha"`
		Subject      string `json:"subject"`
		AuthorTime   string `json:"author_time"`
		LinesAdded   int64  `json:"lines_added"`
		LinesRemoved int64  `json:"lines_removed"`
		Checkout     string `json:"checkout"`
	} `json:"commits"`
	Linked int `json:"linked"`
	Totals struct {
		LinesAdded   int64 `json:"lines_added"`
		LinesRemoved int64 `json:"lines_removed"`
	} `json:"totals"`
	Note         string `json:"note"`
	ScanLimit    int    `json:"scan_limit"`
	BoundReached bool   `json:"bound_reached"`
	Checkouts    []struct {
		Path         string `json:"path"`
		Scanned      int    `json:"scanned"`
		BoundReached bool   `json:"bound_reached"`
	} `json:"checkouts"`
	UnavailableCheckouts []struct {
		Path   string `json:"path"`
		Reason string `json:"reason"`
	} `json:"unavailable_checkouts"`
	SessionsWithoutCheckout []struct {
		Provider  string `json:"provider"`
		SessionID string `json:"session_id"`
	} `json:"sessions_without_checkout"`
	DetailExpired bool `json:"detail_expired"`
}

func (d outcomeDoc) shas() []string {
	out := make([]string, len(d.Commits))
	for i, c := range d.Commits {
		out[i] = c.SHA
	}
	return out
}

type outcomeLedger struct {
	t     *testing.T
	store *finops.Store
	epoch uint64
	n     int
}

func newOutcomeLedger(t *testing.T) *outcomeLedger {
	t.Helper()
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = store.Ensure(); err != nil {
		t.Fatal(err)
	}
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	return &outcomeLedger{t: t, store: store, epoch: status.Epoch}
}

// use records one counted coding call of a session and returns its id.
func (l *outcomeLedger) use(session, project, checkout string, at time.Time) string {
	l.t.Helper()
	l.n++
	id := "unit-" + strconv.Itoa(l.n)
	o := finops.Observation{ID: id, Epoch: l.epoch, Provider: "claude-code", Project: project, Checkout: checkout, SessionID: session, SourceID: "native", CanonicalID: id, Lane: "hook", Granularity: "call", Model: "unpriced-test-model", Purpose: "coding", SourceTime: at, ObservedAt: at, Raw: finops.Tokens{Input: finops.Ptr(10), Output: finops.Ptr(5), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0)}, CacheSemantics: "separate", Evidence: "test"}
	if err := l.store.Record(o); err != nil {
		l.t.Fatal(err)
	}
	return id
}

// task files the given usage under a new task and returns its id.
func (l *outcomeLedger) task(project, title string, units ...string) string {
	l.t.Helper()
	status, err := l.store.Status()
	if err != nil {
		l.t.Fatal(err)
	}
	kind := "feature"
	res, err := l.store.Mutate(finops.Mutation{OperationID: "create-" + title, Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: project, Title: &title, Type: &kind, ObservationIDs: units})
	if err != nil {
		l.t.Fatal(err)
	}
	return res.WorkItemID
}

type outcomeRepo struct {
	t       *testing.T
	dir     string
	project string
}

func newOutcomeRepo(t *testing.T) *outcomeRepo {
	t.Helper()
	r := &outcomeRepo{t: t, dir: t.TempDir()}
	r.git(time.Time{}, nil, "init", "-q", "-b", "main")
	project, err := finops.ProjectID(r.dir)
	if err != nil || !strings.HasPrefix(project, "git:") {
		t.Fatalf("project of a fresh repository: %q %v", project, err)
	}
	r.project = project
	return r
}

func (r *outcomeRepo) git(at time.Time, stdin []byte, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=Dev", "-c", "user.email=dev@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0")
	if !at.IsZero() {
		stamp := at.UTC().Format(time.RFC3339)
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE="+stamp, "GIT_COMMITTER_DATE="+stamp)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit appends lines to a file and commits it, stamped with sessions.
func (r *outcomeRepo) commit(at time.Time, subject string, lines int, sessions ...string) string {
	r.t.Helper()
	f, err := os.OpenFile(filepath.Join(r.dir, "work.txt"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		r.t.Fatal(err)
	}
	for i := range lines {
		fmt.Fprintf(f, "%s line %d\n", subject, i)
	}
	f.Close()
	r.git(at, nil, "add", "work.txt")
	args := []string{"commit", "-q", "-m", subject}
	if len(sessions) > 0 {
		trailers := make([]string, len(sessions))
		for i, s := range sessions {
			trailers[i] = "OpenBox-Session: " + s
		}
		args = append(args, "-m", strings.Join(trailers, "\n"))
	}
	r.git(at, nil, args...)
	return r.git(time.Time{}, nil, "rev-parse", "HEAD")
}

func runOutcome(t *testing.T, id string) outcomeDoc {
	t.Helper()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"finops", "outcome", "--work-item", id, "--json"}); code != exitOK {
		t.Fatalf("outcome exit %d: %s %s", code, out.String(), errb.String())
	}
	var doc struct {
		Kind string     `json:"kind"`
		Data outcomeDoc `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.Kind != "outcome" {
		t.Fatalf("outcome document %q: %v", out.String(), err)
	}
	if doc.Data.WorkItemID != id || doc.Data.ScanLimit != 2000 || doc.Data.Note == "" || doc.Data.Linked != len(doc.Data.Commits) {
		t.Fatalf("outcome envelope: %+v", doc.Data)
	}
	return doc.Data
}

func outcomeBase() time.Time { return time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second) }

func TestFinopsOutcomeLinksAStampedCommitToItsTask(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, repo.dir, t0))
	sha := repo.commit(t0.Add(time.Minute), "add the feature", 3, "sess-A")

	got := runOutcome(t, task)
	if got.Linked != 1 || got.Commits[0].SHA != sha || got.Commits[0].Subject != "add the feature" || got.Commits[0].Checkout != repo.dir {
		t.Fatalf("linked commits: %+v", got)
	}
	at, err := time.Parse(time.RFC3339, got.Commits[0].AuthorTime)
	if err != nil || !at.Equal(t0.Add(time.Minute)) {
		t.Fatalf("author time %q %v", got.Commits[0].AuthorTime, err)
	}
	if got.Totals.LinesAdded != 3 || got.Totals.LinesRemoved != 0 || got.BoundReached || len(got.Checkouts) != 1 || got.Checkouts[0].Scanned != 1 {
		t.Fatalf("totals and scan: %+v", got)
	}
	if !strings.Contains(got.Note, "not counted") {
		t.Fatalf("the note must say unstamped commits are not counted: %q", got.Note)
	}
}

func TestFinopsOutcomeDoesNotCountUnstampedCommits(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, repo.dir, t0))
	stamped := repo.commit(t0.Add(time.Minute), "stamped", 1, "sess-A")
	repo.commit(t0.Add(2*time.Minute), "by hand", 5)

	got := runOutcome(t, task)
	if strings.Join(got.shas(), ",") != stamped || got.Totals.LinesAdded != 1 || got.Checkouts[0].Scanned != 2 {
		t.Fatalf("unstamped commit counted: %+v", got)
	}
}

func TestFinopsOutcomeExcludesMerges(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, repo.dir, t0))
	repo.commit(t0.Add(time.Minute), "base", 1)
	repo.git(time.Time{}, nil, "checkout", "-q", "-b", "side")
	side := repo.commit(t0.Add(2*time.Minute), "side work", 2, "sess-A")
	repo.git(time.Time{}, nil, "checkout", "-q", "main")
	if err := os.WriteFile(filepath.Join(repo.dir, "other.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo.git(t0.Add(3*time.Minute), nil, "add", "other.txt")
	repo.git(t0.Add(3*time.Minute), nil, "commit", "-q", "-m", "main moves")
	repo.git(t0.Add(4*time.Minute), nil, "merge", "-q", "--no-ff", "-m", "merge side\n\nOpenBox-Session: sess-A", "side")

	got := runOutcome(t, task)
	if strings.Join(got.shas(), ",") != side {
		t.Fatalf("want only the non-merge stamped commit %s: %+v", side, got.shas())
	}
}

func TestFinopsOutcomeCreditsACommitAfterATaskSwitchToTheNewerTask(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	first := ledger.task(repo.project, "first", ledger.use("sess-A", repo.project, repo.dir, t0))
	second := ledger.task(repo.project, "second", ledger.use("sess-A", repo.project, repo.dir, t0.Add(10*time.Minute)))
	early := repo.commit(t0.Add(5*time.Minute), "first work", 1, "sess-A")
	late := repo.commit(t0.Add(15*time.Minute), "second work", 1, "sess-A")

	if got := runOutcome(t, first); strings.Join(got.shas(), ",") != early {
		t.Fatalf("first task: %v, want %s", got.shas(), early)
	}
	if got := runOutcome(t, second); strings.Join(got.shas(), ",") != late {
		t.Fatalf("second task: %v, want %s", got.shas(), late)
	}
}

func TestFinopsOutcomeCreditsATwoSessionCommitOnce(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	older := ledger.task(repo.project, "older", ledger.use("sess-A", repo.project, repo.dir, t0))
	newer := ledger.task(repo.project, "newer", ledger.use("sess-B", repo.project, repo.dir, t0.Add(10*time.Minute)))
	shared := repo.commit(t0.Add(20*time.Minute), "shared", 2, "sess-A", "sess-B")

	if got := runOutcome(t, older); got.Linked != 0 {
		t.Fatalf("older task also credited: %v", got.shas())
	}
	if got := runOutcome(t, newer); strings.Join(got.shas(), ",") != shared {
		t.Fatalf("newer task: %v, want %s", got.shas(), shared)
	}
}

func TestFinopsOutcomeIgnoresAStampedCommitInAnotherProject(t *testing.T) {
	ledger, repo, other, t0 := newOutcomeLedger(t), newOutcomeRepo(t), newOutcomeRepo(t), outcomeBase()
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, repo.dir, t0))
	ledger.use("sess-A", other.project, other.dir, t0.Add(time.Minute))
	other.commit(t0.Add(2*time.Minute), "elsewhere", 4, "sess-A")

	got := runOutcome(t, task)
	if got.Linked != 0 {
		t.Fatalf("commit in another project linked: %+v", got)
	}
	for _, c := range got.Checkouts {
		if c.Path == other.dir {
			t.Fatalf("another project's checkout was scanned: %+v", got.Checkouts)
		}
	}
}

func TestFinopsOutcomeFindsTheCheckoutOnAnotherRecordOfTheSession(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, "", t0.Add(time.Minute)))
	ledger.use("sess-A", repo.project, repo.dir, t0)
	sha := repo.commit(t0.Add(2*time.Minute), "work", 1, "sess-A")

	got := runOutcome(t, task)
	if strings.Join(got.shas(), ",") != sha || len(got.SessionsWithoutCheckout) != 0 {
		t.Fatalf("checkout from the session's other record not used: %+v", got)
	}
}

func TestFinopsOutcomeReportsASessionWithNoCheckout(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, "", t0))
	repo.commit(t0.Add(time.Minute), "work", 1, "sess-A")

	got := runOutcome(t, task)
	if got.Linked != 0 || len(got.SessionsWithoutCheckout) != 1 || got.SessionsWithoutCheckout[0].SessionID != "sess-A" || got.SessionsWithoutCheckout[0].Provider != "claude-code" {
		t.Fatalf("session with no checkout not reported: %+v", got)
	}
}

func TestFinopsOutcomeReportsTheScanBound(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, repo.dir, t0))
	var stream bytes.Buffer
	for i := 1; i <= 2001; i++ {
		msg := fmt.Sprintf("commit %d\n\nOpenBox-Session: sess-A\n", i)
		fmt.Fprintf(&stream, "commit refs/heads/main\nmark :%d\nauthor Dev <dev@example.com> %d +0000\ncommitter Dev <dev@example.com> %d +0000\ndata %d\n%s", i, t0.Unix()+int64(i), t0.Unix()+int64(i), len(msg), msg)
		if i > 1 {
			fmt.Fprintf(&stream, "from :%d\n", i-1)
		}
		stream.WriteString("\n")
	}
	repo.git(time.Time{}, stream.Bytes(), "fast-import", "--quiet")

	got := runOutcome(t, task)
	if !got.BoundReached || len(got.Checkouts) != 1 || !got.Checkouts[0].BoundReached || got.Checkouts[0].Scanned != 2000 || got.Linked != 2000 {
		t.Fatalf("bound not reported: bound=%v checkouts=%+v linked=%d", got.BoundReached, got.Checkouts, got.Linked)
	}
}

func TestFinopsOutcomeReportsAMissingCheckout(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	gone := filepath.Join(t.TempDir(), "removed-worktree")
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, gone, t0))

	got := runOutcome(t, task)
	if len(got.UnavailableCheckouts) != 1 || got.UnavailableCheckouts[0].Path != gone || got.UnavailableCheckouts[0].Reason != "missing" {
		t.Fatalf("missing checkout not reported: %+v", got.UnavailableCheckouts)
	}
}

func TestFinopsOutcomeSaysAPlainDirectoryIsNotARepository(t *testing.T) {
	ledger, plain, t0 := newOutcomeLedger(t), t.TempDir(), outcomeBase()
	project, err := finops.ProjectID(plain)
	if err != nil || !strings.HasPrefix(project, "dir:") {
		t.Fatalf("project of a plain directory: %q %v", project, err)
	}
	task := ledger.task(project, "feature", ledger.use("sess-A", project, plain, t0))

	got := runOutcome(t, task)
	if len(got.UnavailableCheckouts) != 1 || got.UnavailableCheckouts[0].Path != plain || got.UnavailableCheckouts[0].Reason != "not_a_repository" {
		t.Fatalf("plain directory: %+v", got.UnavailableCheckouts)
	}
}

func TestFinopsOutcomeLineCountsMatchShortstat(t *testing.T) {
	ledger, repo, t0 := newOutcomeLedger(t), newOutcomeRepo(t), outcomeBase()
	task := ledger.task(repo.project, "feature", ledger.use("sess-A", repo.project, repo.dir, t0))
	repo.commit(t0.Add(time.Minute), "grow", 6, "sess-A")
	if err := os.WriteFile(filepath.Join(repo.dir, "work.txt"), []byte("rewritten\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo.git(t0.Add(2*time.Minute), nil, "commit", "-q", "-a", "-m", "shrink", "-m", "OpenBox-Session: sess-A")

	got := runOutcome(t, task)
	if got.Linked != 2 {
		t.Fatalf("want two linked commits: %+v", got)
	}
	re := regexp.MustCompile(`(\d+) insertions?\(\+\)|(\d+) deletions?\(-\)`)
	var added, removed int64
	for _, c := range got.Commits {
		var a, r int64
		for _, m := range re.FindAllStringSubmatch(repo.git(time.Time{}, nil, "show", "--shortstat", "--format=", c.SHA), -1) {
			if m[1] != "" {
				a, _ = strconv.ParseInt(m[1], 10, 64)
			} else {
				r, _ = strconv.ParseInt(m[2], 10, 64)
			}
		}
		if c.LinesAdded != a || c.LinesRemoved != r {
			t.Fatalf("%s: got +%d -%d, --shortstat says +%d -%d", c.SHA, c.LinesAdded, c.LinesRemoved, a, r)
		}
		added, removed = added+a, removed+r
	}
	if got.Totals.LinesAdded != added || got.Totals.LinesRemoved != removed || removed == 0 {
		t.Fatalf("totals +%d -%d, want +%d -%d", got.Totals.LinesAdded, got.Totals.LinesRemoved, added, removed)
	}
}

func TestFinopsOutcomeArgumentsAreClosed(t *testing.T) {
	newOutcomeLedger(t)
	for _, args := range [][]string{
		{"finops", "outcome", "--json"},
		{"finops", "outcome", "--work-item", "--json"},
		{"finops", "outcome", "--work-item", "work-1"},
		{"finops", "outcome", "--work-item", "work 1", "--json"},
		{"finops", "outcome", "--work-item", "-work", "--json"},
		{"finops", "outcome", "--work-item", "work-1", "--work-item", "work-2", "--json"},
		{"finops", "outcome", "--work-item", "work-1", "--json", "--query-stdin"},
		{"finops", "outcome", "--work-item", "unassigned", "--json"},
		{"finops", "outcome", "--work-item", "work-unknown", "--json"},
	} {
		a, out, _ := testApp(nil)
		if code := a.run(args); code == exitOK || !strings.Contains(out.String(), "invalid_input") {
			t.Fatalf("%v: exit %d %s", args, code, out.String())
		}
	}
}
