package finops

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeHistory serves one checkout's history and can fail any read.
type fakeHistory struct {
	project              string
	commits              []HistoryCommit
	projectErr, stampErr error
	linesErr             error
	stampCalls           int
	// bases and landed answer Landed; no bases means landing is unknown.
	bases     []string
	landed    map[string]bool
	landedErr error
	// stall makes Landed wait until its context ends.
	stall bool
}

func (f *fakeHistory) Project(context.Context, string) (string, error) {
	return f.project, f.projectErr
}
func (f *fakeHistory) Stamped(context.Context, string, time.Time, int) ([]HistoryCommit, int, bool, error) {
	f.stampCalls++
	return f.commits, len(f.commits), false, f.stampErr
}
func (f *fakeHistory) Lines(_ context.Context, _ string, shas []string) (map[string]CommitLines, error) {
	out := map[string]CommitLines{}
	for _, sha := range shas {
		out[sha] = CommitLines{Added: 2, Removed: 1}
	}
	return out, f.linesErr
}
func (f *fakeHistory) Landed(ctx context.Context, _ string, shas []string) (Landing, error) {
	if f.stall {
		<-ctx.Done()
		return Landing{}, ctx.Err()
	}
	if f.landedErr != nil || len(f.bases) == 0 {
		return Landing{}, f.landedErr
	}
	out := Landing{Bases: f.bases, Commits: map[string]bool{}}
	for _, sha := range shas {
		out.Commits[sha] = f.landed[sha]
	}
	return out, nil
}

// testRepo is a repository project, as ProjectID names one.
const testRepo = "git:project"

func outcomeTask(t *testing.T, project, checkout string) (*Store, string) {
	t.Helper()
	s, status := enabledStore(t)
	o := observation(status.Epoch, "unit")
	o.Project, o.Checkout = project, checkout
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Mutate(Mutation{OperationID: "create", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "create", Project: project, Title: title("Work"), ObservationIDs: []string{"unit"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, res.WorkItemID
}

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func TestOutcomeReportsACheckoutGitCannotRead(t *testing.T) {
	checkout := t.TempDir()
	at := observation(0, "").SourceTime.Add(time.Minute)
	stamped := []HistoryCommit{{SHA: testSHA, Subject: "work", AuthorTime: at, Sessions: []string{"session"}}}
	for name, history := range map[string]*fakeHistory{
		"project": {projectErr: errors.New("no git")},
		"history": {project: testRepo, stampErr: errors.New("corrupt")},
		"lines":   {project: testRepo, commits: stamped, linesErr: errors.New("killed")},
	} {
		t.Run(name, func(t *testing.T) {
			s, task := outcomeTask(t, testRepo, checkout)
			got, err := s.Outcome(context.Background(), task, history)
			if err != nil {
				t.Fatal(err)
			}
			if got.Linked != 0 || len(got.UnavailableCheckouts) != 1 || got.UnavailableCheckouts[0] != (UnavailableCheckout{Path: checkout, Reason: CheckoutUnreadable}) {
				t.Fatalf("unreadable checkout: %+v", got)
			}
		})
	}
}

func TestOutcomeSaysAPlainDirectoryIsNotARepository(t *testing.T) {
	checkout := t.TempDir()
	s, task := outcomeTask(t, "dir:plain", checkout)
	history := &fakeHistory{project: "dir:plain"}
	got, err := s.Outcome(context.Background(), task, history)
	if err != nil || history.stampCalls != 0 || len(got.UnavailableCheckouts) != 1 || got.UnavailableCheckouts[0] != (UnavailableCheckout{Path: checkout, Reason: CheckoutNotRepository}) {
		t.Fatalf("plain directory: %+v calls=%d err=%v", got, history.stampCalls, err)
	}
}

func TestOutcomeNeverRunsGitInARelativeCheckout(t *testing.T) {
	s, task := outcomeTask(t, testRepo, filepath.Join("relative", "path"))
	history := &fakeHistory{project: testRepo}
	got, err := s.Outcome(context.Background(), task, history)
	if err != nil || history.stampCalls != 0 || len(got.UnavailableCheckouts) != 1 || got.UnavailableCheckouts[0].Reason != CheckoutUnreadable {
		t.Fatalf("relative checkout: %+v calls=%d err=%v", got, history.stampCalls, err)
	}
}

func TestOutcomeLinksAndBoundsTheSubject(t *testing.T) {
	checkout := t.TempDir()
	s, task := outcomeTask(t, testRepo, checkout)
	at := observation(0, "").SourceTime.Add(time.Minute)
	long := strings.Repeat("é", maxSubjectBytes)
	history := &fakeHistory{project: testRepo, commits: []HistoryCommit{{SHA: testSHA, Subject: long, AuthorTime: at, Sessions: []string{"other", "session"}}}}
	got, err := s.Outcome(context.Background(), task, history)
	if err != nil || got.Linked != 1 || got.Totals != (CommitTotals{LinesAdded: 2, LinesRemoved: 1}) {
		t.Fatalf("outcome: %+v %v", got, err)
	}
	if subject := got.Commits[0].Subject; len(subject) > maxSubjectBytes+len("…") || !strings.HasSuffix(subject, "…") || !strings.HasPrefix(long, strings.TrimSuffix(subject, "…")) {
		t.Fatalf("subject not bounded on a character boundary: %d bytes", len(subject))
	}
	if got.Since == nil || !got.Since.Equal(observation(0, "").SourceTime) {
		t.Fatalf("since %v", got.Since)
	}
}

func TestOutcomeRefusesUnknownWork(t *testing.T) {
	s, _ := outcomeTask(t, testRepo, t.TempDir())
	for _, id := range []string{"", "unassigned", "work-missing"} {
		if _, err := s.Outcome(context.Background(), id, &fakeHistory{}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q: %v", id, err)
		}
	}
	if _, err := s.Outcome(context.Background(), "work", nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil history: %v", err)
	}
}

func TestOutcomeReportsWhereEachCommitLanded(t *testing.T) {
	budget := landingBudget
	landingBudget = 50 * time.Millisecond
	t.Cleanup(func() { landingBudget = budget })
	const other = "fedcba9876543210fedcba9876543210fedcba98"
	at := observation(0, "").SourceTime.Add(time.Minute)
	commits := []HistoryCommit{
		{SHA: testSHA, Subject: "merged", AuthorTime: at, Sessions: []string{"session"}},
		{SHA: other, Subject: "open", AuthorTime: at.Add(time.Second), Sessions: []string{"session"}},
	}
	for name, tc := range map[string]struct {
		history          *fakeHistory
		merged, unmerged *bool
		bases            []string
	}{
		"judged":                {&fakeHistory{bases: []string{"origin/main"}, landed: map[string]bool{testSHA: true}}, ptr(true), ptr(false), []string{"origin/main"}},
		"no base":               {&fakeHistory{}, nil, nil, nil},
		"check failed":          {&fakeHistory{bases: []string{"origin/main"}, landedErr: errors.New("killed")}, nil, nil, nil},
		"check ran out of time": {&fakeHistory{bases: []string{"origin/main"}, stall: true}, nil, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s, task := outcomeTask(t, testRepo, t.TempDir())
			tc.history.project, tc.history.commits = testRepo, commits
			got, err := s.Outcome(context.Background(), task, tc.history)
			if err != nil || got.Linked != 2 {
				t.Fatalf("outcome: %+v %v", got, err)
			}
			landed := map[string]*bool{}
			for _, c := range got.Commits {
				landed[c.SHA] = c.Landed
			}
			if !samePtr(landed[testSHA], tc.merged) || !samePtr(landed[other], tc.unmerged) {
				t.Fatalf("landed %v/%v, want %v/%v", landed[testSHA], landed[other], tc.merged, tc.unmerged)
			}
			if len(got.Checkouts) != 1 || !slices.Equal(got.Checkouts[0].Bases, tc.bases) {
				t.Fatalf("checkouts %+v, want bases %v", got.Checkouts, tc.bases)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func samePtr(a, b *bool) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
