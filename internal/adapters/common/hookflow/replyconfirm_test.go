package hookflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/allow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// startedConfirmations replaces the confirmation starter for one test and
// returns the request paths it was asked to start.
func startedConfirmations(t *testing.T) *[]string {
	t.Helper()
	var started []string
	prevStart, prevName := StartConfirmation, ConfirmPromptName
	StartConfirmation = func(path string) error {
		started = append(started, path)
		return nil
	}
	ConfirmPromptName = "the test prompt"
	t.Cleanup(func() { StartConfirmation, ConfirmPromptName = prevStart, prevName })
	return &started
}

// safetyAttempt is the attempt pendingSafetyBlock files.
func safetyDecide(t *testing.T, ref string) allow.Decision {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	d, err := allow.Store{Dir: store.Dir(home)}.Decide(ref, allow.Attempt{
		RuleID: "dangerous_commands/curl-pipe-shell", Attempt: strings.Repeat("a", 64),
		Fingerprint: strings.Repeat("f", 64), KeyID: "630dcd2966c43366", Tool: "Bash", ProjectRoot: "/work/app",
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// wantConfirmationPending asserts the line hands the reply to the
// confirmation, a request file is in the private folder, and the process was
// started for it; it returns the request's path.
func wantConfirmationPending(t *testing.T, out string, started []string) string {
	t.Helper()
	if !strings.Contains(out, "needs your confirmation outside the chat") || !strings.Contains(out, "Nothing was recorded yet") ||
		!strings.Contains(out, "ask the agent to retry") {
		t.Fatalf("line = %q, want the reply handed to the confirmation", out)
	}
	if len(started) != 1 {
		t.Fatalf("confirmations started = %v, want one", started)
	}
	dir, err := ConfirmDir()
	if err != nil {
		t.Fatal(err)
	}
	path := started[0]
	if filepath.Dir(path) != filepath.Join(dir, "requests") {
		t.Fatalf("request %s is not in the private folder", path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("no request file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("request file mode = %v", fi.Mode().Perm())
	}
	return path
}

// The review's probe, at the reply router: `allow S-n always` piped in as a
// typed prompt grants nothing. It becomes a confirmation request, and the
// block stays.
func TestAllowAlwaysReplyBecomesAConfirmationRequest(t *testing.T) {
	started := startedConfirmations(t)
	f := newReplyFixture(t)
	id := pendingSafetyBlock(t, "sess-local")
	handled, out := f.route(t, "allow "+id+" always the deploy script is ours")
	if !handled {
		t.Fatal("the reply was not consumed")
	}
	path := wantConfirmationPending(t, out, *started)
	if d := safetyDecide(t, "sess-local"); d.Outcome != allow.OutcomeBlocked {
		t.Fatalf("after the typed always reply: %+v, want still blocked", d)
	}
	req, err := LoadConfirmRequest(path)
	if err != nil || req.Kind != ConfirmAllow || req.SessionRef != "sess-local" {
		t.Fatalf("request = %+v, %v", req, err)
	}

	// The developer confirms: the same reply, re-applied with a confirmer,
	// seals the grant, and they saw the block's own summary.
	asked := approvalsigtest.Confirmed(t, false)
	line, err := ApplyConfirmedReply(context.Background(), discard(), req)
	if err != nil || !strings.Contains(line, "allowed always") {
		t.Fatalf("confirmed reply = %q, %v", line, err)
	}
	if seen := asked.Seen(); len(seen) != 1 || !strings.Contains(seen[0], "Bash") {
		t.Fatalf("the developer was shown %q", seen)
	}
	if d := safetyDecide(t, "sess-local"); d.Outcome != allow.OutcomeAllowedAlways {
		t.Fatalf("after the confirmation: %+v, want allowed always", d)
	}
}

// A one-time allow stays typed: it is signed as the developer answers.
func TestAllowOnceReplyIsNotSentToConfirmation(t *testing.T) {
	started := startedConfirmations(t)
	f := newReplyFixture(t)
	id := pendingSafetyBlock(t, "sess-local")
	if handled, out := f.route(t, "allow "+id+" once"); !handled || !strings.Contains(out, "is allowed for this exact call") {
		t.Fatalf("RouteReply = %v %q", handled, out)
	}
	if len(*started) != 0 {
		t.Fatalf("a once reply started a confirmation: %v", *started)
	}
}

// `ack C-n exception` typed into the hook records no latch: the retry is
// still denied until the developer confirms.
func TestAckExceptionReplyBecomesAConfirmationRequest(t *testing.T) {
	started := startedConfirmations(t)
	root, scope := constraintSession(t, "confirm-ack")
	path := wantConfirmationPending(t, ackLocal(t, scope, "ack C-2 C-3 exception the backend DTO is part of it"), *started)
	if r, out := backendWrite(t, scope, root, "confirm-ack-retry"); !r.Handled || !strings.Contains(out, "C-2") {
		t.Fatalf("the typed acknowledgement let the retry through: %+v %s", r, out)
	}
	req, err := LoadConfirmRequest(path)
	if err != nil {
		t.Fatal(err)
	}
	asked := approvalsigtest.Confirmed(t, false)
	if line, err := ApplyConfirmedReply(context.Background(), discard(), req); err != nil || !strings.Contains(line, "acknowledged C-2, C-3") {
		t.Fatalf("confirmed reply = %q, %v", line, err)
	}
	if len(asked.Seen()) != 1 {
		t.Fatalf("one answer asked %d times: %q", len(asked.Seen()), asked.Seen())
	}
	if r, out := backendWrite(t, scope, root, "confirm-ack-confirmed"); r.Handled {
		t.Fatalf("the confirmed acknowledgement did not let the retry through: %s", out)
	}
}

// `continue Q-n` typed into the hook writes no grant.
func TestAskContinueReplyBecomesAConfirmationRequest(t *testing.T) {
	started := startedConfirmations(t)
	goalEnv(t, true)
	scope := testScope(t, "confirm-ask", t.TempDir())
	var rec constraints.AskRecord
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		rec = constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r", RuleRevisionUID: "v", Label: "validate-inputs",
			Path: "src/api/a.ts", Fingerprint: "fp", InputDigest: "in", Reason: "why"}, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	granted := func() bool {
		s, err := constraints.Load(scope)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := constraints.FindAskGrant(s, "r", "v", "in", "src/api/a.ts", "fp")
		return id != ""
	}
	path := wantConfirmationPending(t, ackLocal(t, scope, "continue "+rec.ID), *started)
	if granted() {
		t.Fatal("the typed continue wrote a grant")
	}
	req, err := LoadConfirmRequest(path)
	if err != nil {
		t.Fatal(err)
	}
	approvalsigtest.Confirmed(t, false)
	if _, err := ApplyConfirmedReply(context.Background(), discard(), req); err != nil {
		t.Fatal(err)
	}
	if !granted() {
		t.Fatal("the confirmed continue wrote no grant")
	}
}

// A no sticks to the attempt: the same reply in the same session is not
// asked again, and the hook says it was declined. Another reply is asked.
func TestDeclinedConfirmationIsNotAskedAgain(t *testing.T) {
	started := startedConfirmations(t)
	f := newReplyFixture(t)
	id := pendingSafetyBlock(t, "sess-local")
	reply := "allow " + id + " always the deploy script is ours"
	_, out := f.route(t, reply)
	req, err := LoadConfirmRequest(wantConfirmationPending(t, out, *started))
	if err != nil {
		t.Fatal(err)
	}
	if err := DeclineConfirm(req); err != nil {
		t.Fatal(err)
	}
	FinishConfirm((*started)[0])
	if _, out := f.route(t, reply); !strings.Contains(out, "you declined this answer") || len(*started) != 1 {
		t.Fatalf("the declined reply again = %q, started %v", out, *started)
	}
	if _, out := f.route(t, "allow "+id+" always another reason"); !strings.Contains(out, "needs your confirmation") || len(*started) != 2 {
		t.Fatalf("a different reply = %q, started %v", out, *started)
	}
}

// The same reply while its confirmation is open starts no second prompt,
// and a burst of prompts is refused.
func TestConfirmationsAreNotStartedTwiceOrInABurst(t *testing.T) {
	started := startedConfirmations(t)
	f := newReplyFixture(t)
	id := pendingSafetyBlock(t, "sess-local")
	reply := "allow " + id + " always the deploy script is ours"
	f.route(t, reply)
	if _, out := f.route(t, reply); !strings.Contains(out, "already waiting for your confirmation") || len(*started) != 1 {
		t.Fatalf("the open reply again = %q, started %v", out, *started)
	}
	FinishConfirm((*started)[0])
	for range ConfirmPromptsPerMinute {
		if err := NoteConfirmPrompt(); err != nil {
			t.Fatal(err)
		}
	}
	if err := NoteConfirmPrompt(); err == nil {
		t.Fatal("a prompt beyond the minute's limit was allowed")
	}
	if _, out := f.route(t, reply); !strings.Contains(out, "too many confirmations") || len(*started) != 1 {
		t.Fatalf("a reply in a burst = %q, started %v", out, *started)
	}
}

// A request outside the private folder, or one edited to another reply, is
// refused.
func TestConfirmRequestIsReadOnlyFromThePrivateFolder(t *testing.T) {
	started := startedConfirmations(t)
	f := newReplyFixture(t)
	id := pendingSafetyBlock(t, "sess-local")
	_, out := f.route(t, "allow "+id+" always the deploy script is ours")
	path := wantConfirmationPending(t, out, *started)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), filepath.Base(path))
	if err := os.WriteFile(elsewhere, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfirmRequest(elsewhere); err == nil {
		t.Fatal("a request outside the private folder was read")
	}
	edited := strings.Replace(string(raw), "the deploy script is ours", "anything at all", 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfirmRequest(path); err == nil {
		t.Fatal("an edited request was read")
	}
}

// Without a confirmer a confirmation request re-applied changes nothing: the
// request alone grants nothing.
func TestConfirmRequestWithoutAConfirmerGrantsNothing(t *testing.T) {
	started := startedConfirmations(t)
	f := newReplyFixture(t)
	id := pendingSafetyBlock(t, "sess-local")
	_, out := f.route(t, "allow "+id+" always the deploy script is ours")
	req, err := LoadConfirmRequest(wantConfirmationPending(t, out, *started))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyConfirmedReply(context.Background(), discard(), req); err == nil {
		t.Fatal("a request re-applied with no confirmer succeeded")
	}
	if d := safetyDecide(t, "sess-local"); d.Outcome != allow.OutcomeBlocked {
		t.Fatalf("after an unconfirmed re-apply: %+v", d)
	}
}

// The confirmation process applies a confirmed reply twice: once to learn
// what it would grant, and again, after the developer's yes, to seal it,
// matching the two on the confirmation's digest. An org acknowledgement's
// grant draws a new id each time it is made, so the digest leaves that out:
// `ack O-n exception` typed in the chat asks the developer once, and the
// second pass seals the grant they confirmed.
func TestConfirmedOrgAckAsksOnceAndSeals(t *testing.T) {
	started := startedConfirmations(t)
	f := newLocalGate(t, "acknowledge", "acknowledge")
	if out := f.run(t, "forbidden/x.txt"); !strings.Contains(out, "Next:") {
		t.Fatalf("acknowledge rule rendered %q", out)
	}
	f.seedHistoricalOrgFinding(t)
	var line bytes.Buffer
	if !OrgAck(context.Background(), &line, discard(), reasonContract{}, f.gate.Evaluator, f.gate.Org, "sess-local",
		"ack O-1 exception: the migration needs it") {
		t.Fatal("the acknowledgement was not consumed")
	}
	req, err := LoadConfirmRequest(wantConfirmationPending(t, line.String(), *started))
	if err != nil || req.Kind != ConfirmOrg {
		t.Fatalf("request = %+v, %v", req, err)
	}

	confirmed := map[[sha256.Size]byte]bool{}
	var asked []approvalsig.Confirmation
	errLater := errors.New("waiting for the developer")
	pass := func() (string, error) {
		restore := approvalsig.SetRecordConfirmer(func(c approvalsig.Confirmation) error {
			if confirmed[c.Digest] {
				return nil
			}
			asked = append(asked, c)
			return errLater
		})
		defer restore()
		return ApplyConfirmedReply(context.Background(), discard(), req)
	}
	if _, err := pass(); err == nil || len(asked) != 1 || asked[0].Records != 1 {
		t.Fatalf("first pass: err %v, asked %+v; want one record to confirm", err, asked)
	}
	if out := f.run(t, "forbidden/x.txt"); !strings.Contains(out, "Next:") {
		t.Fatalf("the unconfirmed pass let the retry through: %q", out)
	}
	confirmed[asked[0].Digest] = true // the developer's yes
	got, err := pass()
	if err != nil || !strings.Contains(got, "O-1 exception for this session") || len(asked) != 1 {
		t.Fatalf("sealing pass = %q, %v; asked %d times", got, err, len(asked))
	}
	if out := f.run(t, "forbidden/x.txt"); !strings.Contains(out, "Next:") || f.last.Evaluation.Verdict != client.VerdictRequireApproval {
		t.Fatalf("retry after the confirmed exception rendered %q (%+v), want continued advice", out, f.last.Evaluation)
	}
}
