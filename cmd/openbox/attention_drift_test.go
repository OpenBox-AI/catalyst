package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// driftPause is one goal-drift pause seeded in a session: a drift review
// (D-) or a semantic goal ask (Q-).
type driftPause struct {
	scope    constraints.Scope
	reviewID string
	askID    string
	revision int
}

// seedDriftPauses opens, in a providerName session, one drift review and
// one goal ask about different actions, both waiting.
func seedDriftPauses(t *testing.T, providerName, sid string, at time.Time) driftPause {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	scope, err := hookflow.GoalScopeFor(providerName, sid, root)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := constraints.QueuePrompt(scope, "Rework the login page and keep billing unchanged.")
	if err != nil {
		t.Fatal(err)
	}
	if !constraints.ApplyExtraction(scope, revision, lms.ExtractResult{Revision: revision, Op: lms.GoalReplace, Goal: "rework the login page"}) {
		t.Fatal("seed extraction not applied")
	}
	pause := driftPause{scope: scope, reviewID: fmt.Sprintf("D-%016X", len(sid)*7919+int(at.Unix()%100000))}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		pause.revision = s.EffectiveGoal().Revision
		s.Drift.PendingQuestions = append(s.Drift.PendingQuestions, constraints.DriftPending{
			ID: pause.reviewID, Question: "Include billing/invoice.go in the login task?", At: at,
			Result: constraints.DriftResult{Active: true, Unavailable: true, GoalRevision: pause.revision, Segment: s.Drift.Segment,
				DecisionRevision: s.Drift.DecisionRevision, ActionKey: "review-" + sid,
				Signals: []constraints.DriftSignal{{Kind: constraints.SignalOutsideArea, Path: "billing/invoice.go", Dir: "billing"}}},
		})
		ask := constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "goal", RuleRevisionUID: strconv.Itoa(pause.revision),
			Label: "Goal drift", Method: constraints.MethodAlignmentGoal, Path: "billing/ledger.go", Fingerprint: "ask-" + sid,
			InputDigest: "in-" + sid, Reason: "ledger.go is outside the login goal"}, at.Add(-time.Minute))
		pause.askID = ask.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return pause
}

func attentionDoc(t *testing.T, args ...string) attentionView {
	t.Helper()
	a, out, errb := testApp(nil)
	if code := a.run(append([]string{"attention", "--json"}, args...)); code != exitOK {
		t.Fatalf("attention %v exit %d: %s", args, code, errb)
	}
	var doc attentionView
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// resolvedDoc reads the resolved list as of a minute from now: a page's
// snapshot time is whole seconds, so what was resolved this second shows
// on the next read.
func resolvedDoc(t *testing.T) attentionView {
	t.Helper()
	return attentionDoc(t, "--state", "resolved", "--as-of", time.Now().UTC().Add(time.Minute).Format(time.RFC3339))
}

func attentionItems(doc attentionView) map[string]attentionItem {
	items := map[string]attentionItem{}
	for _, g := range doc.Groups {
		for _, item := range g.Items {
			items[item.QuestionID+"@"+g.SessionID] = item
		}
	}
	return items
}

// canConfirmOnThisMac makes outOfBandConfirmCapable true, as on a Mac with
// the pinned helper in the administrator-owned engine folder.
func canConfirmOnThisMac(t *testing.T) {
	t.Helper()
	onMac(t, "27.0", t.TempDir())
	writeHelper(t, filepath.Join(adminHelperDir(t), confirm.Binary), "exit 0")
	confirm.HelperCDHash = strings.Repeat("a", 40)
}

// Decisions lists both shapes of drift pause, for every provider, as
// "drift"; a drift review is allowed once here only when this Mac can show
// the signed confirmation, and a goal ask is answered in its own session.
func TestAttentionListsDriftPausesForEveryProvider(t *testing.T) {
	isolateHome(t)
	at := time.Now().UTC().Add(-time.Hour).Round(time.Second)
	pauses := map[string]driftPause{}
	for i, p := range []string{"claude-code", "codex", "muse"} {
		pauses[p] = seedDriftPauses(t, p, "drift-"+p, at.Add(time.Duration(i)*time.Minute))
	}
	for _, capable := range []bool{false, true} {
		t.Run(fmt.Sprintf("confirm capable %v", capable), func(t *testing.T) {
			if capable {
				canConfirmOnThisMac(t)
			}
			doc := attentionDoc(t)
			if doc.TotalGroups != 3 || doc.TotalItems != 6 {
				t.Fatalf("attention = %d groups, %d items", doc.TotalGroups, doc.TotalItems)
			}
			for _, g := range doc.Groups {
				pause := pauses[g.Provider]
				if g.Kind != decisionKindDrift || len(g.Items) != 2 || doc.ProviderCounts[g.Provider] != 2 {
					t.Fatalf("%s group = %+v", g.Provider, g)
				}
				for _, item := range g.Items {
					if item.Kind != decisionKindDrift || item.Summary != "Goal drift" || item.Outcome != "" || !item.ResolvedAt.IsZero() {
						t.Fatalf("%s item = %+v", g.Provider, item)
					}
					switch item.QuestionID {
					case pause.reviewID:
						want := attentionAction{Type: "open_session", SessionRef: g.SessionRef}
						if capable {
							want = attentionAction{Type: "allow_drift_once", SessionRef: g.SessionRef, QuestionID: pause.reviewID, GoalRevision: pause.revision}
						}
						if item.Action != want || item.Target != "billing/invoice.go" || !strings.Contains(item.Reason, "invoice.go") {
							t.Fatalf("%s review = %+v, want action %+v", g.Provider, item, want)
						}
					case pause.askID:
						if item.Action.Type != "open_session" || item.Target != "billing/ledger.go" {
							t.Fatalf("%s goal ask = %+v", g.Provider, item)
						}
					default:
						t.Fatalf("%s unexpected item %+v", g.Provider, item)
					}
				}
			}
		})
	}
}

// Once a pause is resolved, by any route, it leaves the waiting list and
// the resolved list shows it with its question, paths, outcome and time.
func TestAttentionMovesResolvedDecisionsToResolved(t *testing.T) {
	// The developer confirmed each lasting answer out of band.
	approvalsigtest.Confirmed(t, false)
	answer := func(form string) func(*testing.T, driftPause) {
		return func(t *testing.T, p driftPause) {
			if _, err := constraints.Update(p.scope, func(s *constraints.State) error {
				out := constraints.ResolveDrift(s, constraints.DriftReply{SessionID: s.SessionID, QuestionID: p.reviewID,
					ExplicitID: true, GoalRevision: p.revision, Form: form})
				if out.Status != constraints.DriftApplied {
					return fmt.Errorf("resolve: %+v", out)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name    string
		resolve func(*testing.T, driftPause)
		outcome string
		askToo  bool // the goal ask closes the same way
	}{
		{"allowed once in chat", answer(constraints.DriftAckOnce), constraints.DriftAckOnce, false},
		{"marked wrong in chat", answer(constraints.DriftAckWrong), constraints.DriftAckWrong, false},
		{"declined in chat", answer(constraints.DriftAckDecline), constraints.DriftAckDecline, false},
		{"allowed once from Decisions or Goal & Rules", func(t *testing.T, p driftPause) {
			approveDesktopDrift(t, func(io.Writer, string) error { return nil })
			ref := "sref1_" + p.scope.Key()
			a, _, errb := testApp(nil)
			if code := a.run([]string{"session", "drift", "allow-once", "--session-ref", ref,
				"--goal-revision", strconv.Itoa(p.revision), p.reviewID}); code != exitOK {
				t.Fatalf("allow-once exit %d: %s", code, errb)
			}
		}, constraints.DriftAckOnce, false},
		{"session ended", func(t *testing.T, p driftPause) {
			if err := constraints.Seal(p.scope, "session end"); err != nil {
				t.Fatal(err)
			}
		}, decisionClosedSessionEnded, true},
		{"goal changed", func(t *testing.T, p driftPause) {
			if _, err := constraints.Update(p.scope, func(s *constraints.State) error {
				constraints.SetGoal(s, "Rework the billing page instead")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}, constraints.DriftClosedGoalChanged, true},
		{"goal complete", func(t *testing.T, p driftPause) {
			rev, err := constraints.QueuePrompt(p.scope, "That's done, thanks.")
			if err != nil {
				t.Fatal(err)
			}
			if !constraints.ApplyExtraction(p.scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalComplete}) {
				t.Fatal("completion not applied")
			}
		}, constraints.DriftClosedGoalComplete, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHome(t)
			asked := time.Now().UTC().Add(-time.Hour).Round(time.Second)
			p := seedDriftPauses(t, "claude-code", "resolve-route", asked)
			before := time.Now().UTC().Add(-time.Second)
			tc.resolve(t, p)

			waiting := attentionItems(attentionDoc(t))
			resolved := attentionItems(resolvedDoc(t))
			sid := "resolve-route"
			if _, ok := waiting[p.reviewID+"@"+sid]; ok {
				t.Fatalf("resolved review still waiting: %+v", waiting)
			}
			got, ok := resolved[p.reviewID+"@"+sid]
			if !ok || got.Outcome != tc.outcome || got.ResolvedAt.Before(before) || got.Kind != decisionKindDrift ||
				!strings.Contains(got.Reason, "invoice.go") || len(got.Paths) != 1 || got.Paths[0] != "billing/invoice.go" ||
				!got.AskedAt.Equal(asked) || got.Action.Type != "open_session" {
				t.Fatalf("resolved review = %+v (found %v), want outcome %s", got, ok, tc.outcome)
			}
			_, askWaiting := waiting[p.askID+"@"+sid]
			ask, askResolved := resolved[p.askID+"@"+sid]
			if tc.askToo != askResolved || askWaiting == askResolved || (askResolved && ask.Outcome != tc.outcome) {
				t.Fatalf("goal ask waiting %v resolved %+v, want resolved %v", askWaiting, ask, tc.askToo)
			}
		})
	}
}

// A rule decision gets the same Resolved list: answered from the desktop,
// it moves there labelled with the answer.
func TestAttentionResolvedListsAnsweredRuleDecisions(t *testing.T) {
	isolateHome(t)
	at := time.Now().UTC().Add(-time.Hour).Round(time.Second)
	seedAttentionAsks(t, "rule-resolved", 2, at)
	doc := attentionDoc(t)
	if doc.TotalItems != 2 {
		t.Fatalf("waiting = %+v", doc)
	}
	ref := doc.Groups[0].SessionRef
	a, _, _ := testApp(nil)
	if code := a.run([]string{"session", "answer", "--session-ref", ref, "--reason=   ", "Q-1", "continue"}); code == exitOK {
		t.Fatal("an empty reason was accepted")
	}
	if doc := attentionDoc(t); doc.TotalItems != 2 {
		t.Fatalf("an empty reason resolved the question: %+v", doc)
	}
	t.Setenv("OPENBOX_CONTENT_CAPTURE", "true")
	for id, verdict := range map[string]string{"Q-1": "continue", "Q-2": "stop"} {
		a, _, errb := testApp(nil)
		if code := a.run([]string{"session", "answer", "--session-ref", ref, "--reason=Reviewed the rule and chose " + verdict, id, verdict}); code != exitOK {
			t.Fatalf("answer %s exit %d: %s", id, code, errb)
		}
	}
	if doc := attentionDoc(t); doc.TotalItems != 0 {
		t.Fatalf("answered rule asks still waiting: %+v", doc)
	}
	resolved := attentionItems(resolvedDoc(t))
	if got := resolved["Q-1@rule-resolved"]; got.Outcome != constraints.DriftAckOnce || got.ResolvedAt.IsZero() || got.Action.Type != "open_session" || got.DecisionReason != "Reviewed the rule and chose continue" {
		t.Fatalf("continue = %+v", got)
	}
	if got := resolved["Q-2@rule-resolved"]; got.Outcome != constraints.DriftAckDecline || got.Kind != "judged" || got.DecisionReason != "Reviewed the rule and chose stop" {
		t.Fatalf("stop = %+v", got)
	}
}

// Both answers work in one click: the app sends no reason, and none is asked for.
func TestAttentionAnswersNeedNoReason(t *testing.T) {
	isolateHome(t)
	seedAttentionAsks(t, "rule-one-click", 2, time.Now().UTC().Add(-time.Hour).Round(time.Second))
	ref := attentionDoc(t).Groups[0].SessionRef
	for id, verdict := range map[string]string{"Q-1": "continue", "Q-2": "stop"} {
		a, _, errb := testApp(nil)
		if code := a.run([]string{"session", "answer", "--session-ref", ref, id, verdict}); code != exitOK {
			t.Fatalf("answer %s exit %d: %s", id, code, errb)
		}
	}
	if doc := attentionDoc(t); doc.TotalItems != 0 {
		t.Fatalf("answered asks still waiting: %+v", doc)
	}
	resolved := attentionItems(resolvedDoc(t))
	if resolved["Q-1@rule-one-click"].Outcome != constraints.DriftAckOnce || resolved["Q-2@rule-one-click"].Outcome != constraints.DriftAckDecline {
		t.Fatalf("resolved = %+v", resolved)
	}
}

func notificationBatch(t *testing.T, after string) attentionNotifications {
	t.Helper()
	args := []string{"attention", "notifications", "--json"}
	if after != "" {
		args = append(args, "--after", after)
	}
	a, out, errb := testApp(nil)
	if code := a.run(args); code != exitOK {
		t.Fatalf("notifications exit %d: %s", code, errb)
	}
	var doc attentionNotifications
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// The decision notifier hears of a drift pause once while it waits, its
// cursor carries a D- id, and a resolved pause never notifies.
func TestAttentionNotificationsEmitDriftOnceWhileWaiting(t *testing.T) {
	isolateHome(t)
	at := time.Now().UTC().Add(-time.Hour).Round(time.Second)
	p := seedDriftPauses(t, "codex", "notify-drift", at)

	first := notificationBatch(t, "")
	ids := []string{}
	for _, item := range first.Items {
		ids = append(ids, item.QuestionID)
	}
	if !slices.Contains(ids, p.reviewID) || !slices.Contains(ids, p.askID) || len(ids) != 2 {
		t.Fatalf("first batch = %v", ids)
	}
	if last := first.Items[len(first.Items)-1]; last.QuestionID != p.reviewID {
		t.Fatalf("newest item = %+v, want the review", last)
	}
	cursor, err := decodeAttentionCursor(first.NextAfter)
	if err != nil || cursor.QuestionID != p.reviewID {
		t.Fatalf("cursor %q decoded to %+v, %v", first.NextAfter, cursor, err)
	}
	if again := notificationBatch(t, first.NextAfter); len(again.Items) != 0 {
		t.Fatalf("drift notified twice: %+v", again.Items)
	}

	if _, err := constraints.Update(p.scope, func(s *constraints.State) error {
		constraints.ResolveDrift(s, constraints.DriftReply{SessionID: s.SessionID, QuestionID: p.reviewID, ExplicitID: true,
			GoalRevision: p.revision, Form: constraints.DriftAckOnce})
		_, err := constraints.AnswerAsk(s, p.askID, constraints.AskStop, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if fresh := notificationBatch(t, ""); len(fresh.Items) != 0 {
		t.Fatalf("resolved decisions notified: %+v", fresh.Items)
	}
}

// status, attention and its notifications read one helper, so they agree
// on what is waiting: rule asks, goal asks and drift reviews alike.
func TestStatusAttentionAndNotificationsAgreeOnWaiting(t *testing.T) {
	isolateHome(t)
	at := time.Now().UTC().Add(-time.Hour).Round(time.Second)
	seedDriftPauses(t, "claude-code", "agree-drift", at)
	seedProviderAttentionAsks(t, "muse", "agree-rule", 1, at.Add(-time.Minute))
	sealed := seedDriftPauses(t, "codex", "agree-sealed", at)
	if err := constraints.Seal(sealed.scope, "session end"); err != nil {
		t.Fatal(err)
	}

	doc := attentionDoc(t)
	fromAttention := []string{}
	refs := map[string]string{}
	for _, g := range doc.Groups {
		refs[g.SessionRef] = g.SessionID
		if g.RemainingItems != 0 {
			t.Fatalf("fixture outgrew a group preview: %+v", g)
		}
		for _, item := range g.Items {
			fromAttention = append(fromAttention, g.SessionID+"/"+item.QuestionID)
		}
	}
	fromNotifications := []string{}
	for _, item := range notificationBatch(t, "").Items {
		fromNotifications = append(fromNotifications, refs[item.SessionRef]+"/"+item.QuestionID)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("status exit %d: %s", code, errb)
	}
	var status statusView
	if err := json.Unmarshal(out.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	fromStatus := []string{}
	for _, q := range status.Questions {
		fromStatus = append(fromStatus, q.SessionID+"/"+q.ID)
	}
	slices.Sort(fromAttention)
	slices.Sort(fromNotifications)
	slices.Sort(fromStatus)
	if len(fromAttention) != 3 || !slices.Equal(fromAttention, fromStatus) || !slices.Equal(fromAttention, fromNotifications) {
		t.Fatalf("waiting sets differ:\nattention     %v\nstatus        %v\nnotifications %v", fromAttention, fromStatus, fromNotifications)
	}
}
