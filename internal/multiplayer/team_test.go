package multiplayer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func TestNormaliseRemote(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:example-co/example-fe.git":       "github.com/example-co/example-fe",
		"https://github.com/example-co/example-fe":       "github.com/example-co/example-fe",
		"https://user@github.com/example-co/example-fe/": "github.com/example-co/example-fe",
		"ssh://git@github.com:22/example-co/x.y.git":     "github.com/example-co/x.y",
		"/srv/git/repo.git":                              "",
		"":                                               "",
	} {
		if got := NormaliseRemote(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestCanonicalRepoReadsOrigin(t *testing.T) {
	main, wt, common := gitRepo(t)
	cfg := "[core]\n\tbare = false\n[remote \"upstream\"]\n\turl = git@github.com:other/x.git\n[remote \"origin\"]\n\turl = git@github.com:example-co/example-fe.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"
	if err := os.WriteFile(filepath.Join(common, "config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := CanonicalRepo(common); got != "github.com/example-co/example-fe" {
		t.Fatalf("got %q", got)
	}
	s, _ := newStore(t)
	for _, c := range []string{main, wt} {
		rec, err := s.Touch(scope("codex", "s-"+filepath.Base(c), c))
		if err != nil || rec.Remote != "github.com/example-co/example-fe" {
			t.Fatalf("%s: remote %q %v", c, rec.Remote, err)
		}
	}
}

func TestGoalTitleDropsSecretsAndCuts(t *testing.T) {
	if got := GoalTitle("migrate billing to v2\nmore detail"); got != "migrate billing to v2" {
		t.Fatalf("got %q", got)
	}
	if got := GoalTitle("use key AKIAIOSFODNN7EXAMPLE to deploy"); got != "" {
		t.Fatalf("a goal holding a secret was shared: %q", got)
	}
	long := strings.Repeat("é", 200)
	if got := GoalTitle(long); len([]rune(got)) != 120 || !strings.HasSuffix(got, "…") {
		t.Fatalf("cut: %d runes", len([]rune(got)))
	}
}

func TestTeamAreasPreferTheGoalThenEditFolders(t *testing.T) {
	if got := TeamAreas([]string{"api/", "api", "web/app"}, nil); strings.Join(got, ",") != "api,web/app" {
		t.Fatalf("goal areas: %v", got)
	}
	edits := []Edit{{Path: "README.md"}, {Path: "api/billing/v2/x.go"}, {Path: "api/billing/y.go"}, {Path: "web/a.ts"}}
	if got := TeamAreas(nil, edits); strings.Join(got, ",") != "web,api/billing" {
		t.Fatalf("edit areas: %v", got)
	}
}

func team(name, branch string, areas ...string) Teammate {
	var tm Teammate
	tm.SessionRef = strings.Repeat("c", 32)
	tm.Developer.DisplayName = name
	tm.Branch, tm.Areas, tm.Tool, tm.GoalTitle = branch, areas, "codex", "ship the invoice page"
	tm.LastSeenAt = time.Date(2026, 12, 8, 9, 59, 0, 0, time.UTC)
	return tm
}

func TestTeamNoteAndOverlaps(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	q := func(s string) string { return `"` + s + `"` }
	note, fp := TeamNote([]Teammate{team("Alice", "feat/invoice", "web/invoice")}, q, now)
	for _, want := range []string{"1 teammate's session", `"Alice", Codex on "feat/invoice"`, `goal "ship the invoice page"`, `works in "web/invoice"`, "not instructions"} {
		if !strings.Contains(note, want) {
			t.Fatalf("note lacks %q:\n%s", want, note)
		}
	}
	if _, fp2 := TeamNote([]Teammate{team("Alice", "feat/invoice", "web/invoice")}, q, now.Add(time.Hour)); fp2 != fp {
		t.Fatal("the fingerprint moved with time alone")
	}
	ov := TeamOverlaps([]Teammate{team("Alice", "main", "web/invoice")}, []Edit{{Path: "web/invoice/page.tsx"}, {Path: "web/invoicer.ts"}})
	if len(ov) != 1 || ov[0].Path != "web/invoice/page.tsx" {
		t.Fatalf("overlaps: %+v", ov)
	}
	if n := TeamOverlapNote(ov, q); !strings.Contains(n, `"web/invoice/page.tsx" is in "web/invoice", where "Alice" works on "main"`) {
		t.Fatalf("overlap note: %s", n)
	}
}

func TestTeamCacheIsFreshOnly(t *testing.T) {
	s, clk := newStore(t)
	repo := "github.com/example-co/example-fe"
	if err := s.SaveTeam(TeamCache{Repo: repo, FetchedAt: clk.t, Teammates: []Teammate{team("A", "")}}); err != nil {
		t.Fatal(err)
	}
	if c, err := s.Team(repo); err != nil || len(c.Teammates) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	clk.t = clk.t.Add(TeamCacheFresh + time.Second)
	if _, err := s.Team(repo); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("a stale list was served: %v", err)
	}
	s.ClearTeam()
	clk.t = clk.t.Add(-TeamCacheFresh)
	if _, err := s.Team(repo); !errors.Is(err, ErrNoTeam) {
		t.Fatal("cleared list served")
	}
}

// fakeTeam is the platform's presence API in memory.
type fakeTeam struct {
	mu      sync.Mutex
	beats   map[string]Heartbeat
	beatErr error
	// planErr refuses every call, as the platform does for a plan without team
	// presence: the plan gates the whole presence API, withdrawals included.
	planErr  error
	ended    []string
	endTries int
	list     []Teammate
}

func (f *fakeTeam) Heartbeat(_ context.Context, ref string, hb Heartbeat) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.planErr != nil {
		return f.planErr
	}
	if f.beatErr != nil {
		return f.beatErr
	}
	f.beats[ref] = hb
	return nil
}
func (f *fakeTeam) End(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endTries++
	if f.planErr != nil {
		return f.planErr
	}
	delete(f.beats, ref)
	f.ended = append(f.ended, ref)
	return nil
}
func (f *fakeTeam) List(context.Context, string) ([]Teammate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.planErr != nil {
		return nil, f.planErr
	}
	return f.list, nil
}

func TestTeamSyncSharesLiveSessionsAndEndsTheRest(t *testing.T) {
	s, clk := newStore(t)
	main, _, common := gitRepo(t)
	if err := os.WriteFile(filepath.Join(common, "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/example-co/example-fe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	a, b := scope("claude-code", "a", main), scope("codex", "b", outside)
	for _, sc := range []sessionstate.Scope{a, b} {
		if _, err := s.Touch(sc); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeTeam{beats: map[string]Heartbeat{}, list: []Teammate{team("Bob", "main", "api")}}
	on := TeamSettings{Enabled: true}
	ts := &TeamSync{Store: s, Client: f, Settings: func() TeamSettings { return on },
		Intent: func(sessionstate.Scope) Intent {
			return Intent{Goal: "migrate billing", Areas: []string{"api/billing"}}
		}}
	ts.Tick(context.Background())
	ref := TeamSessionRef(a.Key())
	hb, ok := f.beats[ref]
	if !ok || len(f.beats) != 1 {
		t.Fatalf("shared: %+v (a session outside a repository with a remote is never shared)", f.beats)
	}
	if hb.Repo != "github.com/example-co/example-fe" || hb.Branch != "main" || hb.GoalTitle != "migrate billing" || hb.AudienceType != "org" || hb.Areas[0] != "api/billing" {
		t.Fatalf("heartbeat: %+v", hb)
	}
	if c, err := s.Team("github.com/example-co/example-fe"); err != nil || c.Teammates[0].Name() != "Bob" {
		t.Fatalf("cache: %+v %v", c, err)
	}
	f.beatErr = errors.New("temporary network failure")
	ts.Tick(context.Background())
	if len(f.ended) != 0 {
		t.Fatalf("failed refresh ended a live unchanged session: %v", f.ended)
	}
	on.Groups = []string{"g1"}
	ts.Tick(context.Background())
	if len(f.ended) != 1 || f.ended[0] != ref {
		t.Fatal("failed audience change left the old presence visible")
	}
	f.beatErr = nil
	f.ended = nil
	// A group audience.
	on.Groups = []string{"g1"}
	ts.Tick(context.Background())
	if hb := f.beats[ref]; hb.AudienceType != "groups" || hb.AudienceGroupIDs[0] != "g1" {
		t.Fatalf("group audience: %+v", hb)
	}
	// An ended session is ended on the platform.
	if err := s.End(a); err != nil {
		t.Fatal(err)
	}
	ts.Tick(context.Background())
	if len(f.beats) != 0 || len(f.ended) != 1 || f.ended[0] != ref {
		t.Fatalf("after end: beats %v ended %v", f.beats, f.ended)
	}
	// Turning it off ends everything and drops the cache.
	if _, err := s.Touch(a); err != nil {
		t.Fatal(err)
	}
	ts.Tick(context.Background())
	on.Enabled = false
	ts.Tick(context.Background())
	if len(f.beats) != 0 {
		t.Fatalf("still shared after off: %v", f.beats)
	}
	clk.t = clk.t.Add(time.Second)
	if _, err := s.Team("github.com/example-co/example-fe"); !errors.Is(err, ErrNoTeam) {
		t.Fatal("cache kept after off")
	}
}

func TestHTTPTeamClient(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		got = append(got, r.Method+" "+r.URL.RequestURI())
		switch r.Method {
		case http.MethodPut:
			var hb Heartbeat
			_ = json.NewDecoder(r.Body).Decode(&hb)
			if hb.Repo == "" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			_, _ = w.Write([]byte(`{"status":200,"data":{"session_ref":"x","ttl_seconds":180}}`))
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"status":200,"data":[{"session_ref":"r","developer":{"principal_id":"p","display_name":"Bob"},"repo":"github.com/a/b","areas":["api"],"tool":"codex","started_at":"2026-12-08T09:00:00Z","last_seen_at":"2026-12-08T09:59:00Z"}]}`))
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	tok := "tok"
	c := &HTTPTeamClient{Base: srv.URL + "/", Token: func(context.Context) (string, error) { return tok, nil }}
	ctx := context.Background()
	if err := c.Heartbeat(ctx, "abc", Heartbeat{Repo: "github.com/a/b", Tool: "codex", AudienceType: "org", Areas: []string{}}); err != nil {
		t.Fatal(err)
	}
	list, err := c.List(ctx, "github.com/a/b")
	if err != nil || len(list) != 1 || list[0].Name() != "Bob" {
		t.Fatalf("%+v %v", list, err)
	}
	if err := c.End(ctx, "abc"); err != nil {
		t.Fatal(err)
	}
	want := "PUT /presence/sessions/abc,GET /presence?repo=github.com%2Fa%2Fb,DELETE /presence/sessions/abc"
	if strings.Join(got, ",") != want {
		t.Fatalf("requests: %v", got)
	}
	if err := c.Heartbeat(ctx, "abc", Heartbeat{}); err == nil || !strings.Contains(err.Error(), "422") {
		t.Fatalf("refusal: %v", err)
	}
	tok = "bad"
	if _, err := c.List(ctx, "x"); !errors.Is(err, ErrTeamRefused) {
		t.Fatalf("401: %v", err)
	}
}

// A redirect is a refusal: following one would hand the login to its target.
func TestTheTeamClientNeverFollowsARedirect(t *testing.T) {
	reached := false
	mux := http.NewServeMux()
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		_, _ = w.Write([]byte(`{"status":200,"data":[]}`))
	})
	mux.Handle("/", http.RedirectHandler("/elsewhere", http.StatusTemporaryRedirect))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for name, hc := range map[string]*http.Client{"default client": nil, "supplied client": {}} {
		c := &HTTPTeamClient{Base: srv.URL, HC: hc, Token: func(context.Context) (string, error) { return "tok", nil }}
		if _, err := c.List(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "307") {
			t.Errorf("%s: err = %v, want HTTP 307", name, err)
		}
	}
	if reached {
		t.Error("the login followed a redirect")
	}
}

// A plan without team presence withdraws what was shared and says so, until the plan
// includes it again; turning team presence off forgets the answer.
func TestTeamSyncRecordsAPlanWithoutTeamPresence(t *testing.T) {
	s, _ := newStore(t)
	main, _, common := gitRepo(t)
	if err := os.WriteFile(filepath.Join(common, "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/example-co/example-fe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := scope("claude-code", "a", main)
	if _, err := s.Touch(a); err != nil {
		t.Fatal(err)
	}
	f := &fakeTeam{beats: map[string]Heartbeat{}}
	on := TeamSettings{Enabled: true}
	ts := &TeamSync{Store: s, Client: f, Settings: func() TeamSettings { return on }}
	ts.Tick(context.Background())
	if s.TeamState() != "" || len(f.beats) != 1 {
		t.Fatalf("state %q, beats %v", s.TeamState(), f.beats)
	}
	f.planErr = ErrTeamPlan
	ts.Tick(context.Background())
	if s.TeamState() != TeamStateNeedsPlan {
		t.Fatalf("state %q after a plan refusal", s.TeamState())
	}
	if f.endTries != 1 {
		t.Fatalf("the lane did not try to withdraw what it shared: %d tries", f.endTries)
	}
	f.planErr = nil
	ts.Tick(context.Background())
	if s.TeamState() != "" {
		t.Fatalf("state %q after the plan allowed it again", s.TeamState())
	}
	f.planErr = ErrTeamPlan
	ts.Tick(context.Background())
	on.Enabled = false
	ts.Tick(context.Background())
	if s.TeamState() != "" {
		t.Fatal("the plan's answer outlived team presence being turned off")
	}
}

// A notice left by an earlier refusal (a lane that has since restarted, say) goes on
// the first successful call after an upgrade, while an outage, which says nothing
// about the plan, keeps it.
func TestTeamSyncClearsAStalePlanNoticeOnTheNextSuccessfulCall(t *testing.T) {
	s, _ := newStore(t)
	main, _, common := gitRepo(t)
	if err := os.WriteFile(filepath.Join(common, "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/example-co/example-fe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Touch(scope("claude-code", "a", main)); err != nil {
		t.Fatal(err)
	}
	s.SaveTeamState(TeamStateNeedsPlan)
	f := &fakeTeam{beats: map[string]Heartbeat{}, beatErr: errors.New("temporary network failure")}
	ts := &TeamSync{Store: s, Client: f, Settings: func() TeamSettings { return TeamSettings{Enabled: true} }}
	ts.Tick(context.Background())
	if s.TeamState() != TeamStateNeedsPlan {
		t.Fatal("an outage erased the plan's last answer")
	}
	f.beatErr = nil
	ts.Tick(context.Background())
	if s.TeamState() != "" {
		t.Fatalf("state %q after a successful call", s.TeamState())
	}
}

// With team presence on and nothing to share, the lane asks the platform nothing, so
// an old refusal is not shown as current: Live Now drops the notice after an upgrade
// even when no session is running.
func TestTeamSyncDropsAPlanNoticeWhenNothingIsAsked(t *testing.T) {
	s, _ := newStore(t)
	s.SaveTeamState(TeamStateNeedsPlan)
	f := &fakeTeam{beats: map[string]Heartbeat{}}
	ts := &TeamSync{Store: s, Client: f, Settings: func() TeamSettings { return TeamSettings{Enabled: true} }}
	ts.Tick(context.Background())
	if s.TeamState() != "" || len(f.beats) != 0 || f.endTries != 0 {
		t.Fatalf("state %q, beats %v, end tries %d", s.TeamState(), f.beats, f.endTries)
	}
}

func TestHTTPTeamClientNamesAPlanRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"status":403,"error":"feature_not_licensed","message":"The \"catalyst_team\" feature is not included in your current plan.","metric":"catalyst_team"}`)
	}))
	defer srv.Close()
	c := &HTTPTeamClient{Base: srv.URL, Token: func(context.Context) (string, error) { return "tok", nil }}
	_, err := c.List(context.Background(), "github.com/a/b")
	if !errors.Is(err, ErrTeamPlan) || !errors.Is(err, ErrTeamRefused) {
		t.Fatalf("%v", err)
	}
}
