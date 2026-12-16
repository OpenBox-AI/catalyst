package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
)

func TestActivityGroupsRawHistoryBeforePaging(t *testing.T) {
	isolateHome(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 13, 5, 0, 0, 0, time.UTC)
	prev := activityNow
	activityNow = func() time.Time { return now }
	t.Cleanup(func() { activityNow = prev })

	for group := range 8 {
		for sample := range 4 {
			entry := intervention.Entry{ID: fmt.Sprintf("event-%d-%d", group, sample), SessionID: fmt.Sprintf("session-%d", group),
				SessionRef: fmt.Sprintf("sref1_%064x", group+1), Provider: "codex", Cause: "drift", Outcome: intervention.Notify,
				At: now.Add(-time.Duration(group*10+sample) * time.Minute), GoalRevision: group + 1}
			if err := intervention.Append(home, entry); err != nil {
				t.Fatal(err)
			}
		}
	}

	a, out, errb := testApp(nil)
	if code := a.run([]string{"activity", "--json", "--since", "7d"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb)
	}
	var doc activityView
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Summary.Warned != 32 || len(doc.Groups) != 6 || doc.Page.Size != 6 || doc.Page.Total != 8 || doc.Page.Pages != 2 {
		t.Fatalf("activity = %+v", doc)
	}
	for _, group := range doc.Groups {
		if group.Count != 4 || len(group.Samples) != 3 || group.SessionRef == "" || group.OutcomeCounts.Warned != 4 {
			t.Fatalf("group = %+v", group)
		}
	}
}

func TestActivityTodayUsesTheMacLocalDayForPinnedSnapshots(t *testing.T) {
	cases := []struct {
		name   string
		offset int
		hour   int
	}{
		{name: "east of UTC", offset: 7, hour: 1},
		{name: "west of UTC", offset: -8, hour: 23},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateHome(t)
			home, err := devconfig.Home()
			if err != nil {
				t.Fatal(err)
			}
			location := time.FixedZone(tc.name, tc.offset*60*60)
			now := time.Date(2026, 11, 13, tc.hour, 30, 0, 0, location)
			prev := activityNow
			activityNow = func() time.Time { return now }
			t.Cleanup(func() { activityNow = prev })

			inside := time.Date(2026, 11, 13, 0, 15, 0, 0, location)
			outside := time.Date(2026, 11, 12, 23, 45, 0, 0, location)
			for id, at := range map[string]time.Time{"inside": inside, "outside": outside} {
				if err := intervention.Append(home, intervention.Entry{ID: id, SessionID: id, Provider: "codex", Cause: "drift",
					Outcome: intervention.Notify, At: at, GoalRevision: 1}); err != nil {
					t.Fatal(err)
				}
			}

			a, out, errb := testApp(nil)
			if code := a.run([]string{"activity", "--json", "--as-of", now.UTC().Format(time.RFC3339)}); code != exitOK {
				t.Fatalf("exit %d: %s", code, errb)
			}
			var doc activityView
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if doc.Page.Total != 1 || len(doc.Groups) != 1 || doc.Groups[0].SessionID != "inside" {
				t.Fatalf("activity local day = %+v", doc)
			}
			if got := doc.Since.In(location); got.Year() != 2026 || got.Month() != 11 || got.Day() != 13 || got.Hour() != 0 {
				t.Fatalf("since = %s (%s)", doc.Since, got)
			}
		})
	}
}

func TestActivityLegacyAmbiguousRowsStayVisibleWithoutRoute(t *testing.T) {
	isolateHome(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 13, 5, 30, 0, 0, time.UTC)
	prev := activityNow
	activityNow = func() time.Time { return now }
	t.Cleanup(func() { activityNow = prev })
	for i := range 2 {
		if err := intervention.Append(home, intervention.Entry{ID: fmt.Sprintf("legacy-%d", i), SessionID: "same", Provider: "codex",
			Cause: "drift", Outcome: intervention.Blocked, At: now.Add(-time.Duration(i) * time.Minute), GoalRevision: 1}); err != nil {
			t.Fatal(err)
		}
	}
	a, out, _ := testApp(nil)
	if code := a.run([]string{"activity", "--json"}); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	var doc activityView
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Groups) != 1 || doc.Groups[0].Count != 2 || doc.Groups[0].Route != nil {
		t.Fatalf("legacy group = %+v", doc.Groups)
	}
}

func TestActivityUniqueLegacyGroupUsesTheMatchingCurrentGoal(t *testing.T) {
	at := time.Date(2026, 11, 13, 5, 45, 0, 0, time.UTC)
	session := sessionRef{tool: "codex", state: constraints.State{
		SessionID: "legacy", Tool: "codex", AgentID: "agent", ProjectRoot: "/work/openbox",
		Extracted: constraints.Memory{Goal: constraints.Goal{Text: "ship the Activity redesign", Revision: 2}},
	}}
	history := []intervention.Entry{{ID: "legacy", SessionID: "legacy", Provider: "codex", Cause: "drift",
		Outcome: intervention.Notify, At: at, GoalRevision: 2}}

	groups, _ := groupActivity(history, []sessionRef{session}, at.Add(-time.Hour), at, "")
	if len(groups) != 1 || groups[0].Route == nil || groups[0].GoalContext != "ship the Activity redesign" || groups[0].GoalText != "ship the Activity redesign" {
		t.Fatalf("legacy group = %+v", groups)
	}
}

func TestActivityMissingProjectDoesNotBecomeADot(t *testing.T) {
	at := time.Date(2026, 11, 16, 5, 0, 0, 0, time.UTC)
	session := sessionRef{tool: "codex", state: constraints.State{SessionID: "legacy", Tool: "codex", AgentID: "agent"}}
	for _, ref := range []string{"", session.token()} {
		history := []intervention.Entry{{ID: "event", SessionID: "legacy", SessionRef: ref, Provider: "codex", Cause: "drift", Outcome: intervention.Notify, At: at}}
		groups, _ := groupActivity(history, []sessionRef{session}, at.Add(-time.Hour), at, "")
		if len(groups) != 1 || groups[0].Project != "" || groups[0].ProjectRoot != "" || groups[0].Route == nil {
			t.Fatalf("missing project = %+v", groups)
		}
	}
}

func TestActivityGoalTextOnlyDescribesTheMatchingRevision(t *testing.T) {
	at := time.Date(2026, 11, 16, 5, 0, 0, 0, time.UTC)
	session := sessionRef{tool: "codex", state: constraints.State{
		SessionID: "same", Tool: "codex", AgentID: "agent", ProjectRoot: "/work/openbox",
		Extracted: constraints.Memory{Goal: constraints.Goal{Text: "Current goal", Revision: 2}},
	}}
	for _, ref := range []string{"", session.token()} {
		for _, revision := range []int{1, 2} {
			entry := intervention.Entry{ID: "event", SessionID: "same", SessionRef: ref, Provider: "codex",
				Cause: "drift", Outcome: intervention.Blocked, At: at, GoalRevision: revision}
			groups, summary := groupActivity([]intervention.Entry{entry}, []sessionRef{session}, at.Add(-time.Hour), at, "")
			if len(groups) != 1 || summary.Blocked != 1 || groups[0].Route == nil {
				t.Fatalf("unexpected groups: %+v", groups)
			}
			got := groups[0]
			if revision == 2 && got.GoalText != "Current goal" {
				t.Fatalf("matching goal omitted: %+v", got)
			}
			if revision == 1 && (got.GoalText != "" || got.GoalContext != "Goal revision 1") {
				t.Fatalf("historical event inherited the current goal: %+v", got)
			}
		}
	}
}

func TestActivityTiedGroupsHaveStableFullKeyOrdering(t *testing.T) {
	at := time.Date(2026, 11, 13, 6, 0, 0, 0, time.UTC)
	ref := fmt.Sprintf("sref1_%064x", 99)
	var history []intervention.Entry
	for revision := 7; revision >= 1; revision-- {
		history = append(history, intervention.Entry{ID: fmt.Sprintf("tie-%d", revision), SessionID: "same", SessionRef: ref,
			Provider: "codex", Cause: "drift", Outcome: intervention.Notify, At: at, GoalRevision: revision})
	}
	for run := range 20 {
		groups, _ := groupActivity(history, nil, at.Add(-time.Hour), at, "")
		if len(groups) != 7 {
			t.Fatalf("run %d groups = %d", run, len(groups))
		}
		for i, group := range groups {
			if group.GoalRevision != i+1 {
				t.Fatalf("run %d order[%d] = revision %d", run, i, group.GoalRevision)
			}
		}
	}
}

func TestActivityLegacyAndReferencedTwinsKeepStablePageOrder(t *testing.T) {
	ref := fmt.Sprintf("sref1_%064x", 101)
	at := time.Date(2026, 11, 13, 6, 30, 0, 0, time.UTC)
	session := sessionRef{tool: "codex", state: constraints.State{SessionID: "same", Tool: "codex", AgentID: "agent",
		ProjectRoot: "/work/openbox"}}
	// Match the real scope-derived reference used by the current session.
	ref = session.token()
	history := []intervention.Entry{
		{ID: "new", SessionID: "same", SessionRef: ref, Provider: "codex", Cause: "drift", Outcome: intervention.Notify, At: at, GoalRevision: 1},
		{ID: "legacy", SessionID: "same", Provider: "codex", Cause: "drift", Outcome: intervention.Notify, At: at, GoalRevision: 1},
	}
	for i := range 5 {
		history = append(history, intervention.Entry{ID: fmt.Sprintf("other-%d", i), SessionID: fmt.Sprintf("other-%d", i),
			SessionRef: fmt.Sprintf("sref1_%064x", i+1), Provider: "codex", Cause: "drift", Outcome: intervention.Notify,
			At: at, GoalRevision: 1})
	}
	var want []string
	for run := range 20 {
		groups, _ := groupActivity(history, []sessionRef{session}, at.Add(-time.Hour), at, "")
		var got []string
		for _, group := range groups {
			got = append(got, group.sortKey)
		}
		if run == 0 {
			want = got
		} else if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("run %d order shifted across the six-row page boundary: %v != %v", run, got, want)
		}
	}
}
