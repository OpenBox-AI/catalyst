package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestDismissedHandoffAppearsOnlyInHistory(t *testing.T) {
	isolateHome(t)
	scope := goalScope(t, "dismissed-handoff", t.TempDir())
	at := time.Now().UTC().Add(-time.Minute)
	binding := fmt.Sprintf("%064x", 123)
	_, err := constraints.Update(scope, func(s *constraints.State) error {
		s.FollowThrough.Dismissals = []constraints.HandoffDismissal{{Binding: binding, At: at}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if waiting := attentionDoc(t); waiting.TotalItems != 0 {
		t.Fatalf("dismissal returned to Waiting: %+v", waiting)
	}
	history := attentionDoc(t, "--state", "resolved", "--history")
	item := attentionItems(history)[binding+"@"+scope.SessionID]
	if history.TotalItems != 1 || item.Kind != "handoff" || item.Outcome != "dismissed" ||
		item.Actor != "human" || item.Action.Type != "open_session" || item.Reason == "" || !item.ResolvedAt.Equal(at) {
		t.Fatalf("unexpected dismissal history: %+v", history)
	}
}

func TestAttentionHistoryPagesEachFindingAndPreservesHumanDecisions(t *testing.T) {
	isolateHome(t)
	approvalsigtest.Confirmed(t, false)
	sid := "decisions-history"
	at := time.Now().UTC().Add(-time.Minute)
	pause := seedDriftPauses(t, "claude-code", sid, at)
	ref := "sref1_" + pause.scope.Key()
	traceDir := t.TempDir()
	t.Setenv(trace.EnvDir, traceDir)

	var log bytes.Buffer
	emit := func(stage, finding, mode, outcome, thread string, at time.Time) {
		t.Helper()
		r := trace.ActivityRecord("tool", "hook", at)
		r.TS, r.Stage, r.Outcome = at, stage, outcome
		r.Provider, r.SessionID, r.SessionRef = "claude-code", sid, ref
		r.HookInvocationID = stage + ":" + finding
		r.Correlation = &trace.Correlation{ThreadID: thread}
		r.Detail = map[string]any{"finding_ref": finding, "category": "goal", "mode": mode}
		if err := json.NewEncoder(&log).Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 7 {
		finding := fmt.Sprintf("F-fixture-%d", i)
		emit(trace.StageDecisionFinding, finding, "warn", "warn", sid, at)
		emit(trace.StageDecisionNotice, finding, "", "model", sid, at)
		emit(trace.StageDecisionResponse, finding, "", "agent_changed_course", sid, at.Add(time.Second))
	}
	for _, thread := range []string{"worker-a", "worker-b"} {
		emit(trace.StageDecisionFinding, "W-shared-ref", "warn", "warn", thread, at)
		emit(trace.StageDecisionNotice, "W-shared-ref", "", "model", thread, at)
		emit(trace.StageDecisionResponse, "W-shared-ref", "", "agent_changed_course", thread, at.Add(time.Second))
	}
	emit(trace.StageDecisionFinding, pause.reviewID, "block", "block", sid, at)
	emit(trace.StageDecisionFinding, pause.askID, "ask_user", "ask", sid, at)
	if err := os.WriteFile(filepath.Join(traceDir, "trace-history.jsonl"), log.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	waiting := attentionItems(attentionDoc(t))
	for _, id := range []string{pause.reviewID, pause.askID} {
		if waiting[id+"@"+sid].ID != ref+":"+id {
			t.Fatalf("wrong identity for waiting human decision %s: %+v", id, waiting)
		}
	}
	if len(waiting) != 2 {
		t.Fatalf("advisory entered waiting: %+v", waiting)
	}
	if old := attentionDoc(t, "--state", "resolved"); old.TotalItems != 0 {
		t.Fatalf("legacy reader got advisory history: %+v", old)
	}
	if first := attentionDoc(t, "--state", "resolved", "--history"); first.TotalItems != 9 ||
		first.TotalGroups != 1 || first.Page.Total != 9 || first.Page.Pages != 2 || len(first.Groups) != 5 || first.HistorySnapshot == "" {
		t.Fatalf("first history page = %+v", first)
	}
	a, out, errOut := testApp(nil)
	if code := a.run([]string{"attention", "notifications", "--json"}); code != exitOK {
		t.Fatalf("notifications exit %d: %s", code, errOut)
	}
	var notifications attentionNotifications
	if err := json.Unmarshal(out.Bytes(), &notifications); err != nil {
		t.Fatal(err)
	}
	if len(notifications.Items) != 2 {
		t.Fatalf("advisories changed native approval notification feed: %+v", notifications)
	}

	if _, err := constraints.Update(pause.scope, func(s *constraints.State) error {
		response := constraints.ResolveDrift(s, constraints.DriftReply{SessionID: s.SessionID, QuestionID: pause.reviewID,
			GoalRevision: pause.revision, ExplicitID: true, Form: constraints.DriftAckOnce})
		if response.Status != constraints.DriftApplied {
			return fmt.Errorf("resolve drift = %+v", response)
		}
		_, err := constraints.AnswerAsk(s, pause.askID, constraints.AskStop, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first := attentionDoc(t, "--state", "resolved", "--history", "--as-of", time.Now().Add(time.Minute).Format(time.RFC3339))
	second := attentionDoc(t, "--state", "resolved", "--history", "--page", "2",
		"--as-of", first.AsOf.Format(time.RFC3339), "--history-snapshot", first.HistorySnapshot)
	if first.TotalItems != 11 || second.TotalItems != 11 || second.HistorySnapshot != first.HistorySnapshot || len(second.Groups) != 5 {
		t.Fatalf("history did not expose all rows: page1=%+v page2=%+v", first, second)
	}
	third := attentionDoc(t, "--state", "resolved", "--history", "--page", "3",
		"--as-of", first.AsOf.Format(time.RFC3339), "--history-snapshot", first.HistorySnapshot)
	items := map[string]attentionItem{}
	shared := 0
	for _, page := range []attentionView{first, second, third} {
		for _, group := range page.Groups {
			item := group.Items[0]
			if _, exists := items[item.ID]; exists {
				t.Fatalf("duplicate decision %s across pages", item.ID)
			}
			items[item.ID] = item
			if item.QuestionID == "W-shared-ref" {
				shared++
			}
		}
	}
	if shared != 2 || len(items) != 11 {
		t.Fatalf("lost subagent findings or page rows: shared=%d total=%d", shared, len(items))
	}
	for _, tc := range []struct{ id, outcome string }{{pause.reviewID, constraints.DriftAckOnce}, {pause.askID, constraints.DriftAckDecline}} {
		item := items[ref+":"+tc.id]
		if item.ID != ref+":"+tc.id || item.Outcome != tc.outcome || item.Actor != "human" || item.Action.Type != "open_session" || item.ActivityID == "" {
			t.Fatalf("resolved human decision = %+v", item)
		}
	}
	if after := attentionDoc(t); after.TotalItems != 0 {
		t.Fatalf("resolved human decisions still waiting: %+v", after)
	}
}
