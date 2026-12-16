package constraints

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The first prompt is kept once, capped, and the next prompts leave it be.
func TestQueuePromptKeepsTheFirstPromptOnly(t *testing.T) {
	var s State
	queuePrompt(&s, "  Fix the login page.  ")
	queuePrompt(&s, "Now also tidy billing.")
	if s.FirstPrompt != "Fix the login page." {
		t.Fatalf("FirstPrompt = %q", s.FirstPrompt)
	}
	var long State
	queuePrompt(&long, strings.Repeat("é", MaxFirstPromptBytes))
	if len(long.FirstPrompt) > MaxFirstPromptBytes || !strings.HasPrefix(long.FirstPrompt, "é") {
		t.Fatalf("the first prompt was not capped on a rune: %d bytes", len(long.FirstPrompt))
	}
}

// The first message is part of what the verdict was made from, so a changed
// one is judged again, and it is dropped from the stored judgement once the
// verdict is delivered.
func TestFirstMessageIsInTheCacheKeyAndDroppedOnDelivery(t *testing.T) {
	req := BatchRequest{Action: "a", Goal: "Fix login", Changing: true, Fingerprint: "fp"}
	other := req
	other.FirstMessage = "Fix login and billing"
	if verdictKey("", lms.Selection{}, req) == verdictKey("", lms.Selection{}, other) {
		t.Fatal("a changed first message was answered from the cache")
	}
	s := State{PostJudgements: []PostJudgement{{ID: "j", Request: other, Status: PostJudgeDone}}}
	MarkPostJudgementDelivered(&s, "j")
	if got := s.PostJudgements[0].Request.FirstMessage; got != "" {
		t.Fatalf("the first message stayed after delivery: %q", got)
	}
}

// The first prompt goes to the judge only while the goal is still the one it
// produced: narrowing it, replacing it or setting one by hand makes it stale.
func TestFirstMessageIsSentOnlyWhileTheGoalIsTheOneItProduced(t *testing.T) {
	var s State
	queuePrompt(&s, "Fix the login page and tidy billing.")
	s.Extracted.Goal = Goal{Text: "Fix the login page and tidy billing", Source: SourceExtracted, Status: GoalActive, Revision: 1}
	// The first extraction applies.
	s.FirstGoal = goalFingerprint(s.Extracted.Goal)
	if got := s.FirstMessageForGoal(); got != "Fix the login page and tidy billing." {
		t.Fatalf("the goal it produced: %q", got)
	}
	// A later prompt keeps the goal: the first request still stands.
	queuePrompt(&s, "ok go")
	if s.FirstMessageForGoal() == "" {
		t.Fatal("a prompt that kept the goal made the first message stale")
	}
	// The developer narrows it.
	s.Extracted.Goal.Text, s.Extracted.Goal.Revision = "Fix the login page only", 2
	if got := s.FirstMessageForGoal(); got != "" {
		t.Fatalf("a narrowed goal still sends the first message: %q", got)
	}
	// A goal set by hand never does, even with the same words.
	s.Extracted.Goal = Goal{Text: "Fix the login page and tidy billing", Source: SourceCLI, Status: GoalActive, Revision: 3}
	if s.FirstMessageForGoal() != "" {
		t.Fatal("a goal set by the developer sends the first message")
	}
	// And before any extraction there is no goal to tie it to.
	var fresh State
	queuePrompt(&fresh, "Fix it.")
	if fresh.FirstMessageForGoal() != "" {
		t.Fatal("a first message with no goal yet was sent")
	}
}

// Through the real extraction path: the first applied goal is tied to the
// first prompt, a later replacement of the goal breaks the tie.
func TestFirstGoalIsTiedByTheFirstExtractionAndBrokenByANarrowerGoal(t *testing.T) {
	isolate(t)
	const sid = "sess-first-goal"
	rev := mustQueue(t, sid, "Fix the login page and tidy billing.")
	if !ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "Fix the login page and tidy billing"}) {
		t.Fatal("first extraction was not applied")
	}
	s, _ := Load(sc(sid))
	if got := s.FirstMessageForGoal(); got != "Fix the login page and tidy billing." {
		t.Fatalf("the first message is not sent for the goal it produced: %q", got)
	}
	rev = mustQueue(t, sid, "Actually, only the login page.")
	if !ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "Fix the login page only"}) {
		t.Fatal("second extraction was not applied")
	}
	s, _ = Load(sc(sid))
	if got := s.FirstMessageForGoal(); got != "" {
		t.Fatalf("the first message is still sent after the developer narrowed the goal: %q", got)
	}
	if s.FirstPrompt == "" {
		t.Fatal("the first prompt itself was dropped")
	}
}
