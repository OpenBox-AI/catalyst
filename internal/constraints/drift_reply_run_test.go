package constraints

import (
	"strings"
	"testing"
	"time"
)

// A reply that names no question answers only a question asked in the
// current run, the pause the developer is looking at. A question left open
// from an earlier run is never approved by it, even when it is the only one
// open, stays open, and still takes a reply that names it. With two open in
// this run a bare reply answers neither and names each by its label.
func TestUnreferencedDriftReplyAnswersOnlyThisRunsQuestion(t *testing.T) {
	s := State{SessionID: "run-scoped"}
	SetGoal(&s, "Keep changes scoped")
	start := time.Now().UTC().Round(0)
	open := func(key string, at time.Time) DriftPending {
		t.Helper()
		r := DecideDrift(s, nil, DriftConfig{}, key, Attempt{})
		r.Active, r.Unavailable = true, true
		p := CommitDrift(&s, r, true, "Question for "+key, at)
		if p == nil {
			t.Fatalf("no question for %s", key)
		}
		return *p
	}
	old := open("earlier-action", start)

	// The developer's next prompt starts a new run; the question it left
	// open is still the only one, and a bare reply does not answer it.
	pinClock(t, start.Add(time.Minute))
	StartRun(&s, "now do something else")
	reply := DriftReply{SessionID: s.SessionID, GoalRevision: s.EffectiveGoal().Revision, Form: DriftAckOnce,
		EventID: "prompt-2", Fingerprint: DriftReplyFingerprint("Allow once"), Reason: "go ahead"}
	out := ResolveDrift(&s, reply)
	if out.Status != DriftAmbiguous {
		t.Fatalf("an unreferenced reply answered an earlier run's question: %+v", out)
	}
	if !strings.Contains(out.Line, driftActionLabel(old)) {
		t.Fatalf("the refusal does not name the earlier action: %q", out.Line)
	}
	// Nor can an interpreter's pick, which is not the developer naming it.
	picked := reply
	picked.QuestionID, picked.EventID = old.ID, "prompt-3"
	if out := ResolveDrift(&s, picked); out.Status != DriftAmbiguous {
		t.Fatalf("an inferred pick answered an earlier run's question: %+v", out)
	}
	if onceIndex(s, old.Result.ActionKey) >= 0 || len(PendingDriftQuestions(s)) != 1 {
		t.Fatalf("the earlier question was approved or dropped: %+v", s.Drift)
	}

	// The pause of this run is the one an unreferenced reply answers.
	current := open("latest-action", start.Add(2*time.Minute))
	reply.EventID = "prompt-4"
	if out := ResolveDrift(&s, reply); out.Status != DriftApplied || out.QuestionID != current.ID {
		t.Fatalf("the reply did not answer this run's question: %+v", out)
	}
	if onceIndex(s, old.Result.ActionKey) >= 0 || onceIndex(s, current.Result.ActionKey) < 0 {
		t.Fatalf("the grant went to the wrong action: %+v", s.Drift.Confirmations)
	}

	// Two open in this run: a bare reply answers neither and names both.
	first := open("first-action", start.Add(3*time.Minute))
	second := open("second-action", start.Add(4*time.Minute))
	reply.EventID, reply.Fingerprint, reply.Form = "prompt-5", DriftReplyFingerprint("No"), DriftAckDecline
	out = ResolveDrift(&s, reply)
	if out.Status != DriftAmbiguous || len(out.Open) != 2 {
		t.Fatalf("a bare reply with two questions open was not refused: %+v", out)
	}
	for _, p := range []DriftPending{first, second} {
		if !strings.Contains(out.Line, driftActionLabel(p)) {
			t.Fatalf("the refusal does not name %s: %q", driftActionLabel(p), out.Line)
		}
	}

	// Named explicitly, the earlier question can still be answered.
	named := DriftReply{SessionID: s.SessionID, QuestionID: old.ID, ExplicitID: true, GoalRevision: s.EffectiveGoal().Revision,
		Form: DriftAckOnce, EventID: "prompt-6", Fingerprint: DriftReplyFingerprint(old.ID + " Allow once"), Reason: "that one too"}
	if out := ResolveDrift(&s, named); out.Status != DriftApplied || out.QuestionID != old.ID {
		t.Fatalf("a reply naming the earlier question was refused: %+v", out)
	}
	if onceIndex(s, second.Result.ActionKey) >= 0 {
		t.Fatalf("another action was approved: %+v", s.Drift.Confirmations)
	}
}
