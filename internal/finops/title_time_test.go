package finops

import (
	"strings"
	"testing"
	"time"
)

// usage records coding observations and allocates them to item.
func usage(t *testing.T, s *Store, epoch uint64, item string, obs ...Observation) {
	t.Helper()
	for _, o := range obs {
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		p := newPatch()
		for _, o := range obs {
			p.Allocations[canonicalKey(o)] = &Allocation{ObservationID: o.ID, WorkItemID: item, Activity: "unknown", Provenance: "provisional"}
		}
		_, err = s.append(st.Head, transaction{Kind: "suggestion", Patch: &p})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func usedAt(epoch uint64, id, project, checkout string, at time.Time) Observation {
	o := observation(epoch, id)
	o.Project, o.Checkout, o.SourceTime = project, checkout, at
	return o
}

func ledgerDateTitle(t *testing.T, s *Store, label string, at time.Time) string {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	return fallbackTitle("", label, localTime(st.Head.Control, at))
}

func TestDateTitleTellsWhenTheWorkWasDoneAndIsRepairedOnce(t *testing.T) {
	s, status := labelledStore(t)
	later(s, 72*time.Hour)
	created := time.Date(2026, 11, 17, 13, 17, 47, 0, time.UTC)
	worked := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	item := autoItem("installed", ledgerDateTitle(t, s, "openbox-shift-left", created), "date", created)
	putItems(t, s, item)
	usage(t, s, status.Epoch, item.ID, usedAt(status.Epoch, "u1", "project", "", worked), usedAt(status.Epoch, "u2", "project", "", worked.Add(time.Hour)))
	if _, err := s.RepairTitles(status.Epoch); err != nil {
		t.Fatal(err)
	}
	got := storedItem(t, s, item.ID)
	if want := ledgerDateTitle(t, s, "openbox-shift-left", worked); got.Title != want || got.TitleAt == nil || !got.TitleAt.Equal(worked) {
		t.Fatalf("repaired %+v, want %q at %v", got, want, worked)
	}
	before := journalLength(t, s)
	if n, err := s.RepairTitles(status.Epoch); err != nil || n != 0 || journalLength(t, s) != before {
		t.Fatalf("second repair wrote %d (%v)", n, err)
	}
	// Folding or expiring the earliest usage never moves the title later.
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	delete(st.Observations, "u1")
	if due := dueTitleRepairs(st); len(due) != 0 {
		t.Fatalf("title churned after its first usage went: %+v", due)
	}
}

func TestDateTitleOfWorkWithNoUsageUsesItsCreation(t *testing.T) {
	s, status := labelledStore(t)
	created := time.Date(2026, 11, 17, 9, 5, 0, 0, time.UTC)
	item := autoItem("unused", "openbox-shift-left work, Nov 17", "", created)
	putItems(t, s, item)
	if _, err := s.RepairTitles(status.Epoch); err != nil {
		t.Fatal(err)
	}
	if got := storedItem(t, s, item.ID); got.Title != ledgerDateTitle(t, s, "openbox-shift-left", created) {
		t.Fatalf("title %q", got.Title)
	}
}

// Two checkouts of the same repository have different project IDs and one
// label; their date titles must still differ.
func TestDateTitlesAreUniqueAcrossProjectsSharingALabel(t *testing.T) {
	run := func(reverse bool) map[string]string {
		s, status := enabledStore(t)
		later(s, 72*time.Hour)
		at := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
		a := autoItem("a", "openbox-shift-left work, Nov 16", "", at)
		a.Project = "git-one"
		b := autoItem("b", "openbox-shift-left work, Nov 16", "", at)
		b.Project = "git-two"
		if reverse {
			putItems(t, s, b, a)
		} else {
			putItems(t, s, a, b)
		}
		usage(t, s, status.Epoch, a.ID, usedAt(status.Epoch, "ua", "git-one", "/x/openbox-shift-left", at.Add(10*time.Second)))
		usage(t, s, status.Epoch, b.ID, usedAt(status.Epoch, "ub", "git-two", "/y/openbox-shift-left", at.Add(20*time.Second)))
		if _, err := s.RepairTitles(status.Epoch); err != nil {
			t.Fatal(err)
		}
		return map[string]string{"a": storedItem(t, s, a.ID).Title, "b": storedItem(t, s, b.ID).Title}
	}
	first, second := run(false), run(true)
	if first["a"] == first["b"] || !strings.HasSuffix(first["b"], " (2)") || strings.HasSuffix(first["a"], ")") {
		t.Fatalf("titles %v", first)
	}
	if first["a"] != second["a"] || first["b"] != second["b"] {
		t.Fatalf("suffixes depend on insertion order: %v vs %v", first, second)
	}
}

func TestInformativeModelTitlesAreNeverDated(t *testing.T) {
	s, status := labelledStore(t)
	item := autoItem("named", "Fix flaky login test", "model", time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC))
	putItems(t, s, item)
	if _, err := s.RepairTitles(status.Epoch); err != nil {
		t.Fatal(err)
	}
	if got := storedItem(t, s, item.ID); got.Title != "Fix flaky login test" || got.TitleSource != "model" {
		t.Fatalf("informative title changed: %+v", got)
	}
}

func TestCatchUpDateTitleAvoidsALiveDuplicate(t *testing.T) {
	s, status := labelledStore(t)
	// labelledStore's own usage is unassigned, in session "session".
	used := observation(status.Epoch, "").SourceTime
	taken := ledgerDateTitle(t, s, "openbox-shift-left", used)
	putItems(t, s, autoItem("existing", taken, "date", used))
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	got := storedItem(t, s, unitWork(t, s)["checkout"])
	if got.Title != taken+" (2)" || got.TitleSource != "date" || got.TitleAt == nil || !got.TitleAt.Equal(used) {
		t.Fatalf("catch-up named %+v, want %q", got, taken+" (2)")
	}
}
