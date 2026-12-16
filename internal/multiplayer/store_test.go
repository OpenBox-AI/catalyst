package multiplayer

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newStore(t *testing.T) (*Store, *fakeClock) {
	t.Helper()
	c := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	return &Store{Dir: filepath.Join(t.TempDir(), "sessions"), Now: c.now}, c
}

func scope(provider, sid, checkout string) sessionstate.Scope {
	return sessionstate.Scope{Provider: provider, AgentID: "agent", Checkout: checkout, SessionID: sid}
}

// gitRepo makes a repository with one linked worktree, by hand (no git
// binary needed), and returns the main checkout, the worktree and the
// common dir.
func gitRepo(t *testing.T) (main, wt, common string) {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	main = filepath.Join(root, "repo")
	common = filepath.Join(main, ".git")
	wt = filepath.Join(root, "repo-wt")
	wtGit := filepath.Join(common, "worktrees", "repo-wt")
	for _, d := range []string{common, wtGit, wt} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(common, "HEAD"), "ref: refs/heads/main\n")
	write(filepath.Join(wtGit, "HEAD"), "ref: refs/heads/feat/billing\n")
	write(filepath.Join(wtGit, "commondir"), "../..\n")
	write(filepath.Join(wt, ".git"), "gitdir: "+wtGit+"\n")
	return main, wt, common
}

func TestIdentifySharesTheRepositoryAcrossWorktrees(t *testing.T) {
	main, wt, common := gitRepo(t)
	r1, b1 := Identify(main)
	r2, b2 := Identify(filepath.Join(wt))
	if r1 != common || r2 != common {
		t.Fatalf("repo: main %q, worktree %q, want both %q", r1, r2, common)
	}
	if b1 != "main" || b2 != "feat/billing" {
		t.Fatalf("branches: %q, %q", b1, b2)
	}
	sub := filepath.Join(main, "internal", "x")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if r, _ := Identify(sub); r != common {
		t.Fatalf("a directory inside the repository: %q", r)
	}
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	if r, b := Identify(outside); r != outside || b != "" {
		t.Fatalf("outside git: %q %q", r, b)
	}
}

func TestIdentifyAgreesWithGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "r")
	run := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run(repo, "init", "-q", "-b", "trunk")
	run(repo, "commit", "-q", "--allow-empty", "-m", "x")
	run(repo, "worktree", "add", "-q", "-b", "side", filepath.Join(root, "w"))
	r1, b1 := Identify(repo)
	r2, b2 := Identify(filepath.Join(root, "w"))
	if r1 != r2 || b1 != "trunk" || b2 != "side" {
		t.Fatalf("got %q %q / %q %q", r1, b1, r2, b2)
	}
}

func TestPeersAreLiveSessionsOfTheSameRepository(t *testing.T) {
	s, clk := newStore(t)
	main, wt, _ := gitRepo(t)
	other, _ := filepath.EvalSymlinks(t.TempDir())
	me := scope("claude-code", "s-me", main)
	codex := scope("codex", "s-codex", wt)
	elsewhere := scope("codex", "s-else", other)
	rec, err := s.Touch(me)
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range []sessionstate.Scope{codex, elsewhere} {
		if _, err := s.Touch(sc); err != nil {
			t.Fatal(err)
		}
	}
	peers := s.Peers(rec)
	if len(peers) != 1 || peers[0].Scope != codex || peers[0].Branch != "feat/billing" {
		t.Fatalf("peers: %+v", peers)
	}
	if err := s.End(codex); err != nil {
		t.Fatal(err)
	}
	if p := s.Peers(rec); len(p) != 0 {
		t.Fatalf("an ended session is not a peer: %+v", p)
	}
	// A resumed session is live again.
	if _, err := s.Touch(codex); err != nil {
		t.Fatal(err)
	}
	if p := s.Peers(rec); len(p) != 1 {
		t.Fatalf("resumed: %+v", p)
	}
	clk.t = clk.t.Add(LiveFor + time.Minute)
	if p := s.Peers(rec); len(p) != 0 {
		t.Fatalf("a quiet session is not live: %+v", p)
	}
}

func TestAnEditKeepsASessionLive(t *testing.T) {
	s, clk := newStore(t)
	main, _, _ := gitRepo(t)
	me, peer := scope("claude-code", "a", main), scope("codex", "b", main)
	rec, _ := s.Touch(me)
	if _, err := s.Touch(peer); err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(LiveFor - time.Minute)
	if _, err := s.AddEdits(peer, []string{filepath.Join(main, "a.go")}); err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(2 * time.Minute)
	if p := s.Peers(rec); len(p) != 1 {
		t.Fatalf("a session that just edited is live: %+v", p)
	}
}

func TestOverlapsAreRecentEditsOfTheSameFileByAnotherSession(t *testing.T) {
	s, clk := newStore(t)
	main, wt, _ := gitRepo(t)
	me, peer := scope("claude-code", "a", main), scope("codex", "b", wt)
	rec, _ := s.Touch(me)
	if _, err := s.Touch(peer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEdits(peer, []string{filepath.Join(wt, "api", "billing.go"), "/elsewhere/x.go"}); err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(5 * time.Minute)
	mine, err := s.AddEdits(me, []string{filepath.Join(main, "api", "billing.go"), filepath.Join(main, "README.md")})
	if err != nil {
		t.Fatal(err)
	}
	ov := s.Overlaps(rec, mine)
	if len(ov) != 1 || ov[0].Path != "api/billing.go" || ov[0].Peer.Scope != peer {
		t.Fatalf("overlaps: %+v", ov)
	}
	clk.t = clk.t.Add(OverlapWindow)
	if ov := s.Overlaps(rec, mine); len(ov) != 0 {
		t.Fatalf("an old edit is not an overlap: %+v", ov)
	}
	if got := s.Edits(peer.Key()); len(got) != 1 {
		t.Fatalf("an edit outside the checkout is not recorded: %+v", got)
	}
}

func TestEditsKeepOneEntryPerPathAtItsLatestTime(t *testing.T) {
	s, clk := newStore(t)
	main, _, _ := gitRepo(t)
	me := scope("claude-code", "a", main)
	for i := 0; i < 3; i++ {
		if _, err := s.AddEdits(me, []string{filepath.Join(main, "a.go"), filepath.Join(main, "b.go")}); err != nil {
			t.Fatal(err)
		}
		clk.t = clk.t.Add(time.Minute)
	}
	if _, err := s.AddEdits(me, []string{filepath.Join(main, "a.go")}); err != nil {
		t.Fatal(err)
	}
	got := s.Edits(me.Key())
	if len(got) != 2 || got[0].Path != "b.go" || got[1].Path != "a.go" || !got[1].At.Equal(clk.t) {
		t.Fatalf("edits: %+v", got)
	}
}

func TestGCRemovesOldRecordsAndKeepsRecentOnes(t *testing.T) {
	s, clk := newStore(t)
	main, _, _ := gitRepo(t)
	old, cur := scope("codex", "old", main), scope("codex", "cur", main)
	if _, err := s.Touch(old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEdits(old, []string{filepath.Join(main, "x")}); err != nil {
		t.Fatal(err)
	}
	if err := s.End(old); err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(KeepFor + time.Hour)
	if _, err := s.Touch(cur); err != nil {
		t.Fatal(err)
	}
	s.GC(cur.Key())
	if _, err := os.Stat(s.recordPath(old.Key())); !os.IsNotExist(err) {
		t.Fatalf("old record kept: %v", err)
	}
	if _, err := os.Stat(s.editsPath(old.Key())); !os.IsNotExist(err) {
		t.Fatalf("old edits kept: %v", err)
	}
	if _, err := s.Load(cur.Key()); err != nil {
		t.Fatalf("current record removed: %v", err)
	}
}

func TestLoadRefusesARecordFiledUnderAnotherKey(t *testing.T) {
	s, _ := newStore(t)
	main, _, _ := gitRepo(t)
	a, b := scope("codex", "a", main), scope("codex", "b", main)
	if _, err := s.Touch(a); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(s.recordPath(a.Key()))
	if err := os.WriteFile(s.recordPath(b.Key()), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(b.Key()); err == nil {
		t.Fatal("a record copied under another session's name loaded")
	}
	if _, err := s.Load("../x"); err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("a path as a key: %v", err)
	}
}
