package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// A failed extraction is retried automatically a bounded number of times,
// each retry only once its growing delay has passed, and never by two hooks
// at once.
func TestFailedExtractionRetriesWithGrowingDelay(t *testing.T) {
	isolate(t)
	const sid = "sess-retry"
	at := time.Date(2026, 12, 6, 3, 0, 0, 0, time.UTC)
	pinClock(t, at)
	rev := mustQueue(t, sid, demoPrompt)
	if _, ok := ClaimExtractionRetry(sc(sid)); ok {
		t.Fatal("an extraction still in flight was retried")
	}
	recordError(sc(sid), rev, lms.CodeTimeout)
	if _, ok := ClaimExtractionRetry(sc(sid)); ok {
		t.Fatal("a retry started before its delay passed")
	}
	for i, delay := range extractionRetryDelays {
		pinClock(t, at.Add(delay))
		got, ok := ClaimExtractionRetry(sc(sid))
		if !ok || got != rev {
			t.Fatalf("retry %d after %v: rev=%d ok=%v", i+1, delay, got, ok)
		}
		if _, ok := ClaimExtractionRetry(sc(sid)); ok {
			t.Fatalf("retry %d was claimed twice", i+1)
		}
		s, _ := Load(sc(sid))
		if s.PendingExtraction.Retries != i+1 || !ExtractionFailed(s) {
			t.Fatalf("retry %d state: %+v", i+1, s.PendingExtraction)
		}
		// The retried child fails again: the next delay starts from now.
		at = at.Add(delay)
		recordError(sc(sid), rev, lms.CodeTimeout)
	}
	pinClock(t, at.Add(time.Hour))
	if _, ok := ClaimExtractionRetry(sc(sid)); ok {
		t.Fatalf("more than %d automatic retries", MaxExtractionRetries)
	}
	// The next prompt starts a fresh extraction with a fresh retry budget.
	mustQueue(t, sid, "now fix the API")
	s, _ := Load(sc(sid))
	if p := s.PendingExtraction; p.Retries != 0 || !p.RetryAfter.IsZero() || ExtractionFailed(s) {
		t.Fatalf("the new prompt inherited the retry state: %+v", p)
	}
}

// A reading that waits for its turn and then uses all of its time is still in
// flight. One that recorded nothing after that was stopped, so it is retried.
func TestExtractionIsInFlightUntilItsWaitAndReadingTimePass(t *testing.T) {
	isolate(t)
	const sid = "sess-stopped"
	at := time.Date(2026, 12, 6, 3, 0, 0, 0, time.UTC)
	pinClock(t, at)
	rev := mustQueue(t, sid, demoPrompt)
	pinClock(t, at.Add(lms.ExtractionWait+lms.ExtractionDeadline))
	if _, ok := ClaimExtractionRetry(sc(sid)); ok {
		t.Fatal("a reading within its limits was retried")
	}
	pinClock(t, at.Add(lms.ExtractionLimit+extractionGrace+time.Second))
	if got, ok := ClaimExtractionRetry(sc(sid)); !ok || got != rev {
		t.Fatalf("a stopped reading was not retried: rev=%d ok=%v", got, ok)
	}
}

// A retry that succeeds applies the prompt exactly as the first attempt
// would have.
func TestRetriedExtractionApplies(t *testing.T) {
	isolate(t)
	const sid = "sess-retry-applies"
	rev := mustQueue(t, sid, demoPrompt)
	recordError(sc(sid), rev, lms.CodeTimeout)
	pinClock(t, time.Now().Add(time.Minute))
	if _, ok := ClaimExtractionRetry(sc(sid)); !ok {
		t.Fatal("the due retry was not claimed")
	}
	if !ApplyExtraction(sc(sid), rev, demoResult(rev)) {
		t.Fatal("the retried extraction did not apply")
	}
	s, _ := Load(sc(sid))
	if s.PendingExtraction != nil || s.EffectiveGoal().Text != "rework the OpenBox login page" {
		t.Fatalf("state after the retry: pending=%+v goal=%q", s.PendingExtraction, s.EffectiveGoal().Text)
	}
}

// The retry fields are additive: state without them reads as no retry yet,
// and they are omitted until set.
func TestPendingRetryFieldsAreOptional(t *testing.T) {
	var p Pending
	if err := json.Unmarshal([]byte(`{"prompts":["x"],"to_revision":2,"last_error":"timeout"}`), &p); err != nil || p.Retries != 0 || !p.RetryAfter.IsZero() {
		t.Fatalf("older pending state: %+v, %v", p, err)
	}
	b, err := json.Marshal(Pending{Prompts: []string{"x"}, ToRevision: 2})
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	if _, ok := keys["retries"]; ok {
		t.Fatalf("unset retries serialized: %s", b)
	}
	if _, ok := keys["retry_after"]; ok {
		t.Fatalf("unset retry time serialized: %s", b)
	}
}

func TestUnreadRestrictionsKeepTheDevelopersStatedLimits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prompts []string
		want    []string
	}{
		{"split clauses", []string{demoPrompt}, []string{"Rework the OpenBox login page to follow the OpenBox Design System", "Do not make any changes on example-backend", "only work on frontend code"}},
		{"no restriction", []string{"Rework the login page. Add a footer link."}, nil},
		{"plan data is not the developer's", []string{"Implement the plan.\n\n" + SelectedPlanPreamble + "\nNever touch the billing service."}, nil},
		{"across prompts", []string{"Fix the API.", "Avoid editing the migrations folder."}, []string{"Avoid editing the migrations folder."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UnreadRestrictions(tc.prompts); !slices.Equal(got, tc.want) {
				t.Fatalf("UnreadRestrictions = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUnreadRestrictionsKeepTheNewestWithinTheBound(t *testing.T) {
	var prompts []string
	for _, area := range []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet"} {
		prompts = append(prompts, "Never edit the "+area+" module.")
	}
	got := UnreadRestrictions(prompts)
	if len(got) != maxUnreadRestrictions || got[0] != "Never edit the charlie module." || got[len(got)-1] != "Never edit the juliet module." {
		t.Fatalf("bounded restrictions = %q", got)
	}
}

// A state file an older engine wrote has no retry count and no hold count:
// it loads as no retry yet and no repeated hold. A state carrying both loads
// and updates; the state is decoded leniently, which is what lets an older
// engine read ours and drop the counts it does not know.
func TestRetryAndHoldCountsStateCompatibility(t *testing.T) {
	isolate(t)
	fixture, err := os.ReadFile(filepath.Join("testdata", "state", "accepted-goal-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(fixture, &fields); err != nil {
		t.Fatal(err)
	}
	fields["pending_extraction"] = json.RawMessage(`{"prompts":["fix the API"],"to_revision":4,"last_error":"timeout"}`)
	fields["personal_warn"] = json.RawMessage(`[{"reference":"F-000000000000000000000001","findings":[],"thread":"t","context":"c","basis":"b","action":"a","findings_key":"k","native_id":"n","expires":"2026-12-06T03:00:00Z"}]`)
	older, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	scope := scopeIn(t.TempDir(), "older-engine-counts")
	writeRawState(t, scope, older)
	s, err := Load(scope)
	if err != nil || s.Recovery != nil || s.PendingExtraction == nil || s.PendingExtraction.Retries != 0 || len(s.PersonalWarn) != 1 || s.PersonalWarn[0].Holds != 0 {
		t.Fatalf("older state: %v %+v %+v %+v", err, s.Recovery, s.PendingExtraction, s.PersonalWarn)
	}
	fields["pending_extraction"] = json.RawMessage(`{"prompts":["fix the API"],"to_revision":4,"last_error":"timeout","retries":2,"retry_after":"2026-12-06T03:00:30Z"}`)
	fields["personal_warn"] = json.RawMessage(`[{"reference":"F-000000000000000000000001","findings":[],"thread":"t","context":"c","basis":"b","action":"a","findings_key":"k","native_id":"n","expires":"2026-12-06T03:00:00Z","holds":2}]`)
	fields["a_field_from_a_later_engine"] = json.RawMessage(`{"x":1}`)
	newer, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	scope = scopeIn(t.TempDir(), "later-engine-counts")
	writeRawState(t, scope, newer)
	s, err = Load(scope)
	if err != nil || s.Recovery != nil || s.PendingExtraction.Retries != 2 || s.PersonalWarn[0].Holds != 2 || s.EffectiveGoal().Text != "rework the login page" {
		t.Fatalf("newer state: %v %+v %+v %+v", err, s.Recovery, s.PendingExtraction, s.PersonalWarn)
	}
	s, err = Update(scope, func(s *State) error { s.PendingExtraction.Retries = 3; return nil })
	if err != nil || s.PendingExtraction.Retries != 3 || s.PersonalWarn[0].Holds != 2 {
		t.Fatalf("update: %v %+v", err, s.PendingExtraction)
	}
}
