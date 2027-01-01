package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func seedAttentionAsks(t *testing.T, sid string, count int, at time.Time) {
	t.Helper()
	seedDemoSession(t, sid)
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error {
		for i := range count {
			constraints.OpenAsk(s, constraints.AskRecord{
				RuleUID: fmt.Sprintf("rule-%d", i), RuleRevisionUID: "v1", Label: "Review requested change",
				Method: "judged", Path: fmt.Sprintf("src/file-%02d.go", i), Fingerprint: fmt.Sprintf("fp-%d", i),
				InputDigest: fmt.Sprintf("in-%d", i), Reason: "The change needs your decision.",
			}, at)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func seedProviderAttentionAsks(t *testing.T, providerName, sid string, count int, at time.Time) {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	scope, err := hookflow.GoalScopeFor(providerName, sid, root)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := constraints.QueuePrompt(scope, "Review the requested frontend change and keep the API unchanged.")
	if err != nil {
		t.Fatal(err)
	}
	if !constraints.ApplyExtraction(scope, revision, lms.ExtractResult{
		Revision: revision, Op: lms.GoalReplace, Goal: "review the frontend change",
		NewConstraints: []string{"keep the API unchanged"},
	}) {
		t.Fatal("seed extraction not applied")
	}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		for i := range count {
			constraints.OpenAsk(s, constraints.AskRecord{
				RuleUID: fmt.Sprintf("%s-rule-%d", providerName, i), RuleRevisionUID: "v1", Label: "Review requested change",
				Method: "judged", Path: fmt.Sprintf("src/%s-%02d.go", providerName, i), Fingerprint: fmt.Sprintf("%s-fp-%d", providerName, i),
				InputDigest: fmt.Sprintf("%s-in-%d", providerName, i), Reason: "The change needs your decision.",
			}, at)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttentionKeepsOnlyOrganizationQuestionsActionableOnMixedInstall(t *testing.T) {
	isolateHomeOnly(t)
	t.Setenv(devconfig.EnvMode, "")
	for tool, config := range map[string]string{
		"claude-code": `{"mode":"standalone"}`,
		"codex":       `{"mode":"cloud","agent_id":"org-agent"}`,
	} {
		path, err := devconfig.DevConfigPathFor(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(-time.Minute).UTC()
	seedProviderAttentionAsks(t, "claude-code", "old-personal-question", 1, at)
	seedProviderAttentionAsks(t, "codex", "old-organization-question", 1, at)

	load := func(state string) attentionView {
		t.Helper()
		a, out, errb := testApp(nil)
		if code := a.run([]string{"attention", "--json", "--state", state}); code != exitOK {
			t.Fatalf("%s: exit %d: %s", state, code, errb)
		}
		var doc attentionView
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	waiting := load(attentionWaiting)
	if waiting.TotalItems != 1 || len(waiting.Groups) != 1 || waiting.Groups[0].Items[0].Provider != "codex" {
		t.Fatalf("waiting = %+v", waiting)
	}
	history := load(attentionResolved)
	if history.TotalItems != 1 || len(history.Groups) != 1 {
		t.Fatalf("history = %+v", history)
	}
	item := history.Groups[0].Items[0]
	if item.Provider != "claude-code" || item.Outcome != decisionAdvisoryOnly || item.Action.Type != "open_session" ||
		!item.ResolvedAt.IsZero() || !history.Groups[0].LastActivity.Equal(item.AskedAt) {
		t.Fatalf("old Personal question = %+v", item)
	}
}

func TestAttentionGroupsBoundedActionableItems(t *testing.T) {
	isolateHome(t)
	now := time.Date(2026, 11, 13, 4, 0, 0, 0, time.UTC)
	seedAttentionAsks(t, "attention-seven", 7, now)

	a, out, errb := testApp(nil)
	if code := a.run([]string{"attention", "--json"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb)
	}
	var doc attentionView
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.TotalGroups != 1 || doc.TotalItems != 7 || len(doc.Groups) != 1 || doc.Page.Size != 5 {
		t.Fatalf("attention = %+v", doc)
	}
	g := doc.Groups[0]
	if g.ItemCount != 7 || g.RemainingItems != 4 || len(g.Items) != 3 || g.SessionRef == "" || g.Route.Type != "open_session" {
		t.Fatalf("group = %+v", g)
	}
	for _, item := range g.Items {
		if item.Action.Type != "answer" || item.Action.SessionRef != g.SessionRef || item.Kind == "" {
			t.Fatalf("item action = %+v", item.Action)
		}
	}
	if g.Kind == "" {
		t.Fatalf("group kind missing: %+v", g)
	}

	a, out, errb = testApp(nil)
	if code := a.run([]string{"session", "show", "--session-ref", g.SessionRef, "--json"}); code != exitOK {
		t.Fatalf("show exit %d: %s", code, errb)
	}
	var session sessionView
	if err := json.Unmarshal(out.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	if len(session.Questions) != 7 {
		t.Fatalf("session questions = %d, want all 7", len(session.Questions))
	}
}

func TestAttentionProviderCountsStayGlobalWhenFiltered(t *testing.T) {
	isolateHome(t)
	now := time.Date(2026, 11, 13, 4, 10, 0, 0, time.UTC)
	seedProviderAttentionAsks(t, "claude-code", "attention-claude", 2, now)
	seedProviderAttentionAsks(t, "codex", "attention-codex", 1, now.Add(-time.Minute))

	a, out, errb := testApp(nil)
	if code := a.run([]string{"attention", "--json", "--provider", "codex"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb)
	}
	var doc attentionView
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.ProviderCounts["claude-code"] == 0 || doc.ProviderCounts["codex"] == 0 {
		t.Fatalf("provider counts not global: %+v", doc.ProviderCounts)
	}
	for _, group := range doc.Groups {
		if group.Provider != "codex" {
			t.Fatalf("filtered group = %+v", group)
		}
	}
}

func TestAttentionNotificationsCursorDrainsIdenticalTimes(t *testing.T) {
	isolateHome(t)
	at := time.Date(2026, 11, 13, 4, 15, 0, 0, time.UTC)
	seedAttentionAsks(t, "attention-many", 120, at)

	cursor := ""
	seen := map[string]bool{}
	for batch := 0; batch < 3; batch++ {
		args := []string{"attention", "notifications", "--json"}
		if cursor != "" {
			args = append(args, "--after", cursor)
		}
		a, out, errb := testApp(nil)
		if code := a.run(args); code != exitOK {
			t.Fatalf("batch %d exit %d: %s", batch, code, errb)
		}
		var doc attentionNotifications
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		for _, item := range doc.Items {
			if seen[item.ID] {
				t.Fatalf("duplicate notification %s", item.ID)
			}
			seen[item.ID] = true
		}
		cursor = doc.NextAfter
		if batch < 2 && (!doc.HasMore || len(doc.Items) != 50 || cursor == "") {
			t.Fatalf("batch %d = %+v", batch, doc)
		}
	}
	if len(seen) != 120 {
		t.Fatalf("drained %d notifications, want 120", len(seen))
	}
}

func TestAttentionNotificationsNeverAdvanceCursorIntoFuture(t *testing.T) {
	isolateHome(t)
	now := time.Date(2026, 11, 13, 4, 30, 0, 0, time.UTC)
	previous := sessionNow
	sessionNow = func() time.Time { return now }
	t.Cleanup(func() { sessionNow = previous })
	seedDemoSession(t, "attention-clock")
	if _, err := constraints.Update(goalScopeOf(t, "attention-clock"), func(s *constraints.State) error {
		for i, at := range []time.Time{now.Add(-time.Minute), now.Add(time.Hour)} {
			constraints.OpenAsk(s, constraints.AskRecord{RuleUID: fmt.Sprintf("clock-%d", i), RuleRevisionUID: "v1", Label: "Review",
				Method: "judged", Path: "src/clock.go", Fingerprint: fmt.Sprintf("fp-%d", i), InputDigest: fmt.Sprintf("in-%d", i), Reason: "clock"}, at)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"attention", "notifications", "--json"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb)
	}
	var doc attentionNotifications
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Items) != 1 || doc.Items[0].AskedAt.After(now) {
		t.Fatalf("future item entered cursor batch: %+v", doc)
	}
}

func TestAttentionTransferStatusAddsNoAuthority(t *testing.T) {
	isolateHome(t)
	seedAttentionAsks(t, "payment-review", 1, time.Now().Add(-time.Minute))
	_, err := constraints.Update(goalScopeOf(t, "payment-review"), func(s *constraints.State) error {
		s.TransferReview = &constraints.TransferReview{Status: "uncertain", Binding: constraints.TransferBinding{Expires: time.Now().Add(time.Minute).UnixNano(), Digest: "private-binding"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"attention", "--json"}); code != exitOK {
		t.Fatal(errb.String())
	}
	var doc attentionView
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.TotalItems != 1 || len(doc.Groups) != 1 || doc.Groups[0].TransferReview == nil || doc.Groups[0].TransferReview.Status != "uncertain" || doc.Groups[0].Route.Type != "open_session" {
		t.Fatal("transfer status must accompany existing decisions without adding a grant action")
	}
}

func TestAttentionPendingTransferWithoutChatQuestion(t *testing.T) {
	isolateHome(t)
	const sid = "pending-transfer"
	seedDemoSession(t, sid)
	scope := goalScopeOf(t, sid)
	previous := sessionNow
	sessionNow = func() time.Time { return time.Now().Add(2 * time.Second) }
	t.Cleanup(func() { sessionNow = previous })
	for _, tc := range []struct {
		status string
		until  time.Duration
		want   int
	}{{"pending", time.Minute, 1}, {"pending", -time.Minute, 0}, {"refused", time.Minute, 0}, {"uncertain", time.Minute, 0}} {
		_, err := constraints.Update(scope, func(s *constraints.State) error {
			s.TransferReview = &constraints.TransferReview{Status: tc.status, Binding: constraints.TransferBinding{Expires: time.Now().Add(tc.until).UnixNano(), Digest: "fixture-binding"}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		a, out, errb := testApp(nil)
		if a.run([]string{"attention", "--json"}) != exitOK {
			t.Fatal(errb.String())
		}
		var doc attentionView
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc.TotalItems != tc.want || len(doc.Groups) != tc.want {
			t.Fatalf("%s: got %d waiting decisions, want %d", tc.status, doc.TotalItems, tc.want)
		}
		if tc.want == 1 {
			if strings.Contains(out.String(), "fixture-binding") {
				t.Fatal("binding leaked to Decisions")
			}
			a, out, errb := testApp(nil)
			if a.run([]string{"attention", "notifications", "--json"}) != exitOK {
				t.Fatal(errb.String())
			}
			var arrivals attentionNotifications
			if err := json.Unmarshal(out.Bytes(), &arrivals); err != nil || len(arrivals.Items) != 0 || arrivals.NextAfter != "" {
				t.Fatal("protected prompt must not create a second system notification")
			}

			g := doc.Groups[0]
			if g.TransferReview == nil || len(g.Items) != 1 || g.Items[0].Kind != "transfer" || g.Items[0].Action.Type != "open_session" || g.Items[0].Action.SessionRef != g.SessionRef {
				t.Fatal("transfer must open its owning session without granting chat authority")
			}
		}
	}
}

func TestAttentionListsEveryWaitingItemOfOneChat(t *testing.T) {
	for _, providerName := range []string{"claude-code", "codex", "muse"} {
		t.Run(providerName, func(t *testing.T) {
			isolateHome(t)
			at := time.Now().Add(-time.Hour).UTC()
			seedProviderAttentionAsks(t, providerName, "busy-chat", 5, at)
			seedProviderAttentionAsks(t, providerName, "other-chat", 1, at)
			load := func(args ...string) attentionView {
				t.Helper()
				a, out, errb := testApp(nil)
				if code := a.run(append([]string{"attention", "--json"}, args...)); code != exitOK {
					t.Fatalf("exit %d: %s", code, errb)
				}
				var doc attentionView
				if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
					t.Fatal(err)
				}
				return doc
			}
			var busy attentionGroup
			for _, g := range load().Groups {
				if g.ItemCount == 5 {
					busy = g
				}
			}
			if len(busy.Items) != attentionPreviewSize || busy.RemainingItems != 2 {
				t.Fatalf("the first load is not limited: %+v", busy)
			}
			one := load("--session-ref", busy.SessionRef)
			if one.TotalGroups != 1 || one.TotalItems != 5 || len(one.Groups) != 1 {
				t.Fatalf("one chat = %+v", one)
			}
			g := one.Groups[0]
			if g.SessionRef != busy.SessionRef || len(g.Items) != 5 || g.RemainingItems != 0 {
				t.Fatalf("group = %+v", g)
			}
			seen := map[string]bool{}
			for i, item := range g.Items {
				seen[item.ID] = true
				if item.Action.Type != "answer" || (i < len(busy.Items) && item.ID != busy.Items[i].ID) {
					t.Fatalf("item %d = %+v", i, item)
				}
			}
			if len(seen) != 5 {
				t.Fatalf("items repeat: %v", seen)
			}
			if none := load("--session-ref", "sref1_"+strings.Repeat("0", 64)); none.TotalGroups != 0 || none.Groups == nil {
				t.Fatalf("unknown chat = %+v", none)
			}
		})
	}
	ref := "sref1_" + strings.Repeat("0", 64)
	for _, args := range [][]string{{"--session-ref", "raw"}, {"--session-ref", ref, "--state", "resolved"}, {"--session-ref", ref, "--provider", "codex"}} {
		a, _, _ := testApp(nil)
		if code := a.run(append([]string{"attention", "--json"}, args...)); code == exitOK {
			t.Errorf("%v accepted", args)
		}
	}
}
