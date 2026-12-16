//go:build darwin || linux

package vaultlane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vault"
)

// fakeTeam is the Team Vault: it lists accounts, records requests and hands out material.
type fakeTeam struct {
	mu       sync.Mutex
	accounts []model.VaultAccount
	listErr  error
	approved bool // grants are approved at once (not a sensitive account)
	pending  bool // Fetch answers ErrTeamPending
	material map[string]string
	expires  time.Time
	asks     []model.VaultAsk
	fetched  []string
	reqErr   error
}

func (f *fakeTeam) Accounts(context.Context) ([]model.VaultAccount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.VaultAccount(nil), f.accounts...), f.listErr
}

func (f *fakeTeam) Request(_ context.Context, _ model.VaultAccount, ask model.VaultAsk) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reqErr != nil {
		return "", false, f.reqErr
	}
	f.asks = append(f.asks, ask)
	return "tg-1", f.approved, nil
}

func (f *fakeTeam) Fetch(_ context.Context, _ model.VaultAccount, id string) (vault.Material, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending {
		return nil, time.Time{}, ErrTeamPending
	}
	f.fetched = append(f.fetched, id)
	m := vault.Material{}
	for k, v := range f.material {
		m[k] = v
	}
	return m, f.expires, nil
}

func (f *fakeTeam) set(fn func(*fakeTeam)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

func newTeamHarness(t *testing.T, team *fakeTeam) *harness {
	t.Helper()
	h := &harness{t: t, clock: &clock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}, starts: map[int]uint64{},
		logs: &bytes.Buffer{}, dir: t.TempDir()}
	k := h.open()
	k.team = team
	h.k = k
	t.Cleanup(k.Close)
	k.refreshTeam(context.Background())
	return h
}

// answerTeam approves as the app does for a team account: Touch ID only, no secret.
func (h *harness) answerTeam(a *model.Approval) (*api.ApprovalResp, error) {
	h.t.Helper()
	yes := true
	out, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &yes, VaultShown: a.Vault})
	r, _ := out.(*api.ApprovalResp)
	return r, err
}

func TestTeamAPIKeyIsListedAndServedThroughTheProxy(t *testing.T) {
	var mu sync.Mutex
	var gotKey string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotKey = r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	}))
	defer up.Close()
	team := &fakeTeam{approved: true, material: map[string]string{"key": "sk-team-secret"},
		accounts: []model.VaultAccount{{Name: "team.openai", Kind: model.VaultAPIKey, APIURL: up.URL + "/v1",
			KeyEnv: "OPENAI_API_KEY", BaseEnv: "OPENAI_BASE_URL", Team: &model.VaultTeam{ID: "acc-1"}}}}
	// An https address is required of a team account; the fake upstream is plain http.
	team.accounts[0].APIURL = strings.Replace(team.accounts[0].APIURL, "http://", "https://", 1)
	h := newTeamHarness(t, team)
	h.k.mu.Lock()
	if len(h.k.teamAccts) != 1 {
		h.k.mu.Unlock()
		t.Fatalf("team accounts: %v", h.k.teamAccts)
	}
	h.k.teamAccts["team.openai"].APIURL = up.URL + "/v1" // reach the test server
	h.k.mu.Unlock()
	out, err := h.do(agent("s1"), "/vault/list", api.Req{})
	if err != nil || len(out.(*api.VaultListResp).Accounts) != 1 {
		t.Fatalf("list: %v %v", out, err)
	}
	s1 := agent("s1")
	a, _ := h.ask(s1, api.Req{Account: "team.openai"})
	if a == nil {
		t.Fatal("no approval asked")
	}
	if _, err := h.answerTeam(a); err != nil {
		t.Fatal(err)
	}
	_, g := h.ask(s1, api.Req{Account: "team.openai"})
	if g == nil {
		t.Fatal("not granted")
	}
	tok := g.Env["OPENAI_API_KEY"]
	if strings.Contains(tok, "sk-team") || !strings.HasPrefix(tok, "obxv_") {
		t.Fatalf("the agent holds the key: %v", g.Env)
	}
	req, _ := http.NewRequest("GET", g.Env["OPENAI_BASE_URL"]+"/models", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || gotKey != "Bearer sk-team-secret" {
		t.Fatalf("through the proxy: %d %q", resp.StatusCode, gotKey)
	}
	if len(team.asks) != 1 || team.asks[0].Purpose == "" || len(team.fetched) != 1 {
		t.Fatalf("asks %v fetched %v", team.asks, team.fetched)
	}
	raw, _ := os.ReadFile(filepath.Join(h.dir, StateFile))
	if strings.Contains(string(raw), "sk-team") || strings.Contains(string(raw), `"team.openai":`) {
		t.Fatalf("the record holds the team account or its key: %s", raw)
	}
}

func TestSensitiveTeamGrantWaitsForAnApprover(t *testing.T) {
	team := &fakeTeam{pending: true, expires: time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC),
		material: map[string]string{"token": "ghs_team"},
		accounts: []model.VaultAccount{{Name: "team.gh", Kind: model.VaultGitHub, Repos: []string{"github.com/acme/api"},
			Permissions: map[string]string{"contents": "write"}, Team: &model.VaultTeam{ID: "acc-2", Sensitive: true}}}}
	h := newTeamHarness(t, team)
	s1 := agent("s1")
	a, _ := h.ask(s1, api.Req{Account: "team.gh", Scope: "contents:read"})
	r, err := h.answerTeam(a)
	if err != nil || r.Approval.State != stateAwaiting || r.Approval.TeamGrant != "tg-1" {
		t.Fatalf("answer: %+v %v", r, err)
	}
	// Asking again while it waits is the same request, not a new one.
	if again, _ := h.ask(s1, api.Req{Account: "team.gh", Scope: "contents:read"}); again == nil || again.ID != a.ID {
		t.Fatalf("asked again: %+v", again)
	}
	h.k.collectTeam(context.Background())
	if st := h.approval(a.ID).State; st != stateAwaiting {
		t.Fatalf("still undecided, state %s", st)
	}
	team.set(func(f *fakeTeam) { f.pending = false })
	h.k.collectTeam(context.Background())
	if st := h.approval(a.ID).State; st != "approved" {
		t.Fatalf("decided, state %s (%s)", st, h.approval(a.ID).Error)
	}
	_, g := h.ask(s1, api.Req{Account: "team.gh", Scope: "contents:read"})
	if g == nil || g.Env["GH_TOKEN"] != "ghs_team" || !g.Grant.Expires.Equal(team.expires) {
		t.Fatalf("grant: %+v", g)
	}
}

func TestATeamAccountThatGoesAwayEndsItsGrants(t *testing.T) {
	team := &fakeTeam{approved: true, material: map[string]string{
		"AWS_ACCESS_KEY_ID": "AKIA", "AWS_SECRET_ACCESS_KEY": "s", "AWS_SESSION_TOKEN": "t"},
		accounts: []model.VaultAccount{{Name: "team.aws", Kind: model.VaultAWS, Region: "eu-west-1",
			Scopes: []string{"arn:aws:iam::123456789012:role/dev"}, Team: &model.VaultTeam{ID: "acc-3"}}}}
	h := newTeamHarness(t, team)
	s1 := agent("s1")
	a, _ := h.ask(s1, api.Req{Account: "team.aws"})
	if _, err := h.answerTeam(a); err != nil {
		t.Fatal(err)
	}
	_, g := h.ask(s1, api.Req{Account: "team.aws"})
	if g == nil || g.Env["AWS_REGION"] != "eu-west-1" {
		t.Fatalf("grant %+v", g)
	}
	// The platform being unreachable keeps what is known.
	team.set(func(f *fakeTeam) { f.listErr = errors.New("offline") })
	h.k.refreshTeam(context.Background())
	if h.grant(g.Grant.ID).Ended != nil {
		t.Fatal("an unreachable platform ended a grant")
	}
	team.set(func(f *fakeTeam) { f.listErr, f.accounts = nil, nil })
	h.k.refreshTeam(context.Background())
	if h.grant(g.Grant.ID).Ended == nil {
		t.Fatal("a removed team account's grant goes on")
	}
}

func TestTeamNamesAreTheTeamVaults(t *testing.T) {
	team := &fakeTeam{reqErr: errors.New("this machine is not enrolled for you"),
		accounts: []model.VaultAccount{{Name: "team.k", Kind: model.VaultAPIKey, APIURL: "https://api.example.com",
			Team: &model.VaultTeam{ID: "acc-4"}}}}
	h := newTeamHarness(t, team)
	if _, err := h.do(theApp, "/vault/accounts", api.Req{VaultAccounts: []model.VaultAccount{
		{Name: "team.k", Kind: model.VaultPassword}}}); err == nil {
		t.Fatal("a local account took a team name")
	}
	a, _ := h.ask(agent("s1"), api.Req{Account: "team.k"})
	if _, err := h.answerTeam(a); err == nil || !strings.Contains(err.Error(), "not enrolled") {
		t.Fatalf("a refused request: %v", err)
	}
	if st := h.approval(a.ID).State; st != "failed" {
		t.Fatalf("state %s", st)
	}
	// A team account written into the record by hand is not loaded.
	raw := `{"accounts":{"team.k":{"name":"team.k","kind":"password"}},"grants":[]}`
	if err := os.WriteFile(filepath.Join(h.dir, StateFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	k := New(Options{Dir: h.dir, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	defer k.Close()
	if len(k.accounts) != 0 {
		t.Fatalf("loaded %v", k.accounts)
	}
}

type refreshDuringRequest struct {
	TeamSource
	refresh func()
}

func (s refreshDuringRequest) Request(ctx context.Context, acct model.VaultAccount, ask model.VaultAsk) (string, bool, error) {
	s.refresh()
	return s.TeamSource.Request(ctx, acct, ask)
}

func TestAccountChangeDuringRequestCannotResumeWithReplacement(t *testing.T) {
	team := &fakeTeam{accounts: []model.VaultAccount{{Name: "team.shared", Kind: model.VaultAPIKey, APIURL: "https://api.example.com", Team: &model.VaultTeam{ID: "old"}}}}
	h := newTeamHarness(t, team)
	a, _ := h.ask(agent("s1"), api.Req{Account: "team.shared"})
	h.k.team = refreshDuringRequest{TeamSource: team, refresh: func() {
		team.set(func(f *fakeTeam) { f.accounts[0].Team = &model.VaultTeam{ID: "new"} })
		h.k.refreshTeam(t.Context())
	}}
	r, err := h.answerTeam(a)
	if err != nil || r.Approval.State != "failed" {
		t.Fatalf("approved request rebound to a replacement: %+v, %v", r, err)
	}
	h.k.collectTeam(t.Context())
	if len(team.fetched) != 0 {
		t.Fatalf("fetched a grant for a changed account: %v", team.fetched)
	}
}

// A plan without the Team Vault is an answer, not an outage: the lane says so, ends the
// grants it gave from team accounts, and offers them again once the plan includes them.
func TestAPlanWithoutTheTeamVaultEndsItsGrants(t *testing.T) {
	acct := model.VaultAccount{Name: "team.aws", Kind: model.VaultAWS, Region: "eu-west-1",
		Scopes: []string{"arn:aws:iam::123456789012:role/dev"}, Team: &model.VaultTeam{ID: "acc-9"}}
	team := &fakeTeam{approved: true, material: map[string]string{
		"AWS_ACCESS_KEY_ID": "AKIA", "AWS_SECRET_ACCESS_KEY": "s", "AWS_SESSION_TOKEN": "t"},
		accounts: []model.VaultAccount{acct}}
	h := newTeamHarness(t, team)
	s1 := agent("s1")
	a, _ := h.ask(s1, api.Req{Account: "team.aws"})
	if _, err := h.answerTeam(a); err != nil {
		t.Fatal(err)
	}
	_, g := h.ask(s1, api.Req{Account: "team.aws"})
	if g == nil {
		t.Fatal("no grant")
	}

	team.set(func(f *fakeTeam) { f.listErr = fmt.Errorf("listing: %w", ErrTeamPlan) })
	h.k.refreshTeam(context.Background())
	h.k.mu.Lock()
	status, left := h.k.teamStatus(), len(h.k.teamAccts)
	h.k.mu.Unlock()
	if status != "needs_plan" || left != 0 {
		t.Fatalf("status %q, %d team accounts still offered", status, left)
	}
	if h.grant(g.Grant.ID).Ended == nil {
		t.Fatal("a grant from a team account outlived the plan that allowed it")
	}

	team.set(func(f *fakeTeam) { f.listErr = nil })
	h.k.refreshTeam(context.Background())
	h.k.mu.Lock()
	status, left = h.k.teamStatus(), len(h.k.teamAccts)
	h.k.mu.Unlock()
	if status != "connected" || left != 1 {
		t.Fatalf("after the upgrade: status %q, %d team accounts", status, left)
	}
}
