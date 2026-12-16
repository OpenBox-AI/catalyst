package multiplayer

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func roomFixture(t *testing.T) (*Store, *fakeClock, Record, Record) {
	t.Helper()
	return checkoutFixture(t, false)
}

func checkoutFixture(t *testing.T, linked bool) (*Store, *fakeClock, Record, Record) {
	t.Helper()
	s, c := newStore(t)
	main, wt, _ := gitRepo(t)
	if !linked {
		wt = main
	}
	sam, err := s.Touch(scope("claude-code", "sam-session-0001", main))
	if err != nil {
		t.Fatal(err)
	}
	ana, err := s.Touch(scope("codex", "ana-session-0002", wt))
	if err != nil {
		t.Fatal(err)
	}
	return s, c, sam, ana
}

func roomFile(t *testing.T, r Record, rel string) string {
	t.Helper()
	name := filepath.Join(r.Scope.Checkout, rel)
	if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, nil, 0644); err != nil {
		t.Fatal(err)
	}
	return name
}

func edit(t *testing.T, s *Store, r Record, rel ...string) {
	t.Helper()
	var abs []string
	for _, p := range rel {
		abs = append(abs, filepath.Join(r.Scope.Checkout, filepath.FromSlash(p)))
	}
	if _, err := s.AddEdits(r.Scope, abs); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Touch(r.Scope); err != nil {
		t.Fatal(err)
	}
}

func intents(m map[string]Intent) IntentFunc {
	return func(sc sessionstate.Scope) Intent { return m[sc.SessionID] }
}

func only(t *testing.T, as []Answer) Answer {
	t.Helper()
	if len(as) != 1 {
		t.Fatalf("answers: %+v", as)
	}
	return as[0]
}

func TestWhoNoneWhenNobodyWorksThere(t *testing.T) {
	s, _, sam, ana := roomFixture(t)
	edit(t, s, sam, "web/app.tsx")
	if a := only(t, s.Who(ana, []string{"api/payments.go"}, nil)); a.Result != ResultNone {
		t.Fatalf("answer: %+v", a)
	}
}

func TestWhoNearbyWhenAnotherSessionWorksInTheSameArea(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	edit(t, s, sam, "api/auth/login.go")
	c.t = c.t.Add(2 * time.Hour / 3)
	edit(t, s, sam, "api/auth/session.go")
	a := only(t, s.Who(ana, []string{"api/auth/payments.go"}, nil))
	if a.Result != ResultNearby || a.Area != "api/auth" || a.Tenure < 40*time.Minute {
		t.Fatalf("answer: %+v", a)
	}
}

func TestWhoOverlapOnARecentEditOfTheSameFile(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	roomFile(t, sam, "api/auth/login.go")
	edit(t, s, sam, "api/auth/login.go")
	c.t = c.t.Add(5 * time.Minute)
	a := only(t, s.Who(ana, []string{"api/auth/login.go"}, nil))
	if !a.PhysicalEdit || a.Result != ResultOverlap || !strings.Contains(a.Why, "edited it 5 min ago") {
		t.Fatalf("answer: %+v", a)
	}
	// Idle past IdleAfter, the file is free (the area is still nearby).
	c.t = c.t.Add(IdleAfter)
	if a := only(t, s.Who(ana, []string{"api/auth/login.go"}, nil)); a.Result != ResultNearby || a.PhysicalEdit {
		t.Fatalf("after idle: %+v", a)
	}
}

func TestWhoReadsTheToDoList(t *testing.T) {
	s, _, sam, ana := roomFixture(t)
	in := intents(map[string]Intent{sam.Scope.SessionID: {Todo: []string{"Refactor the API auth middleware", "Fix login.go token refresh"}}})
	a := only(t, s.Who(ana, []string{"api/auth/login.go"}, in))
	if a.PhysicalEdit || a.Result != ResultOverlap || len(a.Todo) != 1 || a.Todo[0] != "Fix login.go token refresh" {
		t.Fatalf("file named in the to-do: %+v", a)
	}
	a = only(t, s.Who(ana, []string{"api/payments/charge.go"}, in))
	if a.Result != ResultNearby || len(a.Todo) != 1 {
		t.Fatalf("area named in the to-do: %+v", a)
	}
}

func TestWhoGoalAreaIsAnOverlap(t *testing.T) {
	s, _, sam, ana := roomFixture(t)
	in := intents(map[string]Intent{sam.Scope.SessionID: {Goal: "rework auth", Areas: []string{"api/auth"}}})
	if a := only(t, s.Who(ana, []string{"api/auth/x.go"}, in)); a.Result != ResultOverlap || a.Goal != "rework auth" {
		t.Fatalf("answer: %+v", a)
	}
}

func TestTheSessionThatWasThereFirstKeepsTheFile(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	roomFile(t, sam, "api/auth/login.go")
	edit(t, s, sam, "api/auth/login.go")
	c.t = c.t.Add(time.Hour)
	edit(t, s, sam, "api/auth/login.go")
	edit(t, s, ana, "api/auth/login.go")
	c.t = c.t.Add(time.Minute)
	// Sam has been there an hour: Ana is stopped, Sam is not.
	if a := only(t, s.Who(ana, []string{"api/auth/login.go"}, nil)); a.Result != ResultOverlap {
		t.Fatalf("newcomer: %+v", a)
	}
	edit(t, s, sam, "api/auth/login.go")
	if a := only(t, s.Who(sam, []string{"api/auth/login.go"}, nil)); a.Result != ResultNearby {
		t.Fatalf("owner: %+v", a)
	}
}

func TestClaimsAndReleases(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	if _, err := s.Claim(sam, "api/payments", "building the checkout endpoints", nil); err != nil {
		t.Fatal(err)
	}
	a := only(t, s.Who(ana, []string{"api/payments/charge.go"}, nil))
	if a.PhysicalEdit || a.Result != ResultOverlap || !strings.Contains(a.Why, "building the checkout endpoints") {
		t.Fatalf("claimed: %+v", a)
	}
	// Ana cannot claim what Sam claimed.
	if _, err := s.Claim(ana, "api/payments/charge.go", "refunds", nil); !errors.Is(err, ErrClaimTaken) {
		t.Fatalf("claim over a claim: %v", err)
	}
	// Ana asks; Sam replies and releases one file.
	q, err := s.Send(ana, sam.Key(), KindAsk, "", "Can I add the refund handler in charge.go?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.OpenQuestions(sam.Repo, sam.Key()); len(got) != 1 || got[0].ID != q.ID {
		t.Fatalf("open questions: %+v", got)
	}
	in := s.Pending(sam.Repo, sam.Key())
	if len(in) != 1 || in[0].Text != q.Text {
		t.Fatalf("sam's inbox: %+v", in)
	}
	// Pending marks nothing; only the hook that tells it marks it, once.
	if again := s.Pending(sam.Repo, sam.Key()); len(again) != 1 {
		t.Fatalf("pending marked a message told: %+v", again)
	}
	if !s.MarkTold(q.ID) || s.MarkTold(q.ID) {
		t.Fatal("a message is marked told exactly once")
	}
	if in := s.Pending(sam.Repo, sam.Key()); len(in) != 0 {
		t.Fatalf("told twice: %+v", in)
	}
	if _, err := s.Send(sam, ana.Key(), KindReply, q.ID, "Yes, charge.go is yours.", []string{"api/payments/charge.go"}); err != nil {
		t.Fatal(err)
	}
	if got := s.OpenQuestions(sam.Repo, sam.Key()); len(got) != 0 {
		t.Fatalf("answered question still open: %+v", got)
	}
	if a := only(t, s.Who(ana, []string{"api/payments/charge.go"}, nil)); a.Result != ResultNone {
		t.Fatalf("released file: %+v", a)
	}
	if a := only(t, s.Who(ana, []string{"api/payments/refund.go"}, nil)); a.Result != ResultOverlap {
		t.Fatalf("a file not released: %+v", a)
	}
	// A claim ends with its session.
	if err := s.End(sam.Scope); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	if as := s.Who(ana, []string{"api/payments/refund.go"}, nil); len(as) != 0 {
		t.Fatalf("an ended session still answers: %+v", as)
	}
	s.GCRoom()
	if cl := s.Claims(sam.Key()); len(cl) != 0 {
		t.Fatalf("ended session's claims kept: %+v", cl)
	}
}

func TestRoomPathsStayInsideTheRepository(t *testing.T) {
	for _, p := range []string{"", "/etc/passwd", "../other", "a/../../b"} {
		if _, err := CleanRoomPath(p); err == nil {
			t.Fatalf("%q accepted", p)
		}
	}
	if c, err := CleanRoomPath("api/./payments/"); err != nil || c != "api/payments" {
		t.Fatalf("clean: %q %v", c, err)
	}
}

func TestResolvePeerByShortID(t *testing.T) {
	s, _, sam, ana := roomFixture(t)
	if p, err := s.ResolvePeer(ana, "sam-"); err != nil || p.Key() != sam.Key() {
		t.Fatalf("resolve: %v", err)
	}
	if _, err := s.ResolvePeer(ana, "sa"); err == nil {
		t.Fatal("a 2-character id resolved")
	}
	if _, err := s.ResolvePeer(ana, "ana-"); err == nil {
		t.Fatal("resolved itself")
	}
}

func TestMessagesExpire(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	m, err := s.Send(ana, sam.Key(), KindAsk, "", "still on login?", nil)
	if err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(MessageKeep + time.Minute)
	if _, err := s.LoadMessage(m.ID); err == nil {
		t.Fatal("expired message loaded")
	}
}

// A folder claim sees the work inside the folder, and the whole repository
// cannot be claimed: a session claims free parts, never another's work.
func TestAFolderClaimSeesWorkInsideIt(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	roomFile(t, sam, "api/payments/charge.go")
	edit(t, s, ana, "api/payments/charge.go")
	c.t = c.t.Add(time.Minute)
	answers, err := s.Claim(sam, "api/payments", "mine now", nil)
	if !errors.Is(err, ErrClaimTaken) {
		t.Fatalf("claimed a folder another session is editing in: %v", err)
	}
	if !slices.ContainsFunc(answers, func(a Answer) bool {
		return a.Result == ResultOverlap && strings.Contains(a.Why, "edited api/payments/charge.go 1 min ago")
	}) {
		t.Fatalf("answers: %+v", answers)
	}
	if _, err := s.Claim(sam, "api", "everything under api", nil); !errors.Is(err, ErrClaimTaken) {
		t.Fatalf("claimed a parent folder: %v", err)
	}
	if _, err := s.Claim(sam, ".", "everything", nil); err == nil || !strings.Contains(err.Error(), "not the whole repository") {
		t.Fatalf("claimed the repository: %v", err)
	}
	// A claim inside the folder counts too.
	if _, err := s.Claim(ana, "web/login", "the login page", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(sam, "web", "the web app", nil); !errors.Is(err, ErrClaimTaken) {
		t.Fatalf("claimed over a claim inside the folder: %v", err)
	}
	// Once Ana's edit is idle, the payments folder is free to claim.
	c.t = c.t.Add(IdleAfter)
	if _, err := s.Claim(sam, "api/payments", "the checkout endpoints", nil); err != nil {
		t.Fatalf("an idle folder: %v", err)
	}
}

// A to-do that names a path names that file only, not every file of the
// same name; a bare file name or a path ending in the file still names it.
func TestAToDoNamingAPathMatchesOnlyThatPath(t *testing.T) {
	s, _, sam, ana := roomFixture(t)
	todo := func(items ...string) IntentFunc {
		return intents(map[string]Intent{sam.Scope.SessionID: {Todo: items}})
	}
	in := todo("Update cmd/server/main.go flags")
	if a := only(t, s.Who(ana, []string{"cmd/worker/main.go"}, in)); a.Result == ResultOverlap {
		t.Fatalf("another folder's main.go: %+v", a)
	}
	if a := only(t, s.Who(ana, []string{"cmd/server/main.go"}, in)); a.Result != ResultOverlap {
		t.Fatalf("the named file: %+v", a)
	}
	if a := only(t, s.Who(ana, []string{"cmd/server/main.go"}, todo("Fix server/main.go startup"))); a.Result != ResultOverlap {
		t.Fatalf("a path ending in the file: %+v", a)
	}
	if a := only(t, s.Who(ana, []string{"cmd/worker/main.go"}, todo("Tidy main.go"))); a.Result != ResultOverlap {
		t.Fatalf("a bare file name: %+v", a)
	}
}

// Two sessions that both edited a file never stop each other: the latest
// edit keeps it, so a developer's "change it anyway" holds for what follows.
func TestTwoEditorsOfAFileNeverStopEachOther(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	roomFile(t, sam, "web/app.ts")
	edit(t, s, ana, "web/app.ts")
	c.t = c.t.Add(2 * time.Minute)
	edit(t, s, sam, "web/app.ts") // after the developer approved it
	c.t = c.t.Add(time.Minute)
	samA := only(t, s.Who(sam, []string{"web/app.ts"}, nil))
	anaA := only(t, s.Who(ana, []string{"web/app.ts"}, nil))
	if samA.Result != ResultNearby || samA.PhysicalEdit || anaA.Result != ResultOverlap || !anaA.PhysicalEdit {
		t.Fatalf("exactly one keeps the file: sam %+v, ana %+v", samA, anaA)
	}
	// Sam's next edits are not stopped again.
	edit(t, s, sam, "web/app.ts")
	if a := only(t, s.Who(sam, []string{"web/app.ts"}, nil)); a.Result != ResultNearby {
		t.Fatalf("the approval did not hold: %+v", a)
	}
}

// A session that has been editing a file keeps it when another session's
// to-do or goal names it; the other session is stopped, not the editor.
func TestAnEditorKeepsItsFileAgainstAToDoOrGoal(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	roomFile(t, sam, "internal/invoices/render.go")
	edit(t, s, ana, "internal/invoices/render.go")
	c.t = c.t.Add(40 * time.Minute)
	edit(t, s, ana, "internal/invoices/render.go")
	in := intents(map[string]Intent{sam.Scope.SessionID: {Todo: []string{"Switch render.go to v2"}, Areas: []string{"internal/invoices"}}})
	if a := only(t, s.Who(ana, []string{"internal/invoices/render.go"}, in)); a.Result != ResultNearby {
		t.Fatalf("the editor was stopped by a to-do: %+v", a)
	}
	if a := only(t, s.Who(sam, []string{"internal/invoices/render.go"}, in)); a.Result != ResultOverlap {
		t.Fatalf("the session with only a to-do went through: %+v", a)
	}
}

func TestLinkedWorktreesCoordinateWithoutTakingEachOthersClaims(t *testing.T) {
	s, _, sam, ana := checkoutFixture(t, true)
	const p = "api/auth/login.go"
	roomFile(t, sam, p)
	roomFile(t, ana, p)
	edit(t, s, sam, p)
	if _, err := s.Claim(sam, p, "fix login", nil); err != nil {
		t.Fatal(err)
	}
	in := intents(map[string]Intent{sam.Scope.SessionID: {Areas: []string{"api/auth"}, Todo: []string{"Update login.go"}}})
	a := only(t, s.Who(ana, []string{p}, in))
	if a.Result != ResultNearby || a.PhysicalEdit || !strings.Contains(a.Why, "another worktree") {
		t.Fatalf("independent file: %+v", a)
	}
	for _, claim := range []string{p, "api"} {
		if _, err := s.Claim(ana, claim, "independent feature", in); err != nil {
			t.Fatalf("independent claim %s: %v", claim, err)
		}
	}
}

func TestMissingTargetCannotProvePhysicalEdit(t *testing.T) {
	s, _, sam, ana := roomFixture(t)
	edit(t, s, sam, "missing.go")
	if a := only(t, s.Who(ana, []string{"missing.go"}, nil)); a.PhysicalEdit {
		t.Fatalf("missing file: %+v", a)
	}
}

func TestSharedFileThroughAnotherWorktreeAlias(t *testing.T) {
	s, c, sam, ana := checkoutFixture(t, true)
	src := roomFile(t, sam, "one.go")
	if err := os.Link(src, filepath.Join(ana.Scope.Checkout, "two.go")); err != nil {
		t.Fatal(err)
	}
	edit(t, s, sam, "one.go")
	query := func() Answer { return only(t, s.Who(ana, []string{"two.go"}, nil)) }
	if a := query(); !a.PhysicalEdit || a.Result != ResultOverlap || !strings.Contains(a.Why, "one.go") {
		t.Fatalf("shared target: %+v", a)
	}
	if _, err := s.Claim(ana, "two.go", "my turn", nil); !errors.Is(err, ErrClaimTaken) {
		t.Fatalf("claim over shared target: %v", err)
	}
	if _, err := s.Send(sam, ana.Key(), KindReply, "", "go ahead", []string{"one.go"}); err != nil {
		t.Fatal(err)
	}
	if a := query(); a.PhysicalEdit || a.Result != ResultNone {
		t.Fatalf("released alias: %+v", a)
	}
	c.t = c.t.Add(time.Minute)
	edit(t, s, ana, "two.go")
	if a := only(t, s.Who(sam, []string{"one.go"}, nil)); !a.PhysicalEdit {
		t.Fatalf("latest editor did not keep shared file: %+v", a)
	}
}

func TestClaimCannotOverrideAnotherSessionsPhysicalEdit(t *testing.T) {
	s, c, sam, ana := roomFixture(t)
	const p = "login.go"
	roomFile(t, sam, p)
	if _, err := s.Claim(sam, p, "login", nil); err != nil {
		t.Fatal(err)
	}
	if a := only(t, s.Who(ana, []string{p}, nil)); a.PhysicalEdit {
		t.Fatalf("claim alone stopped an editor: %+v", a)
	}
	edit(t, s, ana, p)
	if a := only(t, s.Who(sam, []string{p}, nil)); !a.PhysicalEdit {
		t.Fatalf("claim overrode actual edit: %+v", a)
	}
	c.t = c.t.Add(time.Minute)
	edit(t, s, sam, p)
	c.t = c.t.Add(time.Minute)
	edit(t, s, ana, p)
	if a := only(t, s.Who(sam, []string{p}, nil)); !a.PhysicalEdit {
		t.Fatalf("claim overrode more recent edit: %+v", a)
	}
}
