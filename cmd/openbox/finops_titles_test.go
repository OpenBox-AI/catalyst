package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// promptNamedWork opens a ledger in a fresh OpenBox home and names n pieces of
// work from their prompts, the way a failed classification does.
func promptNamedWork(t *testing.T, n int) (*finops.Store, string, uint64) {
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
	for i := range n {
		id := fmt.Sprintf("job-%d", i)
		if err := store.Enqueue(finops.Job{ID: id, Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: fmt.Sprintf("session-%d", i), Project: "project", TurnID: "turn", CorrectionRevision: status.Revision, Context: fmt.Sprintf("please look at issue %d in the billing export", i)}); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishJob(finops.JobResult{JobID: id, Epoch: status.Epoch, State: "failed", Error: "classification_unavailable"}); err != nil {
			t.Fatal(err)
		}
	}
	return store, home, status.Epoch
}

func workTitles(t *testing.T, store *finops.Store) map[string]finops.WorkItem {
	t.Helper()
	items, err := store.Items(finops.Query{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]finops.WorkItem{}
	for _, item := range items.Items {
		out[item.ID] = item.WorkItem
	}
	return out
}

func TestTitlePassNamesTwoItemsPerPassAndThenStops(t *testing.T) {
	store, home, _ := promptNamedWork(t, 3)
	var calls atomic.Int32
	describe := func(_ context.Context, c finops.TitleCandidate) (string, error) {
		calls.Add(1)
		return "Billing export issue " + c.ItemID[len(c.ItemID)-4:], nil
	}
	runFinopsTitlePass(store, home, describe)
	if calls.Load() != finopsTitlesPerPass || !finopsTitleSpawnDue(home) {
		t.Fatalf("first pass made %d calls, spawn due %v", calls.Load(), finopsTitleSpawnDue(home))
	}
	runFinopsTitlePass(store, home, describe)
	for id, item := range workTitles(t, store) {
		if item.TitleSource != "model" {
			t.Fatalf("%s still named %q by %q", id, item.Title, item.TitleSource)
		}
	}
	if calls.Load() != 3 || finopsTitleSpawnDue(home) {
		t.Fatalf("calls %d, spawn due %v", calls.Load(), finopsTitleSpawnDue(home))
	}
	// A pass with nothing to name neither calls the model nor rewrites state.
	path := filepath.Join(home, finopsTitleStateFile)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	runFinopsTitlePass(store, home, describe)
	if calls.Load() != 3 {
		t.Fatalf("idle pass called the model: %d", calls.Load())
	}
	if info, err := os.Stat(path); err == nil && !info.ModTime().Equal(old) {
		t.Fatal("idle pass rewrote the title state")
	}
}

func TestTitlePassBoundsAttemptsWhenTheModelFails(t *testing.T) {
	store, home, _ := promptNamedWork(t, 3)
	var calls atomic.Int32
	failing := func(context.Context, finops.TitleCandidate) (string, error) {
		calls.Add(1)
		return "", &lms.Error{Code: lms.CodeTimeout}
	}
	clock := steppedTitleClock(t)
	runFinopsTitlePass(store, home, failing)
	// A pass that named nothing holds the next back, on the hook path too.
	runFinopsTitlePass(store, home, failing)
	if calls.Load() != finopsTitlesPerPass || finopsTitleSpawnDue(home) {
		t.Fatalf("backoff ignored: %d calls, spawn due %v", calls.Load(), finopsTitleSpawnDue(home))
	}
	for range 10 {
		clock.step()
		runFinopsTitlePass(store, home, failing)
	}
	if got := calls.Load(); got != 3*finopsTitleAttempts {
		t.Fatalf("model called %d times for 3 items, want %d", got, 3*finopsTitleAttempts)
	}
	if finopsTitleSpawnDue(home) {
		t.Fatal("exhausted work keeps spawning a worker")
	}
	// Work the model could not name after its attempts loses its prompt line
	// for the date title.
	for _, item := range workTitles(t, store) {
		if item.TitleSource != "date" || !strings.Contains(item.Title, " work, ") {
			t.Fatalf("exhausted naming left %+v", item)
		}
	}
	// An empty answer is an attempt too.
	store2, home2, _ := promptNamedWork(t, 1)
	calls.Store(0)
	empty := func(context.Context, finops.TitleCandidate) (string, error) { calls.Add(1); return "", nil }
	for range 4 {
		clock.step()
		runFinopsTitlePass(store2, home2, empty)
	}
	if calls.Load() != finopsTitleAttempts {
		t.Fatalf("empty answers called %d times", calls.Load())
	}
}

func TestTitlePassWithoutADefaultModelWritesNothing(t *testing.T) {
	store, home, _ := promptNamedWork(t, 2)
	for range 2 {
		runFinopsTitlePass(store, home, func(context.Context, finops.TitleCandidate) (string, error) {
			return "", errFinopsNoModel
		})
	}
	if _, err := os.Stat(filepath.Join(home, finopsTitleStateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state written with no model to run: %v", err)
	}
	if finopsTitleSpawnDue(home) {
		t.Fatal("no default model keeps spawning a worker")
	}
}

func TestTitlePassNeverOverwritesADeveloperRename(t *testing.T) {
	store, home, epoch := promptNamedWork(t, 1)
	var id string
	for itemID := range workTitles(t, store) {
		id = itemID
	}
	renameDuring := func(_ context.Context, c finops.TitleCandidate) (string, error) {
		status, err := store.Status()
		if err != nil {
			return "", err
		}
		name := "My billing work"
		_, err = store.Mutate(finops.Mutation{OperationID: "rename", Epoch: epoch, ExpectedRevision: status.Revision, Action: "update", WorkItemID: c.ItemID, Title: &name})
		return "Billing export issue", err
	}
	runFinopsTitlePass(store, home, renameDuring)
	if item := workTitles(t, store)[id]; item.Title != "My billing work" || item.Provenance != "developer" {
		t.Fatalf("developer rename lost: %+v", item)
	}
	if finopsTitleSpawnDue(home) {
		t.Fatal("developer-named work kept the pass due")
	}
}

func TestTitlePassWithNoWorkWritesNoState(t *testing.T) {
	store, home, _ := promptNamedWork(t, 0)
	for range 2 {
		runFinopsTitlePass(store, home, func(context.Context, finops.TitleCandidate) (string, error) {
			t.Fatal("model called with no work")
			return "", nil
		})
	}
	if _, err := os.Stat(filepath.Join(home, finopsTitleStateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state written with no work: %v", err)
	}
}

// The inference queue runs one model call at a time, so classifications run
// one after another and each starts only with a whole call's budget left.
func TestClassificationRunsSequentiallyWithAWholeBudgetEach(t *testing.T) {
	// Raised from 2: the dispatch budget is derived from this count, so a
	// third whole call still fits, and classification keeps pace with usage.
	if finopsClassifyPerPass != 3 {
		t.Fatalf("classifications per pass %d", finopsClassifyPerPass)
	}
	if room := finopsDispatchBudget - finopsSettle - finopsCollectAllowance; room < finopsClassifyPerPass*lms.DefaultDeadline {
		t.Fatalf("dispatch budget leaves %v for %d calls of %v", room, finopsClassifyPerPass, lms.DefaultDeadline)
	}
	var running, peak, ran atomic.Int32
	run := func(context.Context, string) {
		if n := running.Add(1); n > peak.Load() {
			peak.Store(n)
		}
		ran.Add(1)
		time.Sleep(5 * time.Millisecond)
		running.Add(-1)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	classifyFinopsSessions(ctx, []string{"a", "b", "c"}, map[string]bool{}, run)
	if ran.Load() != finopsClassifyPerPass || peak.Load() != 1 {
		t.Fatalf("ran %d sessions, %d at once", ran.Load(), peak.Load())
	}
	short, cancelShort := context.WithTimeout(t.Context(), lms.DefaultDeadline-time.Second)
	defer cancelShort()
	ran.Store(0)
	classifyFinopsSessions(short, []string{"a"}, map[string]bool{}, run)
	if ran.Load() != 0 {
		t.Fatal("a classification started without a whole call's budget")
	}
}

func TestFinopsModelRunsAtTheLowestEffort(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "openbox")
	data := filepath.Join(root, "data")
	t.Setenv("OPENBOX_HOME", home)
	t.Setenv("XDG_DATA_HOME", data)
	catalog := filepath.Join(data, "muse", "model-catalog")
	if err := os.MkdirAll(catalog, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catalog, "6d657461__p746268.json"), []byte(`{"schema_version":3,"rows":[{"model_id":"muse-wonder-1.0","visibility":"visible","reasoning_effort_variants":[{"tier":"minimal"},{"tier":"low"},{"tier":"high"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := lms.SaveInference(lms.InferenceConfig{Default: lms.Selection{Provider: lms.Muse, Model: "muse-wonder-1.0", Effort: "high"}}); err != nil {
		t.Fatal(err)
	}
	if got := finopsModel(t.Context()); got != (lms.Selection{Provider: lms.Muse, Model: "muse-wonder-1.0", Effort: "low"}) {
		t.Fatalf("FinOps model %+v", got)
	}
}

func TestDescribeFinopsWorkAsksTheModelWithBoundedText(t *testing.T) {
	var seen lms.Request
	old := finopsClient
	t.Cleanup(func() { finopsClient = old })
	finopsClient = func(lms.Selection) *lms.Client {
		return &lms.Client{Respond: func(_ context.Context, r lms.Request) (lms.Result, error) {
			seen = r
			return lms.Result(`{"title":"Billing export fix"}`), nil
		}}
	}
	model := func() lms.Selection { return lms.Selection{Provider: lms.Claude, Model: "m", Effort: "low"} }
	long := strings.Repeat("fix the billing export ", 1000)
	title, err := describeFinopsWork(nil, model)(t.Context(), finops.TitleCandidate{ItemID: "auto-1", Project: "project", Text: long})
	if err != nil || title != "Billing export fix" {
		t.Fatalf("title %q %v", title, err)
	}
	if seen.Op != lms.OpFinopsTitle || len(seen.Payload) > lms.FinopsTitleInputBytes+64 {
		t.Fatalf("request op %q payload %d bytes", seen.Op, len(seen.Payload))
	}
	missing := func() lms.Selection { return lms.Selection{Reason: lms.MissingDefaultReason} }
	if _, err := describeFinopsWork(nil, missing)(t.Context(), finops.TitleCandidate{ItemID: "auto-1", Project: "project", Text: "x"}); !errors.Is(err, errFinopsNoModel) {
		t.Fatalf("missing model error %v", err)
	}
}

type titleClock struct{ now time.Time }

func (c *titleClock) step() { c.now = c.now.Add(finopsTitleBackoff + time.Minute) }

func steppedTitleClock(t *testing.T) *titleClock {
	t.Helper()
	c := &titleClock{now: time.Now()}
	old := finopsTitleNow
	t.Cleanup(func() { finopsTitleNow = old })
	finopsTitleNow = func() time.Time { return c.now }
	return c
}

func TestTitlePassSpendsNoAttemptOnAQueueExpiry(t *testing.T) {
	store, home, _ := promptNamedWork(t, 1)
	clock := steppedTitleClock(t)
	var calls atomic.Int32
	expired := func(context.Context, finops.TitleCandidate) (string, error) {
		calls.Add(1)
		return "", &lms.Error{Code: lms.CodeQueuePressure}
	}
	for range 5 {
		runFinopsTitlePass(store, home, expired)
		clock.step()
	}
	st, _ := loadFinopsTitleState(home)
	if calls.Load() != 5 || len(st.Attempts) != 0 || !st.More {
		t.Fatalf("queue expiries spent attempts: calls %d state %+v", calls.Load(), st)
	}
	ok := func(context.Context, finops.TitleCandidate) (string, error) { return "Billing export issue", nil }
	runFinopsTitlePass(store, home, ok)
	for _, item := range workTitles(t, store) {
		if item.Title != "Billing export issue" {
			t.Fatalf("work not named after the queue cleared: %+v", item)
		}
	}
}

func TestTitleTextNeedsAKnownToolWithCapture(t *testing.T) {
	t.Setenv("OPENBOX_HOME", t.TempDir())
	if finopsTitleAllowed(finops.TitleCandidate{ItemID: "auto-1", Text: "x"}) {
		t.Fatal("prompt text of an unknown tool would be sent")
	}
	if !finopsTitleAllowed(finops.TitleCandidate{ItemID: "auto-1", Provider: "claude-code", Text: "x"}) {
		t.Fatal("capture is on by default")
	}
}

func TestTitleCallsAreRecordedAsAnalysisUsage(t *testing.T) {
	store, _, epoch := promptNamedWork(t, 1)
	observe := finopsTitleObserver(store, epoch, finops.TitleCandidate{ItemID: "auto-1", Project: "project"})
	at := time.Now().UTC()
	start := lms.InvocationEvent{Phase: "start", AttemptID: "attempt-1", RequestID: "request-1", Provider: lms.Claude, At: at}
	finish := start
	finish.Phase, finish.UsageKnown = "finish", true
	finish.Invocation = lms.Invocation{Usage: []byte(`{"input_tokens":20,"output_tokens":5}`)}
	for _, e := range []lms.InvocationEvent{start, finish} {
		if err := observe(e); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := store.Summary(finops.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Analysis.Units != 1 || summary.Analysis.Tokens.Input == nil || *summary.Analysis.Tokens.Input != 20 {
		t.Fatalf("title call not counted as analysis: %+v", summary.Analysis)
	}
}

func TestAbstainedClassificationTitleFollowsTheShortTitleRules(t *testing.T) {
	long := strings.Repeat("word ", 20)
	for _, tc := range []struct {
		r    lms.FinopsResult
		want string
	}{
		{lms.FinopsResult{Title: long, Type: "feature", Confidence: "high"}, long},
		{lms.FinopsResult{Title: long, Type: "unknown", Confidence: "low"}, ""},
		{lms.FinopsResult{Title: "\"Receipt search.\"", Type: "unknown", Confidence: "low"}, "Receipt search"},
		{lms.FinopsResult{Title: "Receipt search", Type: "bugfix", Confidence: "unknown"}, "Receipt search"},
	} {
		if got := finopsSuggestedTitle(tc.r); got != tc.want {
			t.Errorf("finopsSuggestedTitle(%+v) = %q, want %q", tc.r, got, tc.want)
		}
	}
	if finopsFailureCode(&lms.Error{Code: lms.CodeQueuePressure}) != "queue_expired" || finopsFailureCode(&lms.Error{Code: lms.CodeTimeout}) != "classification_unavailable" {
		t.Fatal("queue expiry not told apart from a failed call")
	}
}

func TestEmptyTitleAnswerReplacesThePromptLineWithTheDate(t *testing.T) {
	store, home, _ := promptNamedWork(t, 1)
	empty := func(context.Context, finops.TitleCandidate) (string, error) { return "", nil }
	runFinopsTitlePass(store, home, empty)
	for _, item := range workTitles(t, store) {
		if item.TitleSource != "date" || !strings.Contains(item.Title, " work, ") {
			t.Fatalf("empty answer left %+v", item)
		}
	}
}

func TestExhaustedWorkIsDatedWithoutAskingAgain(t *testing.T) {
	store, home, _ := promptNamedWork(t, 1)
	var id string
	for itemID := range workTitles(t, store) {
		id = itemID
	}
	// Attempts spent before dating existed.
	raw := fmt.Sprintf(`{"version":%d,"attempts":{%q:%d}}`, finopsTitleStateVersion, id, finopsTitleAttempts)
	if err := os.WriteFile(filepath.Join(home, finopsTitleStateFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	runFinopsTitlePass(store, home, func(context.Context, finops.TitleCandidate) (string, error) {
		t.Fatal("exhausted work asked again")
		return "", nil
	})
	if item := workTitles(t, store)[id]; item.TitleSource != "date" {
		t.Fatalf("exhausted work left %+v", item)
	}
}

func TestDatingNeverOverwritesADeveloperRename(t *testing.T) {
	store, home, epoch := promptNamedWork(t, 1)
	renameDuring := func(_ context.Context, c finops.TitleCandidate) (string, error) {
		status, err := store.Status()
		if err != nil {
			return "", err
		}
		name := "My billing work"
		_, err = store.Mutate(finops.Mutation{OperationID: "rename", Epoch: epoch, ExpectedRevision: status.Revision, Action: "update", WorkItemID: c.ItemID, Title: &name})
		return "", err
	}
	runFinopsTitlePass(store, home, renameDuring)
	for _, item := range workTitles(t, store) {
		if item.Title != "My billing work" {
			t.Fatalf("developer rename lost: %+v", item)
		}
	}
}

func TestCaptureOffDatesPromptWorkWithoutAskingTheModel(t *testing.T) {
	store, home, _ := promptNamedWork(t, 2)
	t.Setenv("OPENBOX_CONTENT_CAPTURE", "0")
	runFinopsTitlePass(store, home, func(context.Context, finops.TitleCandidate) (string, error) {
		t.Fatal("prompt text sent with capture off")
		return "", nil
	})
	titles := map[string]bool{}
	for _, item := range workTitles(t, store) {
		if item.TitleSource != "date" || titles[item.Title] {
			t.Fatalf("capture-off work left %+v", item)
		}
		titles[item.Title] = true
	}
}

func TestAnUninformativeAnswerDatesTheWork(t *testing.T) {
	store, home, _ := promptNamedWork(t, 1)
	runFinopsTitlePass(store, home, func(context.Context, finops.TitleCandidate) (string, error) {
		return "Project work", nil
	})
	for _, item := range workTitles(t, store) {
		if item.TitleSource != "date" || !strings.Contains(item.Title, " work, ") {
			t.Fatalf("uninformative answer left %+v", item)
		}
	}
}
