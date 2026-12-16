package finops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sessionToken(char string) string { return "sref1_" + strings.Repeat(char, 64) }
func TestManualSessionWorkWithoutUsageSurvivesRebuildAndUndo(t *testing.T) {
	s, st := enabledStore(t)
	ref := sessionToken("a")
	created, err := s.Mutate(Mutation{OperationID: "manual", Epoch: st.Epoch, ExpectedRevision: st.Revision, Action: "create", Project: "project", SessionRef: ref, Provider: "codex", Title: title("Investigate billing")})
	if err != nil {
		t.Fatal(err)
	}
	assertVisible := func(want int) {
		t.Helper()
		items, err := s.Items(Query{SessionRef: ref})
		if err != nil || items.Total != want {
			t.Fatalf("items=%+v err=%v", items, err)
		}
		if want > 0 && (items.Items[0].Totals.Units != 0 || items.Items[0].Totals.Tokens.Total != nil) {
			t.Fatal("manual work manufactured usage")
		}
	}
	assertVisible(1)
	if err = s.Rebuild(); err != nil {
		t.Fatal(err)
	}
	unbound, err := s.Mutate(Mutation{OperationID: "unbind", Epoch: st.Epoch, ExpectedRevision: created.Revision, Action: "unbind", Project: "project", Provider: "codex", SessionRef: ref, WorkItemID: created.WorkItemID})
	if err != nil {
		t.Fatal(err)
	}
	assertVisible(0)
	_, err = s.Mutate(Mutation{OperationID: "undo", Epoch: st.Epoch, ExpectedRevision: unbound.Revision, Action: "undo", UndoOperationID: "unbind"})
	if err != nil {
		t.Fatal(err)
	}
	// Force real maintenance without expiring the newly created membership.
	if err = os.WriteFile(filepath.Join(s.dir, "backup.json.gz"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Maintain(s.now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	assertVisible(1)
	other, err := s.Items(Query{SessionRef: sessionToken("b")})
	if err != nil || other.Total != 0 {
		t.Fatalf("other session leaked: %+v %v", other, err)
	}
}

func TestSessionContributionsAndCanonicalScopeIsolation(t *testing.T) {
	s, st := enabledStore(t)
	first, second := sessionToken("a"), sessionToken("b")
	for i, ref := range []string{first, second, ""} {
		o := observation(st.Epoch, []string{"a", "b", "legacy"}[i])
		o.SessionRef = ref
		o.CanonicalID = "same-native"
		o.TurnID = "turn"
		o.Granularity = "window"
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	created, err := s.Mutate(Mutation{OperationID: "create", Epoch: st.Epoch, ExpectedRevision: st.Revision, Action: "create", Project: "project", Title: title("Cross session"), ObservationIDs: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	q := Query{SessionRef: first}
	items, err := s.Items(q)
	if err != nil || items.Total != 1 {
		t.Fatalf("%+v %v", items, err)
	}
	item := items.Items[0]
	if item.Sessions != 2 || item.Totals.Units != 1 || item.WholeItemTotals.Units != 2 {
		t.Fatalf("wrong contribution: %+v", item)
	}
	totals := summary(t, s)
	if totals.Coding.Units != 3 || totals.Coverage.Unlinked != 1 {
		t.Fatalf("lost legacy data: %+v", totals)
	}
	// An excluded analysis call in another canonical scope cannot suppress coding.
	analysis := observation(st.Epoch, "analysis")
	analysis.Purpose = "openbox_analysis"
	analysis.SessionRef = second
	analysis.TurnID = "turn"
	if err = s.Record(analysis); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Receipt(q)
	if err != nil || receipt.Summary.Coding.Units != 1 || receipt.Summary.Analysis.Units != 0 {
		t.Fatalf("scope leak: %+v %v", receipt, err)
	}
	if _, err = s.Mutate(Mutation{OperationID: "wrong-project", Epoch: st.Epoch, ExpectedRevision: created.Revision, Action: "bind", WorkItemID: created.WorkItemID, Project: "other", SessionRef: first, Provider: "codex"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cross-project binding: %v", err)
	}
}

func TestWorkMembershipMergeSplitAndUndoConserveUsage(t *testing.T) {
	s, st := enabledStore(t)
	refs := []string{sessionToken("a"), sessionToken("b")}
	revision := st.Revision
	ids := []string{}
	mutate := func(req Mutation) MutationResult {
		t.Helper()
		req.Epoch = st.Epoch
		req.ExpectedRevision = revision
		result, err := s.Mutate(req)
		if err != nil {
			t.Fatal(err)
		}
		revision = result.Revision
		return result
	}
	for i, ref := range refs {
		id := []string{"first", "second"}[i]
		o := observation(st.Epoch, id)
		o.SessionRef = ref
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
		result := mutate(Mutation{OperationID: id, Action: "create", Title: title(id), Project: "project", ObservationIDs: []string{id}})
		ids = append(ids, result.WorkItemID)
	}
	before := summary(t, s)
	mutate(Mutation{OperationID: "merge", Action: "merge", WorkItemID: ids[0], TargetID: ids[1]})
	items, err := s.Items(Query{SessionRef: refs[0]})
	if err != nil || items.Total != 1 || items.Items[0].Sessions != 2 || items.Items[0].Totals.Units != 1 {
		t.Fatalf("merge %+v %v", items, err)
	}
	mutate(Mutation{OperationID: "undo-merge", Action: "undo", UndoOperationID: "merge"})
	items, err = s.Items(Query{SessionRef: refs[0]})
	if err != nil || items.Total != 1 || items.Items[0].ID != ids[0] || items.Items[0].Sessions != 1 {
		t.Fatalf("undo %+v %v", items, err)
	}
	split := mutate(Mutation{OperationID: "split", Action: "split", WorkItemID: ids[0], Project: "project", Title: title("separate task"), ObservationIDs: []string{"first"}})
	receipt, err := s.Receipt(Query{WorkItemID: split.WorkItemID, SessionRef: refs[0]})
	if err != nil || receipt.Total != 1 {
		t.Fatalf("split %+v %v", receipt, err)
	}
	mutate(Mutation{OperationID: "unassign", Action: "unassign", ObservationIDs: []string{"first"}})
	items, err = s.Items(Query{SessionRef: refs[0]})
	if err != nil || items.Total != 2 {
		t.Fatalf("unassign removed membership %+v %v", items, err)
	}
	after := summary(t, s)
	if *before.Coding.Tokens.Total != *after.Coding.Tokens.Total || after.Coding.Units != before.Coding.Units {
		t.Fatal("correction changed usage")
	}
}
