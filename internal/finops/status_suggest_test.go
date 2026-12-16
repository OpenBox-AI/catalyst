package finops

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestSuggestForDecidesOneSuggestion(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	statusAt := now.Add(-30 * 24 * time.Hour)
	open := WorkItem{Status: "in_progress", StatusAt: &statusAt}
	commit := func(at time.Time, landed *bool) LinkedCommit {
		return LinkedCommit{SHA: testSHA, AuthorTime: at, Checkout: "/repo", Landed: landed}
	}
	withCommits := func(commits ...LinkedCommit) Outcome {
		return Outcome{Commits: commits, Checkouts: []CheckoutScan{{Path: "/repo", Bases: []string{"origin/main"}}}}
	}
	recent := statusAt.Add(time.Hour)
	merged := withCommits(commit(recent, ptr(true)))
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	day, week, second := 24*time.Hour, IdleAfter, time.Second
	with := func(o Outcome, change func(*Outcome)) Outcome { change(&o); return o }

	cases := []struct {
		name string
		item WorkItem
		last time.Time
		out  Outcome
		want *Suggestion
	}{
		{"merged and quiet a day", open, ago(day), merged, &Suggestion{Kind: SuggestReadyToClose, Since: ago(day), Bases: []string{"origin/main"}}},
		{"merged but still active", open, ago(day - second), merged, nil},
		{"reopened work is open too", WorkItem{Status: "reopened", StatusAt: &statusAt}, ago(day), merged, &Suggestion{Kind: SuggestReadyToClose, Since: ago(day), Bases: []string{"origin/main"}}},
		{"unmerged and idle a week", open, ago(week), withCommits(commit(recent, ptr(true)), commit(recent, ptr(false))), &Suggestion{Kind: SuggestIdleUnmerged, Since: ago(week), Unmerged: 1}},
		{"unmerged, not yet idle", open, ago(week - second), withCommits(commit(recent, ptr(false))), nil},
		{"no commits, idle a week", open, ago(week), Outcome{}, &Suggestion{Kind: SuggestIdle, Since: ago(week)}},
		{"no commits, not yet idle", open, ago(week - second), Outcome{}, nil},
		{"landing unknown is never ready", open, ago(2 * day), withCommits(commit(recent, nil)), nil},
		{"landing unknown goes idle", open, ago(week), withCommits(commit(recent, nil)), &Suggestion{Kind: SuggestIdle, Since: ago(week)}},
		{"unreadable checkout withholds ready", open, ago(2 * day), with(merged, func(o *Outcome) { o.UnavailableCheckouts = []UnavailableCheckout{{Path: "/gone"}} }), nil},
		{"session without checkout withholds ready", open, ago(2 * day), with(merged, func(o *Outcome) { o.SessionsWithoutCheckout = []OutcomeSession{{SessionID: "s"}} }), nil},
		{"capped scan withholds ready", open, ago(2 * day), with(merged, func(o *Outcome) { o.BoundReached = true }), nil},
		{"expired detail withholds ready", open, ago(2 * day), with(merged, func(o *Outcome) { o.DetailExpired = true }), nil},
		{"completed, then used", WorkItem{Status: "completed", StatusAt: ptr(ago(2 * day))}, ago(day), Outcome{}, &Suggestion{Kind: SuggestActiveAgain, Since: ago(day)}},
		{"abandoned, then committed", WorkItem{Status: "abandoned", StatusAt: ptr(ago(2 * day))}, ago(3 * day), withCommits(commit(ago(day), nil)), &Suggestion{Kind: SuggestActiveAgain, Since: ago(day)}},
		{"completed and quiet", WorkItem{Status: "completed", StatusAt: ptr(ago(2 * day))}, ago(3 * day), merged, nil},
		{"older work reads its creation as the status time", WorkItem{Status: "in_progress", CreatedAt: statusAt}, ago(day), merged, &Suggestion{Kind: SuggestReadyToClose, Since: ago(day), Bases: []string{"origin/main"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := suggestFor(tc.item, tc.last, tc.out, now)
			if !sameSuggestion(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A status re-saved after the evidence ("Keep open") hides the suggestion
// until a newer commit lands or the work sits idle for another full window.
func TestSuggestForNeedsEvidenceNewerThanTheStatus(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	kept := now.Add(-2 * 24 * time.Hour)
	item := WorkItem{Status: "in_progress", StatusAt: &kept}
	merged := Outcome{Commits: []LinkedCommit{{SHA: testSHA, AuthorTime: kept.Add(-time.Hour), Checkout: "/repo", Landed: ptr(true)}}, Checkouts: []CheckoutScan{{Path: "/repo", Bases: []string{"origin/main"}}}}
	if got := suggestFor(item, kept.Add(-time.Hour), merged, now); got != nil {
		t.Fatalf("right after keep open: %+v, want none", got)
	}
	newer := merged
	newer.Commits = append([]LinkedCommit{{SHA: "fedcba9876543210fedcba9876543210fedcba98", AuthorTime: kept.Add(time.Hour), Checkout: "/repo", Landed: ptr(true)}}, merged.Commits...)
	if got := suggestFor(item, kept.Add(time.Hour), newer, now); got == nil || got.Kind != SuggestReadyToClose {
		t.Fatalf("after a newer landed commit: %+v, want ready_to_close", got)
	}
	if got := suggestFor(item, kept.Add(-time.Hour), merged, kept.Add(IdleAfter)); got == nil || got.Kind != SuggestIdle {
		t.Fatalf("a full idle window later: %+v, want idle", got)
	}
}

func TestOutcomeCarriesTheSuggestion(t *testing.T) {
	checkout := t.TempDir()
	s, task := outcomeTask(t, testRepo, checkout)
	used := observation(0, "").SourceTime
	history := &fakeHistory{project: testRepo, bases: []string{"origin/main"}, landed: map[string]bool{testSHA: true},
		commits: []HistoryCommit{{SHA: testSHA, Subject: "work", AuthorTime: used.Add(time.Minute), Sessions: []string{"session"}}}}
	outcome := func() *Suggestion {
		t.Helper()
		got, err := s.Outcome(context.Background(), task, history)
		if err != nil {
			t.Fatal(err)
		}
		return got.Suggestion
	}

	if got := outcome(); got != nil {
		t.Fatalf("while active: %+v, want none", got)
	}
	later(s, ReadyQuiet+time.Hour)
	if got := outcome(); got == nil || got.Kind != SuggestReadyToClose || !slices.Equal(got.Bases, []string{"origin/main"}) {
		t.Fatalf("merged and quiet: %+v, want ready_to_close on origin/main", got)
	}

	setStatus(t, s, task, "keep", "in_progress")
	if got := outcome(); got != nil {
		t.Fatalf("after keep open: %+v, want none", got)
	}

	setStatus(t, s, task, "close", "completed")
	later(s, time.Hour)
	history.commits = append(history.commits, HistoryCommit{SHA: "fedcba9876543210fedcba9876543210fedcba98", Subject: "more", AuthorTime: s.now(), Sessions: []string{"session"}})
	if got := outcome(); got == nil || got.Kind != SuggestActiveAgain {
		t.Fatalf("a commit after completion: %+v, want active_again", got)
	}
}

// Idle time comes from the task's own usage, however old, not from the
// period a list shows.
func TestOutcomeMeasuresIdleFromTheWholeHistory(t *testing.T) {
	s, task := outcomeTask(t, testRepo, t.TempDir())
	later(s, IdleAfter+time.Hour)
	got, err := s.Outcome(context.Background(), task, &fakeHistory{project: testRepo})
	if err != nil {
		t.Fatal(err)
	}
	if want := observation(0, "").SourceTime; got.Suggestion == nil || got.Suggestion.Kind != SuggestIdle || !got.Suggestion.Since.Equal(want) {
		t.Fatalf("suggestion %+v, want idle since the usage at %v", got.Suggestion, want)
	}
}

func sameSuggestion(a, b *Suggestion) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind == b.Kind && a.Since.Equal(b.Since) && a.Unmerged == b.Unmerged && slices.Equal(a.Bases, b.Bases)
}

// OpenBox's own analysis of a task is not the developer working on it.
func TestAnalysisUsageIsNotActivity(t *testing.T) {
	s, task := outcomeTask(t, testRepo, t.TempDir())
	coding := observation(0, "").SourceTime
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	analysis := observation(current.Epoch, "analysis")
	analysis.Project, analysis.Purpose, analysis.SourceTime = testRepo, "openbox_analysis", coding.Add(30*time.Minute)
	if err := s.Record(analysis); err != nil {
		t.Fatal(err)
	}
	if current, err = s.Status(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mutate(Mutation{OperationID: "assign", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "assign", WorkItemID: task, ObservationIDs: []string{"analysis"}}); err != nil {
		t.Fatal(err)
	}
	later(s, IdleAfter+time.Hour)
	got, err := s.Outcome(context.Background(), task, &fakeHistory{project: testRepo})
	if err != nil {
		t.Fatal(err)
	}
	if got.Suggestion == nil || !got.Suggestion.Since.Equal(coding) {
		t.Fatalf("suggestion %+v, want idle since the coding usage at %v", got.Suggestion, coding)
	}
}

// Work closed before StatusAt was recorded reads its last update as the
// status time, so earlier usage does not read as activity after it.
func TestOlderClosedWorkIsNotActiveAgainFromEarlierUsage(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	item := WorkItem{Status: "completed", CreatedAt: now.Add(-20 * 24 * time.Hour), UpdatedAt: now.Add(-5 * 24 * time.Hour)}
	if got := suggestFor(item, now.Add(-10*24*time.Hour), Outcome{}, now); got != nil {
		t.Fatalf("got %+v, want none", got)
	}
	if got := suggestFor(item, now.Add(-24*time.Hour), Outcome{}, now); got == nil || got.Kind != SuggestActiveAgain {
		t.Fatalf("usage after the update: %+v, want active_again", got)
	}
}
