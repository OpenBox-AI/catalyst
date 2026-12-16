package finops

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestScopedMutationRejectsOtherSessionState(t *testing.T) {
	s, status := enabledStore(t)
	firstRef, secondRef := sessionToken("c"), sessionToken("d")
	for id, ref := range map[string]string{"first-observation": firstRef, "second-observation": secondRef} {
		o := observation(status.Epoch, id)
		o.SessionRef = ref
		o.SessionID = "shared-native-session"
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.Mutate(Mutation{OperationID: "create-first", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Provider: "claude-code", SessionRef: firstRef, Title: title("First scope"), ObservationIDs: []string{"first-observation"}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Mutate(Mutation{OperationID: "create-second", Epoch: status.Epoch, ExpectedRevision: first.Revision, Action: "create", Project: "project", Provider: "claude-code", SessionRef: secondRef, Title: title("Second scope"), ObservationIDs: []string{"second-observation"}})
	if err != nil {
		t.Fatal(err)
	}

	otherScope := Mutation{Epoch: status.Epoch, ExpectedRevision: second.Revision, Project: "project", Provider: "claude-code", SessionRef: secondRef}
	tests := []struct {
		name string
		req  Mutation
	}{
		{"selected observation", Mutation{OperationID: "cross-scope-observation", Action: "assign", WorkItemID: second.WorkItemID, ObservationIDs: []string{"first-observation"}}},
		{"source item", Mutation{OperationID: "cross-scope-item", Action: "update", WorkItemID: first.WorkItemID, Title: title("Wrong scope edit")}},
		{"undo", Mutation{OperationID: "cross-scope-undo", Action: "undo", UndoOperationID: "create-first"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			req.Epoch = otherScope.Epoch
			req.ExpectedRevision = otherScope.ExpectedRevision
			req.Project = otherScope.Project
			req.Provider = otherScope.Provider
			req.SessionRef = otherScope.SessionRef
			if _, err := s.Mutate(req); !errors.Is(err, ErrInvalid) {
				t.Fatalf("other-session mutation error = %v, want %v", err, ErrInvalid)
			}
		})
	}

	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if current.Revision != second.Revision {
		t.Fatalf("rejected mutations changed revision: got %d want %d", current.Revision, second.Revision)
	}
	for _, check := range []struct {
		ref, item string
	}{{firstRef, first.WorkItemID}, {secondRef, second.WorkItemID}} {
		receipt, err := s.Receipt(Query{SessionRef: check.ref, WorkItemID: check.item})
		if err != nil || receipt.Total != 1 || receipt.Units[0].Allocation == nil || receipt.Units[0].Allocation.WorkItemID != check.item {
			t.Fatalf("scope state changed: receipt=%+v err=%v", receipt, err)
		}
	}
}

func TestUnbindUndoRestoresLateObservationAndCurrentSuggestionItem(t *testing.T) {
	s, status := enabledStore(t)
	ref := sessionToken("e")
	job := Job{ID: "initial-suggestion", Epoch: status.Epoch, Provider: "claude-code", SessionRef: ref, SessionID: "shared-native-session", Project: "project", TurnID: "initial-turn", CorrectionRevision: status.Revision}
	if err := s.Enqueue(job); err != nil {
		t.Fatal(err)
	}
	now := s.now().Add(3 * time.Second)
	s.now = func() time.Time { return now }
	claimed, err := s.ClaimJob(DispatchKey(ref, job.Provider, job.Project, job.SessionID), status.Epoch)
	if err != nil || claimed == nil {
		t.Fatalf("claim initial suggestion: job=%+v err=%v", claimed, err)
	}
	result := SuggestionResult{JobID: claimed.ID, Epoch: claimed.Epoch, InputRevision: claimed.InputRevision, CorrectionRevision: claimed.CorrectionRevision, Title: "Initial task", Type: "feature", Activity: "implement", Confidence: "high"}
	if err = s.ApplySuggestion(result); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Receipt(Query{SessionRef: ref})
	if err != nil || len(receipt.Suggestions) != 1 {
		t.Fatalf("initial suggestion receipt=%+v err=%v", receipt, err)
	}
	itemID := receipt.Suggestions[0].WorkItemID
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	unbound, err := s.Mutate(Mutation{OperationID: "unbind-suggestion", Epoch: status.Epoch, ExpectedRevision: current.Revision, Action: "unbind", WorkItemID: itemID, Project: "project", Provider: "claude-code", SessionRef: ref})
	if err != nil {
		t.Fatal(err)
	}
	undone, err := s.Mutate(Mutation{OperationID: "undo-unbind-suggestion", Epoch: status.Epoch, ExpectedRevision: unbound.Revision, Action: "undo", Project: "project", Provider: "claude-code", SessionRef: ref, UndoOperationID: "unbind-suggestion"})
	if err != nil {
		t.Fatal(err)
	}

	late := observation(status.Epoch, "late-observation")
	late.SessionRef = ref
	late.SessionID = job.SessionID
	late.TurnID = job.TurnID
	if err = s.Record(late); err != nil {
		t.Fatal(err)
	}
	receipt, err = s.Receipt(Query{SessionRef: ref, WorkItemID: itemID})
	if err != nil || receipt.Total != 1 || receipt.Units[0].Allocation == nil || receipt.Units[0].Allocation.WorkItemID != itemID {
		t.Fatalf("late observation did not recover binding: receipt=%+v err=%v", receipt, err)
	}

	later := Job{ID: "later-suggestion", Epoch: status.Epoch, Provider: job.Provider, SessionRef: ref, SessionID: job.SessionID, Project: job.Project, TurnID: "later-turn", CorrectionRevision: undone.Revision}
	if err = s.Enqueue(later); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Second)
	s.now = func() time.Time { return now }
	claimed, err = s.ClaimJob(DispatchKey(ref, later.Provider, later.Project, later.SessionID), status.Epoch)
	if err != nil || claimed == nil {
		t.Fatalf("claim later suggestion: job=%+v err=%v", claimed, err)
	}
	if claimed.CurrentItemID != itemID || claimed.CurrentTitle != "Initial task" {
		t.Fatalf("current item not restored: got %q %q want %q %q", claimed.CurrentItemID, claimed.CurrentTitle, itemID, "Initial task")
	}
}

func TestItemCountsCanonicalMembershipAndLegacyMeasurements(t *testing.T) {
	s, status := enabledStore(t)
	ref := sessionToken("f")
	canonical := observation(status.Epoch, "canonical-measurement")
	canonical.SessionRef = ref
	canonical.SessionID = "reused-native-session"
	if err := s.Record(canonical); err != nil {
		t.Fatal(err)
	}
	legacy := observation(status.Epoch, "legacy-measurement")
	legacy.Provider = "codex"
	legacy.SessionID = "reused-native-session"
	if err := s.Record(legacy); err != nil {
		t.Fatal(err)
	}
	created, err := s.Mutate(Mutation{OperationID: "mixed-session-item", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Mixed session item"), ObservationIDs: []string{canonical.ID, legacy.ID}})
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.Items(Query{WorkItemID: created.WorkItemID})
	if err != nil || items.Total != 1 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	item := items.Items[0]
	if item.Sessions != 2 || !reflect.DeepEqual(item.Providers, []string{"claude-code", "codex"}) {
		t.Fatalf("mixed contribution metadata: sessions=%d providers=%v", item.Sessions, item.Providers)
	}
}

func TestScopedZeroUnitLastActivityUsesMembershipTime(t *testing.T) {
	s, status := enabledStore(t)
	firstRef, secondRef := sessionToken("1"), sessionToken("2")
	firstActivity := s.now()
	created, err := s.Mutate(Mutation{OperationID: "zero-unit-first", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Provider: "claude-code", SessionRef: firstRef, Title: title("Zero unit item")})
	if err != nil {
		t.Fatal(err)
	}
	secondActivity := firstActivity.Add(4 * time.Hour)
	s.now = func() time.Time { return secondActivity }
	_, err = s.Mutate(Mutation{OperationID: "zero-unit-second", Epoch: status.Epoch, ExpectedRevision: created.Revision, Action: "bind", WorkItemID: created.WorkItemID, Project: "project", Provider: "codex", SessionRef: secondRef})
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.Items(Query{SessionRef: firstRef})
	if err != nil || items.Total != 1 || items.Items[0].LastActivity == nil {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	if !items.Items[0].LastActivity.Equal(firstActivity) {
		t.Fatalf("last activity = %v, want first membership time %v (other scope updated at %v)", items.Items[0].LastActivity, firstActivity, secondActivity)
	}
}

func TestMaintenanceExpiresMembershipsIndividuallyAcrossRebuild(t *testing.T) {
	s, status := enabledStore(t)
	retentionDays := s.retentionDays
	var err error
	maintenanceTime := s.now()
	oldTime := maintenanceTime.AddDate(0, 0, -retentionDays-1)
	s.now = func() time.Time { return oldTime }
	expiredRef, mixedOldRef, recentRef := sessionToken("3"), sessionToken("4"), sessionToken("5")
	expired, err := s.Mutate(Mutation{OperationID: "expired-membership", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Provider: "claude-code", SessionRef: expiredRef, Title: title("Expired membership")})
	if err != nil {
		t.Fatal(err)
	}
	mixed, err := s.Mutate(Mutation{OperationID: "mixed-membership", Epoch: status.Epoch, ExpectedRevision: expired.Revision, Action: "create", Project: "project", Provider: "claude-code", SessionRef: mixedOldRef, Title: title("Mixed membership")})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return maintenanceTime }
	_, err = s.Mutate(Mutation{OperationID: "recent-membership", Epoch: status.Epoch, ExpectedRevision: mixed.Revision, Action: "bind", WorkItemID: mixed.WorkItemID, Project: "project", Provider: "codex", SessionRef: recentRef})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Maintain(maintenanceTime); err != nil {
		t.Fatal(err)
	}
	if err = s.Rebuild(); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []string{expiredRef, mixedOldRef} {
		items, err := s.Items(Query{SessionRef: ref})
		if err != nil || items.Total != 0 {
			t.Fatalf("expired membership %s remains visible: items=%+v err=%v", ref, items, err)
		}
	}
	items, err := s.Items(Query{SessionRef: recentRef})
	if err != nil || items.Total != 1 {
		t.Fatalf("recent membership missing: items=%+v err=%v", items, err)
	}
	item := items.Items[0]
	if item.ID != mixed.WorkItemID || item.Title != "Mixed membership" || len(item.Memberships) != 1 {
		t.Fatalf("mixed item retention=%+v", item.WorkItem)
	}
	if _, ok := item.Memberships[recentRef]; !ok {
		t.Fatalf("recent membership not retained: %+v", item.Memberships)
	}
}

func TestMaintenanceRemovesExpiredSessionCurrentItemOnly(t *testing.T) {
	s, status := enabledStore(t)
	retentionDays := s.retentionDays
	var err error
	maintenanceTime := s.now()
	oldTime := maintenanceTime.AddDate(0, 0, -retentionDays-1)
	oldRef, recentRef := sessionToken("6"), sessionToken("7")
	const nativeSession = "shared-current-item-session"

	s.now = func() time.Time { return oldTime }
	oldJob := Job{ID: "old-current-item", Epoch: status.Epoch, Provider: "claude-code", SessionRef: oldRef, SessionID: nativeSession, Project: "project", TurnID: "old-turn", CorrectionRevision: status.Revision}
	if err = s.Enqueue(oldJob); err != nil {
		t.Fatal(err)
	}
	now := oldTime.Add(3 * time.Second)
	s.now = func() time.Time { return now }
	claimed, err := s.ClaimJob(DispatchKey(oldRef, oldJob.Provider, oldJob.Project, oldJob.SessionID), status.Epoch)
	if err != nil || claimed == nil {
		t.Fatalf("claim old suggestion: job=%+v err=%v", claimed, err)
	}
	if err = s.ApplySuggestion(SuggestionResult{JobID: claimed.ID, Epoch: claimed.Epoch, InputRevision: claimed.InputRevision, CorrectionRevision: claimed.CorrectionRevision, Title: "Shared retained item", Type: "feature", Activity: "implement", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	items, err := s.Items(Query{SessionRef: oldRef})
	if err != nil || items.Total != 1 {
		t.Fatalf("old suggestion item=%+v err=%v", items, err)
	}
	item := items.Items[0].WorkItem

	s.now = func() time.Time { return maintenanceTime }
	bound, err := s.Mutate(Mutation{OperationID: "bind-recent-current-item", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "bind", WorkItemID: item.ID, Project: item.Project, Provider: "codex", SessionRef: recentRef})
	if err != nil {
		t.Fatal(err)
	}
	recentJob := Job{ID: "recent-current-item", Epoch: status.Epoch, Provider: "codex", SessionRef: recentRef, SessionID: nativeSession, Project: item.Project, TurnID: "recent-turn", CorrectionRevision: bound.Revision, CurrentItemID: item.ID, CurrentTitle: item.Title, Candidates: []WorkItem{item}}
	if err = s.Enqueue(recentJob); err != nil {
		t.Fatal(err)
	}
	now = maintenanceTime.Add(3 * time.Second)
	s.now = func() time.Time { return now }
	claimed, err = s.ClaimJob(DispatchKey(recentRef, recentJob.Provider, recentJob.Project, recentJob.SessionID), status.Epoch)
	if err != nil || claimed == nil {
		t.Fatalf("claim recent suggestion: job=%+v err=%v", claimed, err)
	}
	if err = s.ApplySuggestion(SuggestionResult{JobID: claimed.ID, Epoch: claimed.Epoch, InputRevision: claimed.InputRevision, CorrectionRevision: claimed.CorrectionRevision, Title: item.Title, Type: "feature", Activity: "implement", ContinuationID: item.ID, Confidence: "high"}); err != nil {
		t.Fatal(err)
	}

	s.now = func() time.Time { return maintenanceTime }
	if err = s.Maintain(maintenanceTime); err != nil {
		t.Fatal(err)
	}
	if err = s.Rebuild(); err != nil {
		t.Fatal(err)
	}
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []Job{
		{ID: "after-expired-membership", Epoch: status.Epoch, Provider: "claude-code", SessionRef: oldRef, SessionID: nativeSession, Project: item.Project, TurnID: "after-old", CorrectionRevision: current.Revision},
		{ID: "after-recent-membership", Epoch: status.Epoch, Provider: "codex", SessionRef: recentRef, SessionID: nativeSession, Project: item.Project, TurnID: "after-recent", CorrectionRevision: current.Revision},
	} {
		if err = s.Enqueue(job); err != nil {
			t.Fatal(err)
		}
	}
	now = maintenanceTime.Add(3 * time.Second)
	s.now = func() time.Time { return now }
	oldClaim, err := s.ClaimJob(DispatchKey(oldRef, "claude-code", item.Project, nativeSession), status.Epoch)
	if err != nil || oldClaim == nil {
		t.Fatalf("claim expired scope: job=%+v err=%v", oldClaim, err)
	}
	recentClaim, err := s.ClaimJob(DispatchKey(recentRef, "codex", item.Project, nativeSession), status.Epoch)
	if err != nil || recentClaim == nil {
		t.Fatalf("claim recent scope: job=%+v err=%v", recentClaim, err)
	}
	if oldClaim.CurrentItemID != "" || oldClaim.CurrentTitle != "" {
		t.Fatalf("expired scope retained current item: %q %q", oldClaim.CurrentItemID, oldClaim.CurrentTitle)
	}
	if recentClaim.CurrentItemID != item.ID || recentClaim.CurrentTitle != item.Title {
		t.Fatalf("recent scope lost current item: got %q %q want %q %q", recentClaim.CurrentItemID, recentClaim.CurrentTitle, item.ID, item.Title)
	}
}

func TestMaintenanceRetainsOldMembershipWithRetainedMeasurement(t *testing.T) {
	s, status := enabledStore(t)
	retentionDays := s.retentionDays
	var err error
	maintenanceTime := s.now()
	oldTime := maintenanceTime.AddDate(0, 0, -retentionDays-1)
	ref := sessionToken("8")
	s.now = func() time.Time { return oldTime }
	o := observation(status.Epoch, "retained-membership-measurement")
	o.SessionRef = ref
	o.SourceTime = maintenanceTime
	if err = recordAt(s, o); err != nil {
		t.Fatal(err)
	}
	created, err := s.Mutate(Mutation{OperationID: "retained-measurement-item", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Provider: o.Provider, SessionRef: ref, Title: title("Retained measurement item"), ObservationIDs: []string{o.ID}})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return maintenanceTime }
	if err = s.Maintain(maintenanceTime); err != nil {
		t.Fatal(err)
	}
	if err = s.Rebuild(); err != nil {
		t.Fatal(err)
	}
	items, err := s.Items(Query{SessionRef: ref})
	if err != nil || items.Total != 1 || items.Items[0].ID != created.WorkItemID || items.Items[0].Totals.Units != 1 {
		t.Fatalf("retained measurement membership=%+v err=%v", items, err)
	}
	if _, ok := items.Items[0].Memberships[ref]; !ok {
		t.Fatalf("membership with retained measurement expired: %+v", items.Items[0].Memberships)
	}
}
