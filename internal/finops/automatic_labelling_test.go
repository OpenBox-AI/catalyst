package finops

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// groupUnits reads a Summary the way a CLI read returns it, as JSON, and
// counts units per group key.
func groupUnits(t *testing.T, s *Store, by string) map[string]int {
	t.Helper()
	sum, err := s.Summary(Query{GroupBy: by})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Groups []struct {
			Key    string `json:"key"`
			Totals struct {
				Units int `json:"units"`
			} `json:"totals"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, g := range wire.Groups {
		out[g.Key] += g.Totals.Units
	}
	return out
}

func allocationOf(t *testing.T, s *Store, id string) Allocation {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := st.Allocations[canonicalKey(st.Observations[id])]
	if !ok {
		t.Fatalf("no allocation for %s", id)
	}
	return a
}

// writePatch appends a patch built from the current state, as the store on a
// developer's machine already holds it.
func writePatch(t *testing.T, s *Store, fill func(st state, p *patch)) {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	p := newPatch()
	fill(st, &p)
	if _, err := s.append(st.Head, transaction{Kind: "suggestion", Patch: &p}); err != nil {
		t.Fatal(err)
	}
}

func recordIn(t *testing.T, s *Store, epoch uint64, id, session, project string) {
	t.Helper()
	o := observation(epoch, id)
	o.SessionID, o.Project = session, project
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
}

func provisionalItem(id, title, typ string, at time.Time) *WorkItem {
	return &WorkItem{ID: id, Project: "project", Title: title, Type: typ, Status: "in_progress", Provenance: "provisional", CreatedAt: at, UpdatedAt: at, TitleSource: "prompt"}
}

func TestLowConfidenceKeepsTheClassifiersTypeAndActivity(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Type: "bugfix", Activity: "investigate", Confidence: "low"}); err != nil {
		t.Fatal(err)
	}
	a := allocationOf(t, s, "u1")
	item := storedItem(t, s, a.WorkItemID)
	if item.Type != "bugfix" || item.Provenance != "provisional" || a.Activity != "investigate" || a.Provenance != "provisional" {
		t.Fatalf("low confidence dropped the classifier's labels: %+v %+v", item, a)
	}
	// Late usage of the turn follows the binding, labelled the same way.
	turnObservation(t, s, status.Epoch, "u2", "turn")
	if got := allocationOf(t, s, "u2"); got.Activity != "investigate" {
		t.Fatalf("binding activity %+v", got)
	}
	if got := groupUnits(t, s, "activity"); got["investigate"] != 2 || got["unknown"] != 0 {
		t.Fatalf("activity groups %v", got)
	}
	if got := groupUnits(t, s, "work_type"); got["bugfix"] != 2 {
		t.Fatalf("type groups %v", got)
	}
}

func TestUnknownTypeStillAbstainsButKeepsItsActivity(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Type: "unknown", Activity: "review", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.loadState(0)
	if st.Jobs[j.ID].State != "abstained" {
		t.Fatalf("type unknown did not abstain: %s", st.Jobs[j.ID].State)
	}
	a := allocationOf(t, s, "u1")
	// The type comes from the prompt's words ("Add a search box").
	if a.Activity != "review" || storedItem(t, s, a.WorkItemID).Type != "feature" {
		t.Fatalf("abstention %+v type %q", a, storedItem(t, s, a.WorkItemID).Type)
	}
}

func TestFallbackLabelsFromTheCapturedPromptsWords(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := Job{ID: "job", Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "session", Project: "project", TurnID: "turn", CorrectionRevision: status.Revision, Context: "Why does the login crash on save"}
	if err := s.Enqueue(j); err != nil {
		t.Fatal(err)
	}
	later(s, 3*time.Second)
	claimed, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || claimed == nil {
		t.Fatalf("claim %v %v", claimed, err)
	}
	if err := s.FinishJob(JobResult{JobID: claimed.ID, Epoch: claimed.Epoch, State: "failed", Error: "classification_unavailable"}); err != nil {
		t.Fatal(err)
	}
	a := allocationOf(t, s, "u1")
	if a.Activity != "investigate" || a.Provenance != "provisional" || storedItem(t, s, a.WorkItemID).Type != "bugfix" {
		t.Fatalf("prompt words not used: %+v %+v", a, storedItem(t, s, a.WorkItemID))
	}
}

// OD5: work nothing fits stays General, and its usage unknown.
func TestFallbackWithNothingToGoOnStaysGeneral(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := Job{ID: "job", Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "session", Project: "project", TurnID: "turn", CorrectionRevision: status.Revision, Context: "the login page"}
	if err := s.Enqueue(j); err != nil {
		t.Fatal(err)
	}
	later(s, 3*time.Second)
	claimed, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || claimed == nil {
		t.Fatalf("claim %v %v", claimed, err)
	}
	if err := s.FinishJob(JobResult{JobID: claimed.ID, Epoch: claimed.Epoch, State: "abstained", Error: "capture_unavailable"}); err != nil {
		t.Fatal(err)
	}
	a := allocationOf(t, s, "u1")
	if a.Activity != "unknown" || storedItem(t, s, a.WorkItemID).Type != "other" {
		t.Fatalf("guessed a label from nothing: %+v %+v", a, storedItem(t, s, a.WorkItemID))
	}
}

func TestMixedResolvesToTheWorksDominantActivity(t *testing.T) {
	s, status := enabledStore(t)
	first := classify(t, s, status, "s1", "Build desktop app")
	o := observation(status.Epoch, "u2")
	o.SessionID = "s1"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	current, _ := s.Status()
	if err := s.Enqueue(Job{ID: "j2", Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "s1", Project: "project", CorrectionRevision: current.Revision, Context: "prompt", ObservationIDs: []string{"u2"}}); err != nil {
		t.Fatal(err)
	}
	later(s, time.Minute)
	j, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "s1"), status.Epoch)
	if err != nil || j == nil {
		t.Fatalf("claim %v %v", j, err)
	}
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Build desktop app", Type: "feature", Activity: "mixed", Confidence: "high", EvidenceRefs: []string{j.ID}}); err != nil {
		t.Fatal(err)
	}
	a := allocationOf(t, s, "u2")
	if a.WorkItemID != first || a.Activity != "implement" {
		t.Fatalf("mixed allocation %+v, want implement on %s", a, first)
	}
	st, _ := s.loadState(0)
	if st.Suggestions[j.ID].Activity != "mixed" {
		t.Fatal("the suggestion record no longer keeps the model's answer")
	}
}

// The catch-up relabels usage recorded before automatic labelling existed:
// a General fallback item titled "Fix login crash" and its unknown usage.
func TestCatchUpLabelsUsageAlreadyRecorded(t *testing.T) {
	s, status := enabledStore(t)
	for _, id := range []string{"u1", "u2", "mine"} {
		recordIn(t, s, status.Epoch, id, "session", "project")
	}
	id := fallbackID("legacy")
	writePatch(t, s, func(st state, p *patch) {
		p.Items[id] = provisionalItem(id, "Fix login crash", "other", s.now())
		for _, oid := range []string{"u1", "u2"} {
			p.Allocations[canonicalKey(st.Observations[oid])] = &Allocation{ObservationID: oid, WorkItemID: id, Activity: "unknown", Provenance: "provisional"}
		}
		p.Allocations[canonicalKey(st.Observations["mine"])] = &Allocation{ObservationID: "mine", WorkItemID: id, Activity: "unknown", Provenance: "developer"}
	})
	if got := groupUnits(t, s, "activity"); got["unknown"] != 3 {
		t.Fatalf("before %v", got)
	}
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	item := storedItem(t, s, id)
	if item.Type != "bugfix" || item.Provenance != "provisional" || item.TitleSource != "prompt" {
		t.Fatalf("item %+v", item)
	}
	for _, oid := range []string{"u1", "u2"} {
		if a := allocationOf(t, s, oid); a.Activity != "implement" || a.Provenance != "provisional" || a.WorkItemID != id {
			t.Fatalf("%s %+v", oid, a)
		}
	}
	if a := allocationOf(t, s, "mine"); a.Activity != "unknown" || a.Provenance != "developer" {
		t.Fatalf("developer allocation changed: %+v", a)
	}
	if got := groupUnits(t, s, "activity"); got["implement"] != 2 || got["unknown"] != 1 {
		t.Fatalf("activity groups after %v", got)
	}
	if got := groupUnits(t, s, "work_type"); got["bugfix"] != 3 || got["other"] != 0 {
		t.Fatalf("type groups after %v", got)
	}
	// Nothing is left to label, so a second pass writes nothing.
	if n, err := s.AssignUnattributed(status.Epoch); err != nil || n != 0 {
		t.Fatalf("second pass changed %d %v", n, err)
	}
}

func TestCatchUpInheritsTheWorksDominantActivity(t *testing.T) {
	s, status := enabledStore(t)
	for _, id := range []string{"t1", "t2", "u1"} {
		recordIn(t, s, status.Epoch, id, "session", "project")
	}
	id := fallbackID("work")
	turn := bindingKey(status.Epoch, "claude-code", "project", "session", "late-turn")
	writePatch(t, s, func(st state, p *patch) {
		p.Items[id] = provisionalItem(id, "Session work", "other", s.now())
		for oid, activity := range map[string]string{"t1": "test", "t2": "test", "u1": "unknown"} {
			p.Allocations[canonicalKey(st.Observations[oid])] = &Allocation{ObservationID: oid, WorkItemID: id, Activity: activity, Provenance: "provisional"}
		}
		p.Bindings[turn] = &Allocation{WorkItemID: id, Activity: "mixed", Provenance: "provisional"}
	})
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	if a := allocationOf(t, s, "u1"); a.Activity != "test" || a.Provenance != "provisional" {
		t.Fatalf("inherited %+v", a)
	}
	st, _ := s.loadState(0)
	if b := st.Head.Control.Bindings[turn]; b.Activity != "test" || b.Provenance != "provisional" {
		t.Fatalf("binding %+v", b)
	}
}

func TestCatchUpTypesGeneralWorkFromItsSession(t *testing.T) {
	s, status := enabledStore(t)
	recordIn(t, s, status.Epoch, "a", "session", "project")
	recordIn(t, s, status.Epoch, "b", "session", "project")
	typed, general := fallbackID("typed"), fallbackID("general")
	writePatch(t, s, func(st state, p *patch) {
		p.Items[typed] = provisionalItem(typed, "Receipt export", "feature", s.now())
		p.Items[general] = provisionalItem(general, "Session work", "other", s.now())
		p.Allocations[canonicalKey(st.Observations["a"])] = &Allocation{ObservationID: "a", WorkItemID: typed, Activity: "implement", Provenance: "provisional"}
		p.Allocations[canonicalKey(st.Observations["b"])] = &Allocation{ObservationID: "b", WorkItemID: general, Activity: "unknown", Provenance: "provisional"}
	})
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	if got := storedItem(t, s, general); got.Type != "feature" || got.Provenance != "provisional" {
		t.Fatalf("session type not inherited: %+v", got)
	}
}

func TestModelTitleTypesGeneralWork(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	if err := s.Enqueue(Job{ID: "job", Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "session", Project: "project", TurnID: "turn", CorrectionRevision: status.Revision, Context: "the login page"}); err != nil {
		t.Fatal(err)
	}
	later(s, 3*time.Second)
	j, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || j == nil {
		t.Fatalf("claim %v %v", j, err)
	}
	if err := s.FinishJob(JobResult{JobID: j.ID, Epoch: j.Epoch, State: "failed", Error: "classification_unavailable"}); err != nil {
		t.Fatal(err)
	}
	id := unitWork(t, s)["u1"]
	if item := storedItem(t, s, id); item.Type != "other" || item.TitleSource != "prompt" {
		t.Fatalf("fallback %+v", item)
	}
	if ok, err := s.ApplyTitle(status.Epoch, id, "the login page", "Fix the login redirect"); err != nil || !ok {
		t.Fatalf("retitle %v %v", ok, err)
	}
	if item := storedItem(t, s, id); item.Type != "bugfix" || item.TitleSource != "model" || item.Provenance != "provisional" {
		t.Fatalf("retitled %+v", item)
	}
}

func TestMissingTypeReadsAsUnknown(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	old := observation(status.Epoch, "old")
	old.SourceTime = retentionNow.AddDate(0, 0, -10)
	if err := recordAt(s, old); err != nil {
		t.Fatal(err)
	}
	fresh := observation(status.Epoch, "fresh")
	fresh.SourceTime = retentionNow.Add(-time.Hour)
	if err := recordAt(s, fresh); err != nil {
		t.Fatal(err)
	}
	id := fallbackID("untyped")
	writePatch(t, s, func(st state, p *patch) {
		item := provisionalItem(id, "Expired work item", "", retentionNow)
		item.Provenance = "developer"
		p.Items[id] = item
		for _, oid := range []string{"old", "fresh"} {
			p.Allocations[canonicalKey(st.Observations[oid])] = &Allocation{ObservationID: oid, WorkItemID: id, Activity: "unknown", Provenance: "developer"}
		}
	})
	if got := groupUnits(t, s, "work_type"); got["unknown"] != 2 || got[""] != 0 {
		t.Fatalf("type groups %v", got)
	}
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	st, _ := s.loadState(0)
	if len(st.Aggregates) == 0 {
		t.Fatal("nothing folded")
	}
	for _, a := range st.Aggregates {
		if a.WorkType != "unknown" {
			t.Fatalf("folded type %q", a.WorkType)
		}
	}
}

// Unlabelled usage keeps the aggregate key it always had, so it still folds
// into an aggregate written before activity was kept; labelled usage gets
// its own aggregate.
func TestUnlabelledFoldKeepsItsAggregateKey(t *testing.T) {
	o := observation(1, "x")
	unit := func(activity string) ReceiptUnit {
		return ReceiptUnit{Observation: o, Allocation: &Allocation{ObservationID: "x", WorkItemID: "w", Activity: activity, Provenance: "provisional"}, Accounting: "counted"}
	}
	aggs := map[string]aggregate{}
	for _, activity := range []string{"unknown", "mixed", "implement"} {
		if err := foldUnit(aggs, unit(activity), "feature", "", time.UTC, nil); err != nil {
			t.Fatal(err)
		}
	}
	day := o.SourceTime.UTC().Format("2006-01-02")
	legacy := digest([]byte(strings.Join([]string{day, o.Project, o.Provider, o.Model, o.Purpose, "feature", "w", "counted", ""}, "\x00")))
	if a, ok := aggs[legacy]; !ok || a.Units != 2 || a.Activity != "" {
		t.Fatalf("unlabelled usage left its key: %+v", aggs)
	}
	if len(aggs) != 2 {
		t.Fatalf("aggregates %+v", aggs)
	}
	for key, a := range aggs {
		if key != legacy && (a.Activity != "implement" || a.Units != 1) {
			t.Fatalf("labelled aggregate %+v", a)
		}
	}
	raw, _ := json.Marshal(aggs[legacy])
	if strings.Contains(string(raw), `"activity"`) {
		t.Fatalf("an unlabelled aggregate writes an activity: %s", raw)
	}
}

func TestCatchUpAdoptsUnknownProjectUsageOfItsSession(t *testing.T) {
	s, status := enabledStore(t)
	recordIn(t, s, status.Epoch, "known", "session", "project")
	recordIn(t, s, status.Epoch, "loose", "session", "unknown")
	// A session with two known projects cannot say which one loose usage is.
	recordIn(t, s, status.Epoch, "p1", "split", "project-one")
	recordIn(t, s, status.Epoch, "p2", "split", "project-two")
	recordIn(t, s, status.Epoch, "unsure", "split", "unknown")
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	work := unitWork(t, s)
	if work["loose"] == "" || work["loose"] != work["known"] {
		t.Fatalf("unknown-project usage not adopted: %v", work)
	}
	if work["unsure"] != "" {
		t.Fatalf("usage of an ambiguous session adopted: %v", work)
	}
	st, _ := s.loadState(0)
	if st.Observations["loose"].Project != "unknown" {
		t.Fatal("adoption rewrote the observation's project")
	}
	if a := allocationOf(t, s, "loose"); a.Provenance != "provisional" {
		t.Fatalf("adopted %+v", a)
	}
}

func TestCatchUpFinishesDeadEndJobs(t *testing.T) {
	s, status := enabledStore(t)
	enqueue := func(id, session, turn string) {
		t.Helper()
		current, _ := s.Status()
		if err := s.Enqueue(Job{ID: id, Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: session, Project: "project", TurnID: turn, CorrectionRevision: current.Revision, Context: "Add a search box"}); err != nil {
			t.Fatal(err)
		}
	}
	spend := func(session, id string) {
		t.Helper()
		later(s, 3*time.Second)
		j, err := s.ClaimJob(DispatchKey("", "claude-code", "project", session), status.Epoch)
		if err != nil || j == nil || j.ID != id {
			t.Fatalf("claim %v %v", j, err)
		}
		for _, attempt := range []string{id + "-1", id + "-2"} {
			if _, err := s.RegisterAttempt(id, status.Epoch, attempt); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Never dispatched: its session stayed blocked for good.
	enqueue("forgotten", "s1", "turn-forgotten")
	turnObservation(t, s, status.Epoch, "u-forgotten", "turn-forgotten")
	// Its worker died after spending both attempts.
	enqueue("orphaned", "s2", "")
	spend("s2", "orphaned")
	later(s, jobDeadline)
	// Still live: queued now, and claimed for its second attempt just now.
	enqueue("fresh", "s3", "")
	enqueue("inflight", "s4", "")
	spend("s4", "inflight")
	before, _ := s.Status()
	if before.PendingJobs != 4 {
		t.Fatalf("pending before %d", before.PendingJobs)
	}
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	st, _ := s.loadState(0)
	for id, want := range map[string]string{"forgotten": "abstained/queue_expired", "orphaned": "failed/classification_unavailable", "fresh": "pending/", "inflight": "running/"} {
		if got := st.Jobs[id].State + "/" + st.Jobs[id].LastError; got != want {
			t.Errorf("%s %s, want %s", id, got, want)
		}
	}
	after, _ := s.Status()
	// Recounted as maintenance counts: unfinished jobs with an attempt left.
	if after.PendingJobs != 1 {
		t.Fatalf("pending after %d", after.PendingJobs)
	}
	if unitWork(t, s)["u-forgotten"] == "" {
		t.Fatal("the forgotten job's usage stayed unassigned")
	}
	sum, err := s.Summary(Query{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sum.Coverage)
	if !strings.Contains(string(raw), `"queue_expired":1`) || !strings.Contains(string(raw), `"classification_unavailable":1`) {
		t.Fatalf("coverage %s", raw)
	}
	// Finished jobs stay finished: a second pass finds none.
	if n, err := s.AssignUnattributed(status.Epoch); err != nil || n != 0 {
		t.Fatalf("second pass changed %d %v", n, err)
	}
}

func TestFitPatchHalvesAnOversizedBatch(t *testing.T) {
	// A fixed part (the work item) plus a part that grows with the budget.
	fixed := strings.Repeat("x", 20<<10)
	var budgets []int
	build := func(budget int) (patch, int) {
		budgets = append(budgets, budget)
		p := newPatch()
		p.Items["big"] = &WorkItem{ID: "big", Title: fixed}
		n := 0
		for used := 0; used+200 <= budget; used += 200 {
			p.Allocations[strings.Repeat("k", 8)+string(rune('a'+n%26))+strings.Repeat("0", n/26)] = &Allocation{WorkItemID: strings.Repeat("w", 120)}
			n++
		}
		return p, n
	}
	p, n, ok := fitPatch(build)
	if !ok || n == 0 || len(budgets) < 2 || budgets[1] != assignBudget/2 {
		t.Fatalf("ok=%v n=%d budgets=%v", ok, n, budgets)
	}
	if raw, _ := json.Marshal(p); len(raw) > MaxRecordBytes/2 {
		t.Fatalf("patch of %d bytes", len(raw))
	}
	if _, _, ok := fitPatch(func(int) (patch, int) {
		p := newPatch()
		p.Items["huge"] = &WorkItem{ID: "huge", Title: strings.Repeat("x", MaxRecordBytes)}
		return p, 1
	}); ok {
		t.Fatal("a patch that never fits reported success")
	}
}

// Developer unassign and developer create without a type stay as chosen.
func TestAutomaticLabellingLeavesDeveloperChoices(t *testing.T) {
	s, status := enabledStore(t)
	recordIn(t, s, status.Epoch, "made", "session", "project")
	recordIn(t, s, status.Epoch, "dropped", "other", "project")
	created, err := s.Mutate(Mutation{OperationID: "create", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Fix login crash"), ObservationIDs: []string{"made"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mutate(Mutation{OperationID: "drop", Epoch: status.Epoch, ExpectedRevision: created.Revision, Action: "unassign", ObservationIDs: []string{"dropped"}}); err != nil {
		t.Fatal(err)
	}
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	if item := storedItem(t, s, created.WorkItemID); item.Type != "unknown" || item.Provenance != "developer" {
		t.Fatalf("developer work retyped: %+v", item)
	}
	if a := allocationOf(t, s, "made"); a.Activity != "unknown" || a.Provenance != "developer" {
		t.Fatalf("developer allocation relabelled: %+v", a)
	}
	if a := allocationOf(t, s, "dropped"); a.WorkItemID != "" || a.Activity != "unknown" {
		t.Fatalf("developer unassign undone: %+v", a)
	}
}
