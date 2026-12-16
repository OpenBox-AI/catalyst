package allow

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestMain(m *testing.M) { approvalsigtest.Main(m) }

func seal(t *testing.T, kind string, fields any) string {
	t.Helper()
	sig, err := approvalsig.Seal(kind, fields)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// A once grant written straight into the pending file, without the
// developer's signed reply, grants nothing: the retry is still blocked.
func TestForgedOnceGrantGrantsNothing(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	d := mustDecide(t, s, "sess", a)
	p, err := s.loadPending("sess")
	if err != nil {
		t.Fatal(err)
	}
	p.Entries[0].OnceUntil = time.Now().Add(time.Hour).UTC()
	p.Entries[0].OnceSig = "v1.forged"
	if err := s.savePending("sess", p); err != nil {
		t.Fatal(err)
	}
	if retry := mustDecide(t, s, "sess", a); retry.Outcome != OutcomeBlocked || retry.ID != d.ID {
		t.Fatalf("a forged once grant: %+v", retry)
	}
}

// An entry edited after the gate recorded it (here, to name another call)
// is absent: the developer's reply to its id is refused, and the edited
// call is blocked under a new id.
func TestEditedEntryIsRefusedAndAbsent(t *testing.T) {
	s := newStore(t)
	d := mustDecide(t, s, "sess", attempt(1))
	p, _ := s.loadPending("sess")
	p.Entries[0].Attempt = attempt(2).Attempt
	if err := s.savePending("sess", p); err != nil {
		t.Fatal(err)
	}
	line, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindOnce})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, "is not a pending safety block") && !strings.Contains(line, "could not be checked") {
		t.Fatalf("a reply to an edited entry: %q", line)
	}
	if retry := mustDecide(t, s, "sess", attempt(2)); retry.Outcome != OutcomeBlocked {
		t.Fatalf("the edited call: %+v", retry)
	}
}

// A granted entry copied into another session's pending file grants
// nothing there: the signature names the session it was given in.
func TestOnceGrantReplayedInAnotherSessionGrantsNothing(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	d := mustDecide(t, s, "sess-1", a)
	if _, err := s.Apply("sess-1", Reply{ID: d.ID, Kind: KindOnce}); err != nil {
		t.Fatal(err)
	}
	if got := mustDecide(t, s, "sess-1", a); got.Outcome != OutcomeAllowedOnce {
		t.Fatalf("the developer's grant: %+v", got)
	}
	raw, err := os.ReadFile(s.pendingPath("sess-1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.pendingPath("sess-2"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := mustDecide(t, s, "sess-2", a); got.Outcome != OutcomeBlocked {
		t.Fatalf("a grant replayed from another session: %+v", got)
	}
}

func TestExpiredOnceGrantGrantsNothing(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	s := newStore(t)
	s.Now = func() time.Time { return now }
	a := attempt(1)
	d := mustDecide(t, s, "sess", a)
	if _, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindOnce}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(OnceLifetime - time.Minute)
	if got := mustDecide(t, s, "sess", a); got.Outcome != OutcomeAllowedOnce {
		t.Fatalf("before expiry: %+v", got)
	}
	now = now.Add(2 * time.Minute)
	if got := mustDecide(t, s, "sess", a); got.Outcome != OutcomeBlocked || got.ID != d.ID {
		t.Fatalf("after expiry: %+v", got)
	}
}

// An always grant written into allow.json by hand grants nothing; the
// developer's own grant for the same call still does.
func TestForgedAlwaysGrantGrantsNothing(t *testing.T) {
	s := newStore(t)
	approvalsigtest.Confirmed(t, false)
	a := attempt(1)
	forged := grants{Version: FileVersion, Entries: []grant{{ProjectRoot: a.ProjectRoot, Tool: a.Tool, RuleID: a.RuleID,
		Fingerprint: a.Fingerprint, KeyID: a.KeyID, Reason: "forged", Created: time.Now().UTC(), Sig: "v1.forged"}}}
	if err := writeJSON(s.allowPath(), forged); err != nil {
		t.Fatal(err)
	}
	d := mustDecide(t, s, "sess", a)
	if d.Outcome != OutcomeBlocked {
		t.Fatalf("a forged always grant: %+v", d)
	}
	if _, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindAlways, Reason: "reviewed"}); err != nil {
		t.Fatal(err)
	}
	if got := mustDecide(t, s, "sess-2", a); got.Outcome != OutcomeAllowedAlways {
		t.Fatalf("the developer's grant, replacing the forged one: %+v", got)
	}
}

// A signed grant whose reason or rule is edited stops granting.
func TestEditedAlwaysGrantGrantsNothing(t *testing.T) {
	s := newStore(t)
	approvalsigtest.Confirmed(t, false)
	a := attempt(1)
	d := mustDecide(t, s, "sess", a)
	if _, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindAlways, Reason: "reviewed"}); err != nil {
		t.Fatal(err)
	}
	all, err := s.loadAllow()
	if err != nil {
		t.Fatal(err)
	}
	all.Entries[0].Fingerprint = strings.Repeat("0", 64)
	if err := writeJSON(s.allowPath(), all); err != nil {
		t.Fatal(err)
	}
	b := a
	b.Fingerprint = strings.Repeat("0", 64)
	if got := mustDecide(t, s, "sess-2", b); got.Outcome != OutcomeBlocked {
		t.Fatalf("an edited grant: %+v", got)
	}
}

// With the key store down, a reply is refused with the reason, nothing is
// recorded, and the call stays blocked; calls that need no grant are not
// this package's concern.
func TestKeyUnavailableFailsClosed(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	d := mustDecide(t, s, "sess", a)
	restore := approvalsigtest.Unavailable()
	defer restore()
	for _, r := range []Reply{{ID: d.ID, Kind: KindOnce}, {ID: d.ID, Kind: KindAlways, Reason: "reviewed"}} {
		line, err := s.Apply("sess", r)
		if err != nil || !strings.Contains(line, "unavailable") {
			t.Fatalf("Apply(%v) = %q, %v", r, line, err)
		}
	}
	if got := mustDecide(t, s, "sess", a); got.Outcome != OutcomeBlocked || got.ID != d.ID {
		t.Fatalf("with the key down: %+v", got)
	}
	restore()
	if got := mustDecide(t, s, "sess", a); got.ID != d.ID {
		t.Fatalf("the id survives the outage: %+v", got)
	}
}

// An allow file from before signing, or one the agent wrote in that
// format, grants nothing, and nothing ever signs it: the developer's next
// grant starts a new, signed file.
func TestUnsignedLegacyAllowFileGrantsNothing(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	legacy := map[string]any{"version": 1, "entries": []map[string]any{{"project_root": a.ProjectRoot, "tool": a.Tool,
		"rule_id": a.RuleID, "fingerprint": a.Fingerprint, "key_id": a.KeyID, "reason": "old", "created": "2026-11-01T00:00:00Z"}}}
	raw, _ := json.Marshal(legacy)
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.allowPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	d := mustDecide(t, s, "sess", a)
	if d.Outcome != OutcomeBlocked {
		t.Fatalf("a legacy grant: %+v", d)
	}
	approvalsigtest.Confirmed(t, false)
	if _, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindAlways, Reason: "reviewed"}); err != nil {
		t.Fatal(err)
	}
	all, err := s.loadAllow()
	if err != nil || all.Version != FileVersion || len(all.Entries) != 1 || all.Entries[0].Reason != "reviewed" {
		t.Fatalf("after the developer's grant: %+v, %v", all, err)
	}
}

// An always grant is lasting: a hook (no confirmer) gets NeedsConfirmation
// with the block's own summary and records nothing; a declined confirmation
// records nothing and says so; a confirmed one is asked once, for the call
// the entry names, and then grants.
func TestAlwaysNeedsTheDevelopersConfirmation(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	d := mustDecide(t, s, "sess", a)
	reply := Reply{ID: d.ID, Kind: KindAlways, Reason: "reviewed"}

	_, err := s.Apply("sess", reply)
	var need *approvalsig.NeedsConfirmation
	if !errors.As(err, &need) || need.Kind != sigAlways || need.Summary != "Allow always: "+a.Summary {
		t.Fatalf("Apply without a confirmer = %v, want NeedsConfirmation for %q", err, a.Summary)
	}
	if _, err := os.Stat(s.allowPath()); !os.IsNotExist(err) {
		t.Fatalf("an unconfirmed always grant wrote the allow file: %v", err)
	}
	if got := mustDecide(t, s, "sess-2", a); got.Outcome != OutcomeBlocked {
		t.Fatalf("after an unconfirmed always: %+v", got)
	}

	declined := approvalsigtest.Confirmed(t, true)
	line, err := s.Apply("sess", reply)
	if err != nil || !strings.Contains(line, "was not allowed") || !strings.Contains(line, "Nothing was recorded") {
		t.Fatalf("a declined always = %q, %v", line, err)
	}
	if _, err := os.Stat(s.allowPath()); !os.IsNotExist(err) {
		t.Fatalf("a declined always grant wrote the allow file: %v", err)
	}
	if got := declined.Seen(); len(got) != 1 {
		t.Fatalf("declined confirmer asked %v", got)
	}

	confirmed := approvalsigtest.Confirmed(t, false)
	if _, err := s.Apply("sess", reply); err != nil {
		t.Fatal(err)
	}
	if got, want := confirmed.Seen(), []string{sigAlways + ": Allow always: " + a.Summary}; !slices.Equal(got, want) {
		t.Fatalf("confirmer asked %q, want %q", got, want)
	}
	if got := mustDecide(t, s, "sess-2", a); got.Outcome != OutcomeAllowedAlways {
		t.Fatalf("after the confirmed always: %+v", got)
	}
}

// An id names the block it was shown: when the pending file is swapped so
// that S-1 names another call (the file removed and the other call blocked
// in its place), the developer's `allow S-1 always` is confirmed against
// the call S-1 now names, never the one they saw; and an entry whose
// summary is edited to read like the call they saw does not check.
func TestSwappedEntryConfirmsTheRealCall(t *testing.T) {
	s := newStore(t)
	shown, actual := attempt(1), attempt(2)
	actual.Fingerprint = strings.Repeat("e", 64)
	if d := mustDecide(t, s, "sess", shown); d.ID != "S-1" {
		t.Fatalf("the shown block: %+v", d)
	}
	if err := os.Remove(s.pendingPath("sess")); err != nil {
		t.Fatal(err)
	}
	if d := mustDecide(t, s, "sess", actual); d.ID != "S-1" {
		t.Fatalf("the swapped-in block: %+v", d)
	}

	asked := approvalsigtest.Confirmed(t, false)
	if _, err := s.Apply("sess", Reply{ID: "S-1", Kind: KindAlways, Reason: "I saw the other call"}); err != nil {
		t.Fatal(err)
	}
	if got, want := asked.Seen(), []string{sigAlways + ": Allow always: " + actual.Summary}; !slices.Equal(got, want) {
		t.Fatalf("the developer was asked %q, want the real call %q", got, want)
	}

	// Dressing the swapped entry up as the shown call breaks its signature.
	b := attempt(3)
	b.Fingerprint = strings.Repeat("d", 64)
	d := mustDecide(t, s, "sess", b)
	p, err := s.loadPending("sess")
	if err != nil {
		t.Fatal(err)
	}
	for i := range p.Entries {
		if "S-"+strconv.Itoa(p.Entries[i].ID) == d.ID {
			p.Entries[i].Summary = shown.Summary
		}
	}
	if err := s.savePending("sess", p); err != nil {
		t.Fatal(err)
	}
	line, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindAlways, Reason: "reviewed"})
	if err != nil || !strings.Contains(line, "could not be checked") {
		t.Fatalf("an entry with an edited summary = %q, %v", line, err)
	}
	if got := asked.Seen(); len(got) != 1 {
		t.Fatalf("an edited entry reached the confirmation: %q", got)
	}
}

// An id that was issued is not issued again in the session, even after its
// entry is gone (here dropped because it was edited).
func TestRemovedIDIsNotReissued(t *testing.T) {
	s := newStore(t)
	if d := mustDecide(t, s, "sess", attempt(1)); d.ID != "S-1" {
		t.Fatalf("first block: %+v", d)
	}
	p, err := s.loadPending("sess")
	if err != nil {
		t.Fatal(err)
	}
	p.Entries[0].RuleID = "edited"
	if err := s.savePending("sess", p); err != nil {
		t.Fatal(err)
	}
	if d := mustDecide(t, s, "sess", attempt(2)); d.ID != "S-2" {
		t.Fatalf("after S-1 was removed, the next block = %+v, want S-2", d)
	}
	got, err := s.loadPending("sess")
	if err != nil || len(got.Entries) != 1 || got.Issued != 2 {
		t.Fatalf("pending = %+v, %v; want only S-2, issued 2", got, err)
	}
}

// A pending file put back after the session ended does not revive its once
// grants: the end record voids every grant made before it. A grant made
// after the session resumes holds.
func TestRestoredPendingFileAfterSessionEndGrantsNothing(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	s := newStore(t)
	s.Now = func() time.Time { return now }
	a := attempt(1)
	d := mustDecide(t, s, "sess", a)
	if _, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindOnce}); err != nil {
		t.Fatal(err)
	}
	if got := mustDecide(t, s, "sess", a); got.Outcome != OutcomeAllowedOnce {
		t.Fatalf("the developer's once grant: %+v", got)
	}
	saved, err := os.ReadFile(s.pendingPath("sess"))
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := s.EndSession("sess"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := os.WriteFile(s.pendingPath("sess"), saved, 0o600); err != nil {
		t.Fatal(err)
	}
	got := mustDecide(t, s, "sess", a)
	if got.Outcome != OutcomeBlocked {
		t.Fatalf("a once grant restored after the session ended: %+v", got)
	}
	if _, err := s.Apply("sess", Reply{ID: got.ID, Kind: KindOnce}); err != nil {
		t.Fatal(err)
	}
	if got := mustDecide(t, s, "sess", a); got.Outcome != OutcomeAllowedOnce {
		t.Fatalf("a once grant made after the session resumed: %+v", got)
	}
}

// An end record past OnceLifetime voids nothing still live, and the next
// session end removes it; an unreadable one voids the session's grants.
func TestEndRecordsArePrunedAndFailClosed(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	s := newStore(t)
	s.Now = func() time.Time { return now }
	if err := s.EndSession("old"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(OnceLifetime + time.Minute)
	if err := s.EndSession("new"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.endedPath("old")); !os.IsNotExist(err) {
		t.Fatalf("an end record past OnceLifetime was kept: %v", err)
	}
	if _, err := os.Stat(s.endedPath("new")); err != nil {
		t.Fatalf("the new end record: %v", err)
	}

	a := attempt(1)
	d := mustDecide(t, s, "sess", a)
	if _, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindOnce}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.endedPath("sess"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if got := mustDecide(t, s, "sess", a); got.Outcome != OutcomeBlocked {
		t.Fatalf("with an unreadable end record: %+v", got)
	}
}

// The highest-issued id is not signed, so a pending file rewritten with it
// lowered can hold two signed entries under one id: the block the developer
// was shown, and an older one put back beside it. A reply to that id grants
// neither, the retry of either call is blocked under a fresh id, and the
// fresh id is answerable.
func TestReplyToAnIDTwoSignedEntriesShareGrantsNothing(t *testing.T) {
	s := newStore(t)
	old, shown := attempt(1), attempt(2)
	d := mustDecide(t, s, "sess", old)
	p, err := s.loadPending("sess")
	if err != nil {
		t.Fatal(err)
	}
	kept := p.Entries[0]
	if err := s.savePending("sess", pending{}); err != nil {
		t.Fatal(err)
	}
	if again := mustDecide(t, s, "sess", shown); again.ID != d.ID {
		t.Fatalf("the reissued id = %s, want %s", again.ID, d.ID)
	}
	p, _ = s.loadPending("sess")
	p.Entries = append([]entry{kept}, p.Entries...)
	if err := s.savePending("sess", p); err != nil {
		t.Fatal(err)
	}

	if _, ok := s.Find("sess", d.ID); ok {
		t.Fatalf("Find named one of two blocks under %s", d.ID)
	}
	line, err := s.Apply("sess", Reply{ID: d.ID, Kind: KindOnce})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, "names more than one block") {
		t.Fatalf("a reply to a shared id: %q", line)
	}
	p, _ = s.loadPending("sess")
	for _, e := range p.Entries {
		if e.OnceSig != "" {
			t.Fatalf("a reply to a shared id recorded a grant: %+v", e)
		}
	}
	for _, a := range []Attempt{old, shown} {
		if got := mustDecide(t, s, "sess", a); got.Outcome != OutcomeBlocked || got.ID == d.ID {
			t.Fatalf("a retry after the refused reply: %+v", got)
		}
	}
	fresh := mustDecide(t, s, "sess", shown)
	if _, err := s.Apply("sess", Reply{ID: fresh.ID, Kind: KindOnce}); err != nil {
		t.Fatal(err)
	}
	if got := mustDecide(t, s, "sess", shown); got.Outcome != OutcomeAllowedOnce {
		t.Fatalf("the fresh id's grant: %+v", got)
	}
}
