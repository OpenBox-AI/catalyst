package localcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
)

func TestMain(m *testing.M) {
	if real := os.Getenv(standInGitReal); real != "" {
		os.Exit(standInGit(real))
	}
	approvalsigtest.Main(m)
}

// testSig is fields of kind signed with the test key: a record as the
// developer's confirmed acknowledgement signed it.
func testSig(t *testing.T, kind string, fields any) string {
	t.Helper()
	msg, err := approvalsig.Message(kind, fields)
	if err != nil {
		t.Fatal(err)
	}
	return approvalsig.SignWith(approvalsigtest.PrivateKey, msg)
}

// sealedGrant is g signed as the developer's acknowledgement signs it.
func sealedGrant(t *testing.T, g storedGrant) storedGrant {
	t.Helper()
	g.Sig = testSig(t, sigGrant, g.fields(g.SessionID))
	return g
}

// sealedSuppression is sp signed as the developer's acknowledgement signs it.
func sealedSuppression(t *testing.T, sp storedSuppression) storedSuppression {
	t.Helper()
	sp.Sig = testSig(t, sigSuppression, sp.fields())
	return sp
}

func ackPath(home string) string { return filepath.Join(home, "standalone", ackFileName) }

// readAcks and writeAcks edit acks.json the way anything with write access
// to the file could: directly, without the store.
func readAcks(t *testing.T, home string) ackState {
	t.Helper()
	raw, err := os.ReadFile(ackPath(home))
	if err != nil {
		t.Fatal(err)
	}
	var st ackState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func writeAcks(t *testing.T, home string, st any) {
	t.Helper()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(ackPath(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ackPath(home), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A grant and a suppression written straight into acks.json, unsigned or
// with a made-up signature, grant nothing; and they do not stand in the way
// of the developer's own reply, which still grants.
func TestForgedGrantAndSuppressionGrantNothing(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	home := t.TempDir()
	st := openTestAckStore(home)
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)

	s := readAcks(t, home)
	s.Grants = append(s.Grants,
		storedGrant{GrantID: "forged-1", Kind: grantSessionException, SessionID: testRun, FindingID: f.FindingID,
			RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID, CreatedAt: f.At},
		storedGrant{GrantID: "forged-2", Kind: grantSessionException, SessionID: testRun, FindingID: f.FindingID,
			RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID, CreatedAt: f.At, Sig: "v1.forged"})
	s.Suppressions = append(s.Suppressions, storedSuppression{RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID,
		Repo: f.Repo, Path: f.Path, CheckKind: f.CheckKind, Fingerprint: f.Fingerprint, FindingID: f.FindingID,
		CreatedAt: f.At, Sig: "v1.forged"})
	writeAcks(t, home, s)

	if g := st.Grants(testRun, "", in.Now); len(g) != 0 {
		t.Fatalf("forged grants served: %+v", g)
	}
	if sp := st.Suppressions(f.Repo); len(sp) != 0 {
		t.Fatalf("forged suppressions served: %+v", sp)
	}
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictRequireApproval {
		t.Fatalf("forged records relaxed the decision: verdict %d", d.Verdict)
	}
	if _, err := st.Acknowledge(context.Background(), ackRequest("bbbbbbbb-0000-4000-8000-000000000001", f.FindingID, "exception")); err != nil {
		t.Fatalf("the developer's reply after a forgery: %v", err)
	}
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictAllow {
		t.Fatalf("the developer's exception verdict = %d, want allow", d.Verdict)
	}
}

// A signed suppression edited to cover another match covers neither: the
// edited match is still asked, and so is the original.
func TestEditedSuppressionGrantsNothing(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	home := t.TempDir()
	st := openTestAckStore(home)
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	if _, err := st.Acknowledge(context.Background(), ackRequest("bbbbbbbb-0000-4000-8000-000000000002", f.FindingID, "wrong")); err != nil {
		t.Fatal(err)
	}
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictAllow {
		t.Fatalf("the developer's suppression verdict = %d", d.Verdict)
	}
	other := strings.Repeat("6", 64)
	s := readAcks(t, home)
	s.Suppressions[0].Fingerprint = other
	writeAcks(t, home, s)
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictRequireApproval {
		t.Fatalf("the original match after the edit: verdict %d", d.Verdict)
	}
	in.Facts.Results[0].Occurrences[0].Fingerprint = other
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictRequireApproval {
		t.Fatalf("the edited match was suppressed: verdict %d", d.Verdict)
	}
}

// ackOnce records an exception for an unperformed check, which earns a once
// grant, at now, and returns the continuation.
func ackOnce(t *testing.T, st *AckStore, requestID, findingID string, now time.Time) (token string, expires time.Time) {
	t.Helper()
	st.now = func() time.Time { return now }
	resp, err := st.Acknowledge(context.Background(), ackRequest(requestID, findingID, "exception"))
	if err != nil || resp.Continuation == "" {
		t.Fatalf("once ack = %+v, %v", resp, err)
	}
	exp, err := time.Parse(time.RFC3339Nano, resp.ContinuationExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	return resp.Continuation, exp
}

// A signed once grant whose expiry is pushed out by an edit stops granting.
func TestEditedOnceGrantExpiryGrantsNothing(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	home := t.TempDir()
	st := openTestAckStore(home)
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultUnavailable)
	seedFinding(t, st, f)
	token, _ := ackOnce(t, st, "bbbbbbbb-0000-4000-8000-000000000003", f.FindingID, in.Now)
	if g := st.Grants(testRun, token, in.Now); len(g) != 1 {
		t.Fatalf("the developer's once grant: %+v", g)
	}
	s := readAcks(t, home)
	s.Grants[0].ExpiresAt = s.Grants[0].ExpiresAt.Add(time.Hour)
	writeAcks(t, home, s)
	if g := st.Grants(testRun, token, in.Now); len(g) != 0 {
		t.Fatalf("an edited once grant served: %+v", g)
	}
}

// A once grant copied into another session grants nothing there.
func TestOnceGrantReplayedInAnotherSessionGrantsNothing(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	home := t.TempDir()
	st := openTestAckStore(home)
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultUnavailable)
	seedFinding(t, st, f)
	token, _ := ackOnce(t, st, "bbbbbbbb-0000-4000-8000-000000000004", f.FindingID, in.Now)
	s := readAcks(t, home)
	copied := s.Grants[0]
	copied.GrantID, copied.SessionID = "copied", "run-2"
	s.Grants = append(s.Grants, copied)
	writeAcks(t, home, s)
	if g := st.Grants("run-2", token, in.Now); len(g) != 0 {
		t.Fatalf("a grant replayed in another session: %+v", g)
	}
	if g := st.Grants(testRun, token, in.Now); len(g) != 1 {
		t.Fatalf("the original session's grant: %+v", g)
	}
}

func TestExpiredOnceGrantGrantsNothing(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	st := openTestAckStore(t.TempDir())
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultUnavailable)
	seedFinding(t, st, f)
	token, _ := ackOnce(t, st, "bbbbbbbb-0000-4000-8000-000000000005", f.FindingID, in.Now)
	if g := st.Grants(testRun, token, in.Now.Add(onceGrantTTL-time.Second)); len(g) != 1 {
		t.Fatalf("before expiry: %+v", g)
	}
	if g := st.Grants(testRun, token, in.Now.Add(onceGrantTTL)); len(g) != 0 {
		t.Fatalf("after expiry: %+v", g)
	}
}

// A later reply in the same decision moves the earlier once grant onto the
// newest continuation but never lengthens it: it still ends when the reply
// that earned it said, and the continuation lasts as long as the newest.
func TestLaterReplyKeepsAnEarlierOnceGrantsExpiry(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	st := openTestAckStore(t.TempDir())
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultUnavailable)
	g := f
	g.FindingID, g.RuleRevisionUID = "66666666-6666-4666-8666-666666666666", "77777777-7777-4777-8777-777777777777"
	seedFinding(t, st, f)
	seedFinding(t, st, g)
	first, firstExp := ackOnce(t, st, "bbbbbbbb-0000-4000-8000-000000000006", f.FindingID, in.Now)
	later := in.Now.Add(5 * time.Minute)
	second, secondExp := ackOnce(t, st, "bbbbbbbb-0000-4000-8000-000000000007", g.FindingID, later)
	if first == second || !secondExp.Equal(later.Add(onceGrantTTL)) || !firstExp.Equal(in.Now.Add(onceGrantTTL)) {
		t.Fatalf("continuations %q until %v, %q until %v", first, firstExp, second, secondExp)
	}
	if gs := st.Grants(testRun, first, later); len(gs) != 0 {
		t.Fatalf("the superseded continuation still served: %+v", gs)
	}
	if gs := st.Grants(testRun, second, later); len(gs) != 2 {
		t.Fatalf("the newest continuation: %+v", gs)
	}
	gs := st.Grants(testRun, second, in.Now.Add(onceGrantTTL+time.Second))
	if len(gs) != 1 || gs[0].RuleRevisionUID != g.RuleRevisionUID {
		t.Fatalf("past the first reply's expiry: %+v", gs)
	}
}

// With the key unavailable a reply is refused with the reason and nothing
// is recorded; once the key is back the same reply is accepted.
func TestKeyUnavailableRefusesTheAckAndRecordsNothing(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	home := t.TempDir()
	st := openTestAckStore(home)
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	restore := approvalsigtest.Unavailable()
	defer restore() // a failure below must not leave later tests without a key
	for _, typ := range []string{"exception", "wrong"} {
		_, err := st.Acknowledge(context.Background(), ackRequest("bbbbbbbb-0000-4000-8000-000000000008", f.FindingID, typ))
		if err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("%s with the key down: %v", typ, err)
		}
	}
	restore()
	s := readAcks(t, home)
	if len(s.Grants) != 0 || len(s.Suppressions) != 0 || len(s.Acknowledgements) != 0 {
		t.Fatalf("recorded with the key down: %+v", s)
	}
	if _, err := st.Acknowledge(context.Background(), ackRequest("bbbbbbbb-0000-4000-8000-000000000008", f.FindingID, "exception")); err != nil {
		t.Fatalf("the reply once the key is back: %v", err)
	}
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictAllow {
		t.Fatalf("verdict = %d, want allow", d.Verdict)
	}
}

// In a hook (no confirmer) an exception or wrong reply records nothing, not
// even the audit line, and hands the reply to the developer's confirmation
// with what it would grant; a confirmed reply asks once, for the finding
// it names.
func TestAckInAHookNeedsConfirmationAndRecordsNothing(t *testing.T) {
	home := t.TempDir()
	st := openTestAckStore(home)
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	before, err := os.ReadFile(ackPath(home))
	if err != nil {
		t.Fatal(err)
	}
	for typ, kind := range map[string]string{"exception": sigGrant, "wrong": sigSuppression} {
		_, err := st.Acknowledge(context.Background(), ackRequest("bbbbbbbb-0000-4000-8000-000000000009", f.FindingID, typ))
		var need *approvalsig.NeedsConfirmation
		if !errors.As(err, &need) || need.Kind != kind || !strings.Contains(need.Summary, `"no-gen"`) {
			t.Fatalf("%s in a hook = %v, want NeedsConfirmation for %s", typ, err, kind)
		}
		if after, _ := os.ReadFile(ackPath(home)); string(after) != string(before) {
			t.Fatalf("%s in a hook changed acks.json:\n%s\n%s", typ, before, after)
		}
	}
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictRequireApproval {
		t.Fatalf("after replies in a hook: verdict %d", d.Verdict)
	}

	asked := approvalsigtest.Confirmed(t, false)
	if _, err := st.Acknowledge(context.Background(), ackRequest("bbbbbbbb-0000-4000-8000-000000000009", f.FindingID, "wrong")); err != nil {
		t.Fatal(err)
	}
	want := sigSuppression + `: Acknowledge "no-gen" as wrong: this match in ` + f.Path + " passes from now on"
	if got := asked.Seen(); len(got) != 1 || got[0] != want {
		t.Fatalf("asked %q, want %q", got, want)
	}
	if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictAllow {
		t.Fatalf("after the confirmed reply: verdict %d", d.Verdict)
	}
}

// A feedback reply grants nothing, so it needs no confirmation.
func TestFeedbackNeedsNoConfirmation(t *testing.T) {
	home := t.TempDir()
	st := openTestAckStore(home)
	_, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	req := ackRequest("bbbbbbbb-0000-4000-8000-00000000000a", f.FindingID, replyFeedback)
	req.Items[0].FeedbackLabel = "valid"
	if _, err := st.Acknowledge(context.Background(), req); err != nil {
		t.Fatalf("feedback in a hook: %v", err)
	}
	if s := readAcks(t, home); len(s.Acknowledgements) != 1 || len(s.Grants)+len(s.Suppressions) != 0 {
		t.Fatalf("feedback recorded %+v", s)
	}
}

// A version-1 acks.json (from before signing, or written by the agent in
// that format) with an unsigned suppression and grant grants nothing, and
// nothing ever signs them: not reading the file, not a later write of it,
// not the developer's confirmed reply to another finding.
func TestLegacyUnsignedSuppressionGrantsNothingAndIsNeverSigned(t *testing.T) {
	home := t.TempDir()
	st := openTestAckStore(home)
	in, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	legacy := map[string]any{
		"version":  legacyAckStateVersion,
		"findings": []storedFinding{f},
		"grants": []storedGrant{{GrantID: "legacy", Kind: grantSessionException, SessionID: testRun, FindingID: f.FindingID,
			RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID, CreatedAt: f.At}},
		"suppressions": []storedSuppression{{RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID, Repo: f.Repo,
			Path: f.Path, CheckKind: f.CheckKind, Fingerprint: f.Fingerprint, FindingID: f.FindingID, CreatedAt: f.At}},
	}
	writeAcks(t, home, legacy)
	check := func(when string) {
		t.Helper()
		for _, sp := range st.Suppressions(f.Repo) {
			if sp.Fingerprint == f.Fingerprint {
				t.Fatalf("%s: the legacy suppression was served: %+v", when, sp)
			}
		}
		if g := st.Grants(testRun, "", in.Now); len(g) != 0 {
			t.Fatalf("%s: the legacy grant was served: %+v", when, g)
		}
		if d := decideWithStore(st, in, ""); d.Verdict != decide.VerdictRequireApproval {
			t.Fatalf("%s: verdict %d", when, d.Verdict)
		}
	}
	check("as written")

	asked := approvalsigtest.Confirmed(t, false)
	other := f
	other.FindingID, other.DecisionID, other.Fingerprint = "66666666-6666-4666-8666-666666666666", "d-2", strings.Repeat("7", 64)
	seedFinding(t, st, other)
	if _, err := st.Acknowledge(context.Background(), ackRequest("bbbbbbbb-0000-4000-8000-00000000000b", other.FindingID, "wrong")); err != nil {
		t.Fatal(err)
	}
	if got := asked.Seen(); len(got) != 1 || strings.Contains(got[0], f.FindingID) {
		t.Fatalf("asked %q", got)
	}
	s := readAcks(t, home)
	if s.Version != ackStateVersion || len(s.Suppressions) != 2 || s.Suppressions[0].Sig != "" || s.Grants[0].Sig != "" {
		t.Fatalf("after a later write: version %d, suppressions %+v, grants %+v", s.Version, s.Suppressions, s.Grants)
	}
	check("after a later write")
}

// refusedUnchanged asserts that req is refused as code and that nothing was
// recorded or asked.
func refusedUnchanged(t *testing.T, st *AckStore, home string, req client.AckRequest, code string, asked *approvalsigtest.Confirmations) {
	t.Helper()
	before, err := os.ReadFile(ackPath(home))
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Acknowledge(context.Background(), req)
	var r *client.AckRefusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("err = %v, want refusal %s", err, code)
	}
	if after, _ := os.ReadFile(ackPath(home)); string(after) != string(before) {
		t.Fatalf("a refused reply changed acks.json:\n%s\n%s", before, after)
	}
	if got := asked.Seen(); len(got) != 0 {
		t.Fatalf("a refused reply asked the developer %q", got)
	}
}

// A finding the engine recorded and that was then edited (to another rule
// revision or label, to make a blocking or administrator rule look like the
// developer's own, to mark a resolved one unresolved), stripped of its
// signature, or copied into another session, is not acknowledgeable: the
// reply is refused, nothing is recorded and nothing is asked.
func TestEditedFindingIsNotAcknowledgeable(t *testing.T) {
	asked := approvalsigtest.Confirmed(t, false)
	_, ack := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	_, block := flowInput(decide.ActionBlock, decide.ResultViolation)
	for _, tc := range []struct {
		name    string
		base    storedFinding
		edit    func(*storedFinding)
		session string
	}{
		{"rule revision", ack, func(f *storedFinding) { f.RuleRevisionUID = "99999999-9999-4999-8999-999999999999" }, testRun},
		{"label", ack, func(f *storedFinding) { f.Label = "harmless" }, testRun},
		{"path", ack, func(f *storedFinding) { f.Path = "src/elsewhere.go" }, testRun},
		{"admin approver", func() storedFinding { f := ack; f.Approver = "admin"; return f }(),
			func(f *storedFinding) { f.Approver = decide.ApproverSelf }, testRun},
		{"blocking rule", block, func(f *storedFinding) {
			f.Approver, f.OnViolation = decide.ApproverSelf, decide.ActionAcknowledge
		}, testRun},
		{"resolved", func() storedFinding { f := ack; f.Unresolved = false; return f }(),
			func(f *storedFinding) { f.Unresolved = true }, testRun},
		{"reason policy", func() storedFinding { f := ack; f.ReasonPolicy = "required"; return f }(),
			func(f *storedFinding) { f.ReasonPolicy = "optional" }, testRun},
		{"unsigned", ack, func(f *storedFinding) { f.Sig = "" }, testRun},
		{"another session", ack, func(f *storedFinding) { f.SessionID = "run-2" }, "run-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			st := openTestAckStore(home)
			seedFinding(t, st, tc.base)
			s := readAcks(t, home)
			tc.edit(&s.Findings[0])
			writeAcks(t, home, s)
			for _, typ := range []string{"exception", "wrong"} {
				req := ackRequest("cccccccc-0000-4000-8000-000000000001", tc.base.FindingID, typ)
				req.SessionID = tc.session
				refusedUnchanged(t, st, home, req, "finding_not_signed", asked)
			}
			if st.SelfApproved(tc.base.FindingID) {
				t.Fatal("an edited finding reads as self-approved")
			}
			if got := st.Grants(tc.session, "", ackFixtureNow); len(got) != 0 {
				t.Fatalf("grants after the refused reply: %+v", got)
			}
		})
	}
}

// An edited copy of a finding put beside the engine's own (here, first)
// does not change what a reply earns or what the developer is asked: the
// summary names the signed rule and the grant covers the signed revision.
func TestAckReadsOnlyTheSignedFinding(t *testing.T) {
	asked := approvalsigtest.Confirmed(t, false)
	home := t.TempDir()
	st := openTestAckStore(home)
	_, f := flowInput(decide.ActionAcknowledge, decide.ResultViolation)
	seedFinding(t, st, f)
	s := readAcks(t, home)
	forged := s.Findings[0]
	forged.Label, forged.RuleRevisionUID = "harmless", "99999999-9999-4999-8999-999999999999"
	s.Findings = append([]storedFinding{forged}, s.Findings...)
	writeAcks(t, home, s)

	if _, err := st.Acknowledge(context.Background(), ackRequest("cccccccc-0000-4000-8000-000000000002", f.FindingID, "exception")); err != nil {
		t.Fatal(err)
	}
	want := sigGrant + `: Acknowledge "no-gen" as an exception for this session`
	if got := asked.Seen(); len(got) != 1 || got[0] != want {
		t.Fatalf("asked %q, want %q", got, want)
	}
	g := st.Grants(testRun, "", ackFixtureNow)
	if len(g) != 1 || g[0].RuleRevisionUID != f.RuleRevisionUID {
		t.Fatalf("grants = %+v, want the signed revision %s", g, f.RuleRevisionUID)
	}
}

// The engine signs every finding it records: a reply to one is accepted as
// recorded, and the same reply after its rule revision was edited in
// acks.json is refused.
func TestEngineFindingsAreSignedAndEditsRefused(t *testing.T) {
	asked := approvalsigtest.Confirmed(t, false)
	var v decisionVector
	for _, c := range loadDecisionVectors(t) {
		if c.Name == "two_rules_violate_two_self_findings" {
			v = c
		}
	}
	if v.Name == "" {
		t.Fatal("vector missing")
	}
	home := t.TempDir()
	st := OpenAckStore(home, testFindingRetention)
	eval, err := Evaluate(vectorFacts(t, v.Input, ""), vectorPack(v.Input), st, vectorAction, time.Now().UTC())
	if err != nil || len(eval.ConstraintDecision.Unresolved) != 2 {
		t.Fatalf("evaluation = %+v (%v)", eval, err)
	}
	s := readAcks(t, home)
	for _, f := range s.Findings {
		if f.Sig == "" || !f.signed() {
			t.Fatalf("the engine recorded an unsigned finding: %+v", f)
		}
	}
	edited, kept := eval.ConstraintDecision.Unresolved[0], eval.ConstraintDecision.Unresolved[1]
	for i := range s.Findings {
		if s.Findings[i].FindingID == edited.FindingID {
			s.Findings[i].RuleRevisionUID = "99999999-9999-4999-8999-999999999999"
		}
	}
	writeAcks(t, home, s)
	req := client.AckRequest{RequestID: "cccccccc-0000-4000-8000-000000000003", SessionID: testRun, Channel: "prompt",
		Items: []client.AckItem{{FindingID: edited.FindingID, Type: "exception"}}}
	refusedUnchanged(t, st, home, req, "finding_not_signed", asked)

	req.RequestID, req.Items[0].FindingID = "cccccccc-0000-4000-8000-000000000004", kept.FindingID
	if _, err := st.Acknowledge(context.Background(), req); err != nil {
		t.Fatalf("the untouched finding: %v", err)
	}
	if got := asked.Seen(); len(got) != 1 || !strings.Contains(got[0], `"`+kept.Label+`"`) {
		t.Fatalf("asked %q", got)
	}
}
