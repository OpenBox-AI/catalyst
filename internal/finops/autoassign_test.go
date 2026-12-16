package finops

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func unitWork(t *testing.T, s *Store) map[string]string {
	t.Helper()
	r, err := s.Receipt(Query{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, u := range r.Units {
		if u.Allocation == nil {
			out[u.ID] = ""
			continue
		}
		out[u.ID] = u.Allocation.WorkItemID
	}
	return out
}

func turnObservation(t *testing.T, s *Store, epoch uint64, id, turn string) {
	t.Helper()
	o := observation(epoch, id)
	o.TurnID = turn
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
}

func itemTitle(t *testing.T, s *Store, id string) string {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	return st.Items[id].Title
}

func TestLowConfidenceNamesNewWorkFromThePrompt(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	// A low-confidence answer with no title falls back to the prompt.
	err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Type: "feature", Activity: "implement", Confidence: "low"})
	if err != nil {
		t.Fatal(err)
	}
	id := unitWork(t, s)["u1"]
	if id == "" {
		t.Fatal("low-confidence prompt left unassigned")
	}
	if got := itemTitle(t, s, id); got != "Add a search box" {
		t.Fatalf("fallback title %q", got)
	}
	// Usage that arrives after the decision follows the bound turn.
	turnObservation(t, s, status.Epoch, "u2", "turn")
	if unitWork(t, s)["u2"] != id {
		t.Fatal("late usage of the turn did not follow")
	}
}

func TestLowConfidenceJoinsTheSessionsCurrentWork(t *testing.T) {
	s, status := enabledStore(t)
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Search", Type: "feature", Activity: "implement", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	next := Job{ID: "job2", Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "session", Project: "project", TurnID: "turn2", CorrectionRevision: status.Revision, Context: "and make it faster"}
	if err := s.Enqueue(next); err != nil {
		t.Fatal(err)
	}
	now := s.now().Add(3 * time.Second)
	s.now = func() time.Time { return now }
	claimed, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || claimed == nil {
		t.Fatalf("claim %v %v", claimed, err)
	}
	turnObservation(t, s, status.Epoch, "u2", "turn2")
	if err := s.ApplySuggestion(SuggestionResult{JobID: claimed.ID, Epoch: claimed.Epoch, InputRevision: claimed.InputRevision, CorrectionRevision: claimed.CorrectionRevision, Status: "abstained", Confidence: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if got := itemTitle(t, s, unitWork(t, s)["u2"]); got != "Search" {
		t.Fatalf("abstained prompt joined %q, want the current work", got)
	}
}

func TestFailedClassificationAssignsNowAndARetryRenamesIt(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	if err := s.FinishJob(JobResult{JobID: j.ID, Epoch: j.Epoch, State: "failed", Error: "classification_unavailable"}); err != nil {
		t.Fatal(err)
	}
	id := unitWork(t, s)["u1"]
	if id == "" || itemTitle(t, s, id) != "Add a search box" {
		t.Fatalf("failed classification left usage on %q", id)
	}
	now := s.now().Add(2 * time.Minute)
	s.now = func() time.Time { return now }
	retry, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || retry == nil {
		t.Fatalf("retry %v %v", retry, err)
	}
	if err := s.ApplySuggestion(SuggestionResult{JobID: retry.ID, Epoch: retry.Epoch, InputRevision: retry.InputRevision, CorrectionRevision: retry.CorrectionRevision, Title: "Search", Type: "feature", Activity: "implement", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	items, err := s.Items(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if items.Total != 1 || items.Items[0].Title != "Search" || unitWork(t, s)["u1"] != items.Items[0].ID {
		t.Fatalf("retry did not replace the fallback: %+v", items.Items)
	}
}

func TestSupersededPromptsAreAssignedWithTheLatestResult(t *testing.T) {
	s, status := enabledStore(t)
	for i, turn := range []string{"t1", "t2"} {
		if err := s.Enqueue(Job{ID: "j" + turn, Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "session", Project: "project", TurnID: turn, CorrectionRevision: status.Revision, Context: "prompt"}); err != nil {
			t.Fatal(err)
		}
		turnObservation(t, s, status.Epoch, "u"+string(rune('1'+i)), turn)
	}
	now := s.now().Add(3 * time.Second)
	s.now = func() time.Time { return now }
	j, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || j == nil || j.TurnID != "t2" {
		t.Fatalf("claim %+v %v", j, err)
	}
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Search", Type: "feature", Activity: "implement", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	// The earlier prompt's job was superseded; the catch-up pass assigns it
	// once it settles, to the work the session is now doing.
	later := now.Add(time.Hour)
	s.now = func() time.Time { return later }
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	work := unitWork(t, s)
	if work["u1"] == "" || work["u1"] != work["u2"] {
		t.Fatalf("superseded prompt not assigned: %v", work)
	}
}

func TestCatchUpAssignsSettledUsageAndLeavesDeveloperChoices(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "free", "a")
	turnObservation(t, s, status.Epoch, "mine", "b")
	if _, err := s.Mutate(Mutation{OperationID: "dev", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Developer work"), ObservationIDs: []string{"mine"}}); err != nil {
		t.Fatal(err)
	}
	before := unitWork(t, s)["mine"]
	now := s.now().Add(time.Hour)
	s.now = func() time.Time { return now }
	n, err := s.AssignUnattributed(status.Epoch)
	if err != nil || n != 1 {
		t.Fatalf("assigned %d %v", n, err)
	}
	work := unitWork(t, s)
	if work["mine"] != before {
		t.Fatal("developer allocation replaced")
	}
	if work["free"] == "" {
		t.Fatal("settled usage left unassigned")
	}
	if n, err = s.AssignUnattributed(status.Epoch); err != nil || n != 0 {
		t.Fatalf("second pass changed %d %v", n, err)
	}
}

func TestCatchUpNamesASessionWithNoWorkAndSkipsFreshUsage(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "old", "a")
	fresh := observation(status.Epoch, "fresh")
	fresh.SourceTime = s.now().Add(59 * time.Minute)
	if err := s.Record(fresh); err != nil {
		t.Fatal(err)
	}
	// OD4: the settle window now applies only to a session with no work and
	// no job, so fresh usage of another, workless session still waits.
	alone := observation(status.Epoch, "alone")
	alone.SessionID, alone.SourceTime = "workless", s.now().Add(59*time.Minute)
	if err := s.Record(alone); err != nil {
		t.Fatal(err)
	}
	now := s.now().Add(time.Hour)
	s.now = func() time.Time { return now }
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	work := unitWork(t, s)
	if work["alone"] != "" {
		t.Fatal("unsettled usage of a workless session assigned before its prompt could be classified")
	}
	// OD4: once the session has work, its fresh usage joins it without waiting.
	if work["fresh"] == "" || work["fresh"] != work["old"] {
		t.Fatalf("fresh usage of a session with work waited: %v", work)
	}
	want := "Coding work, " + observation(0, "").SourceTime.Local().Format("Jan 2, 3:04 PM")
	if got := itemTitle(t, s, work["old"]); got != want {
		t.Fatalf("title %q, want %q", got, want)
	}
}

func TestIdenticalAutomaticTitlesFoldIntoTheOldest(t *testing.T) {
	s, status := enabledStore(t)
	for i, session := range []string{"s1", "s2"} {
		o := observation(status.Epoch, "u"+session)
		o.SessionID = session
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
		if err := s.Enqueue(Job{ID: "j" + session, Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: session, Project: "project", CorrectionRevision: status.Revision, Context: "Build the app", ObservationIDs: []string{"u" + session}}); err != nil {
			t.Fatal(err)
		}
		now := s.now().Add(time.Duration(i+1) * time.Minute)
		s.now = func() time.Time { return now }
		j, err := s.ClaimJob(DispatchKey("", "claude-code", "project", session), status.Epoch)
		if err != nil || j == nil {
			t.Fatalf("claim %v %v", j, err)
		}
		if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: []string{"Build desktop app", "build desktop app."}[i], Type: "feature", Activity: "implement", Confidence: "high", EvidenceRefs: []string{j.ID}}); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.Items(Query{})
	if err != nil {
		t.Fatal(err)
	}
	work := unitWork(t, s)
	if items.Total != 1 || work["us1"] != work["us2"] {
		t.Fatalf("same work split: %d items, %v", items.Total, work)
	}
}

const testRef = "sref1_0000000000000000000000000000000000000000000000000000000000000001"

func refObservation(t *testing.T, s *Store, epoch uint64, id string, at time.Time) {
	t.Helper()
	o := observation(epoch, id)
	o.SessionRef = testRef
	o.SourceTime = at
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
}

func later(s *Store, d time.Duration) {
	now := s.now().Add(d)
	s.now = func() time.Time { return now }
}

func TestCatchUpRespectsAnUnbindAndNeverOverwritesNamedWork(t *testing.T) {
	s, status := enabledStore(t)
	refObservation(t, s, status.Epoch, "a", s.now())
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	first := unitWork(t, s)["a"]
	current, _ := s.Status()
	if _, err := s.Mutate(Mutation{OperationID: "rename", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "update", WorkItemID: first, Title: title("My named work")}); err != nil {
		t.Fatal(err)
	}
	current, _ = s.Status()
	if _, err := s.Mutate(Mutation{OperationID: "unbind", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "unbind", WorkItemID: first, SessionRef: testRef, Provider: "claude-code", Project: "project"}); err != nil {
		t.Fatal(err)
	}
	refObservation(t, s, status.Epoch, "b", s.now())
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	named := st.Items[first]
	if named.Title != "My named work" {
		t.Fatalf("named work overwritten: %+v", named)
	}
	if _, member := named.Memberships[testRef]; member {
		t.Fatal("unbound session was bound again")
	}
	if b := unitWork(t, s)["b"]; b == "" || b == first {
		t.Fatalf("new usage went to %q", b)
	}
}

// classify gives a session's one observation work with a model title.
func classify(t *testing.T, s *Store, status Status, session, workTitle string) string {
	t.Helper()
	o := observation(status.Epoch, "u"+session)
	o.SessionID = session
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	current, _ := s.Status()
	if err := s.Enqueue(Job{ID: "j" + session, Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: session, Project: "project", CorrectionRevision: current.Revision, Context: "prompt", ObservationIDs: []string{o.ID}}); err != nil {
		t.Fatal(err)
	}
	later(s, time.Minute)
	j, err := s.ClaimJob(DispatchKey("", "claude-code", "project", session), status.Epoch)
	if err != nil || j == nil {
		t.Fatalf("claim %v %v", j, err)
	}
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: workTitle, Type: "feature", Activity: "implement", Confidence: "high", EvidenceRefs: []string{j.ID}}); err != nil {
		t.Fatal(err)
	}
	return unitWork(t, s)[o.ID]
}

func TestFoldedWorkKeepsEveryUnitCounted(t *testing.T) {
	s, status := enabledStore(t)
	older := classify(t, s, status, "s1", "Build desktop app")
	newer := classify(t, s, status, "s2", "Package the installer")
	// Duplicates recorded before titles were joined on arrival: retitle the
	// newer work to match, as the store on a developer's machine already has.
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	dup := cloneWorkItem(st.Items[newer])
	dup.Title = "build desktop app."
	p := newPatch()
	p.Items[newer] = &dup
	if _, err = s.append(st.Head, transaction{Kind: "suggestion", Patch: &p}); err != nil {
		t.Fatal(err)
	}
	// A developer assigns more usage onto the newer duplicate.
	extra := observation(status.Epoch, "extra")
	extra.SessionID = "s2"
	if err := s.Record(extra); err != nil {
		t.Fatal(err)
	}
	current, _ := s.Status()
	if _, err := s.Mutate(Mutation{OperationID: "assign", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "assign", WorkItemID: newer, ObservationIDs: []string{"extra"}}); err != nil {
		t.Fatal(err)
	}
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	items, err := s.Items(Query{})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := s.Summary(Query{})
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, i := range items.Items {
		total += *i.Totals.Tokens.Total
	}
	if items.Total != 1 || items.Items[0].ID != older || total != *sum.Coding.Tokens.Total || sum.Unassigned.Units != 0 {
		t.Fatalf("fold lost usage: %d items, item tokens %d, coding %d", items.Total, total, *sum.Coding.Tokens.Total)
	}
	for id, work := range unitWork(t, s) {
		if work != older {
			t.Fatalf("%s reported under %q, want the survivor", id, work)
		}
	}
}

func TestFallbackWorkIsNeverJoinedAcrossSessions(t *testing.T) {
	s, status := enabledStore(t)
	for _, session := range []string{"s1", "s2"} {
		o := observation(status.Epoch, "u"+session)
		o.SessionID = session
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	if work := unitWork(t, s); work["us1"] == work["us2"] {
		t.Fatal("two sessions with the same date title share work")
	}
}

// hex64 is a real-length identifier: projects, session refs and observation
// IDs are all 64-hex digests, which is what makes record size matter.
func hex64(seed string) string { return digest([]byte(seed)) }

func TestCatchUpClearsRealSizedBacklogsInSmallTransactions(t *testing.T) {
	s, status := enabledStore(t)
	project := "git:" + hex64("project")
	for sess := 0; sess < 3; sess++ {
		ref := "sref1_" + hex64(fmt.Sprint("session", sess))
		for i := 0; i < 100; i++ {
			o := observation(status.Epoch, hex64(fmt.Sprint(sess, "/", i)))
			o.Project, o.SessionRef, o.SessionID = project, ref, "4f1c2a8e-7d3b-4c5a-9e6f-"+hex64(fmt.Sprint(sess))[:12]
			o.TurnID = "8b3e9d1c-2f4a-4b6e-8c7d-" + hex64(fmt.Sprint(sess, "turn", i))[:12]
			if err := s.Record(o); err != nil {
				t.Fatal(err)
			}
		}
	}
	later(s, time.Hour)
	for pass := 0; pass < 10; pass++ {
		n, err := s.AssignUnattributed(status.Epoch)
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if n == 0 {
			break
		}
	}
	for id, item := range unitWork(t, s) {
		if item == "" {
			t.Fatalf("%s left unassigned", id)
		}
	}
	items, err := s.Items(Query{})
	if err != nil || items.Total != 3 {
		t.Fatalf("want one work item per session, got %d %v", items.Total, err)
	}
	for _, size := range journalRecordSizes(t, s) {
		if size > MaxRecordBytes/2 {
			t.Fatalf("a record of %d bytes", size)
		}
	}
}

func journalRecordSizes(t *testing.T, s *Store) []int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		out = append(out, len(line))
	}
	return out
}

func TestFallbackRecordsDoNotGrowWithTheNumberOfPrompts(t *testing.T) {
	s, status := enabledStore(t)
	sizes := []int{}
	for i := 0; i < 40; i++ {
		turn := fmt.Sprint("prompt-", i)
		if err := s.Enqueue(Job{ID: "job-" + turn, Epoch: status.Epoch, Provider: "claude-code", SessionRef: testRef, SessionID: "session", Project: "project", TurnID: turn, CorrectionRevision: status.Revision}); err != nil {
			t.Fatalf("prompt %d: %v", i, err)
		}
		later(s, 3*time.Second)
		j, err := s.ClaimJob(DispatchKey(testRef, "claude-code", "project", "session"), status.Epoch)
		if err != nil || j == nil {
			t.Fatalf("prompt %d claim %v %v", i, j, err)
		}
		if err := s.FinishJob(JobResult{JobID: j.ID, Epoch: j.Epoch, State: "abstained", Error: "capture_unavailable"}); err != nil {
			t.Fatalf("prompt %d: %v", i, err)
		}
		all := journalRecordSizes(t, s)
		sizes = append(sizes, all[len(all)-1])
	}
	// Every prompt binds one more turn; none of that may ride in later records.
	if growth := sizes[len(sizes)-1] - sizes[1]; growth > 64 {
		t.Fatalf("fallback record grew by %d bytes over %d prompts: %v", growth, len(sizes), sizes)
	}
	if st, _ := s.loadState(0); len(st.Head.Control.Bindings) != 40 {
		t.Fatalf("turn bindings %d, want 40", len(st.Head.Control.Bindings))
	}
}

func TestFallbackTitle(t *testing.T) {
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	cases := map[string]string{
		"Fix the login bug\nand also the logout": "Fix the login bug",
		"   ":                                    "Coding work, Nov 17, 9:00 AM",
		strings.Repeat("word ", 30):              strings.TrimSpace(strings.Repeat("word ", 16)) + "…",
	}
	for in, want := range cases {
		if got := fallbackTitle(in, "", at); got != want {
			t.Errorf("fallbackTitle(%q) = %q, want %q", in, got, want)
		}
	}
	if got := fallbackTitle("", "openbox-shift-left", at); got != "openbox-shift-left work, Nov 17, 9:00 AM" {
		t.Errorf("project title %q", got)
	}
}
