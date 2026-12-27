package teamvault

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vault"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// wrap is a payload as the backend answers it: {"status":200,"data":<payload>}.
func wrap(payload string) string { return `{"status":200,"data":` + payload + `}` }

func message(kind string, payload []byte) []byte {
	return append(fmt.Appendf(nil, "openbox-approval/%d\x00%s\x00", approvalsig.Version, kind), payload...)
}

// platform is the Team Vault's endpoints, checking every signed record as the backend does.
type platform struct {
	t      *testing.T
	pub    ed25519.PublicKey
	mu     sync.Mutex
	status string
	grants []map[string]any
	nonces map[string]bool
}

func (p *platform) verify(kind string, rec Signed) map[string]any {
	if err := approvalsig.VerifyWith(p.pub, message(kind, []byte(rec.Payload)), rec.Signature); err != nil {
		p.t.Errorf("%s: bad signature: %v", kind, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(rec.Payload), &out); err != nil {
		p.t.Fatal(err)
	}
	if out["device_id"] != rec.DeviceID || out["v"] != float64(1) {
		p.t.Errorf("payload %v", out)
	}
	n, _ := out["nonce"].(string)
	if len(n) < 16 || p.nonces[n] {
		p.t.Errorf("nonce %q reused or short", n)
	}
	p.nonces[n] = true
	return out
}

func (p *platform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"status":401,"message":"no login"}`)
		return
	}
	var rec Signed
	_ = json.NewDecoder(r.Body).Decode(&rec)
	switch {
	case r.Method == "GET" && r.URL.Path == "/team-vault/accounts":
		_, _ = io.WriteString(w, wrap(`[
		  {"id":"a1","name":"OpenAI (prod)","kind":"api_key","sensitive":false,"status":"active",
		   "config":{"env_name":"OPENAI_API_KEY","api_url":"https://api.openai.com/v1"},"max_ttl_seconds":3600},
		  {"id":"a2","name":"GitHub","kind":"github","sensitive":true,"status":"active",
		   "config":{"repositories":["github.com/acme/api","github.com/acme/web"],"permissions":{"contents":"write"}},"max_ttl_seconds":1800},
		  {"id":"a3","name":"AWS dev","kind":"aws","sensitive":false,"status":"active",
		   "config":{"role_arn":"arn:aws:iam::123456789012:role/dev","region":"eu-west-1"},"max_ttl_seconds":3600},
		  {"id":"a4","name":"Odd","kind":"password","status":"active","config":{}}]`))
	case r.Method == "POST" && r.URL.Path == "/team-vault/grants":
		pl := p.verify(KindGrant, rec)
		p.grants = append(p.grants, pl)
		_, _ = io.WriteString(w, wrap(fmt.Sprintf(`{"id":"g1","status":%q}`, p.status)))
	case r.Method == "GET" && r.URL.Path == "/team-vault/grants/g1":
		_, _ = io.WriteString(w, wrap(fmt.Sprintf(`{"id":"g1","account_id":"a1","status":%q,"decision_note":"not today"}`, p.status)))
	case r.Method == "POST" && r.URL.Path == "/team-vault/grants/g1/credential":
		pl := p.verify(KindFetch, rec)
		if pl["grant_id"] != "g1" {
			p.t.Errorf("fetch names %v", pl["grant_id"])
		}
		_, _ = io.WriteString(w, wrap(`{"grant_id":"g1","credential":{"kind":"api_key","values":{"env_name":"OPENAI_API_KEY","value":"sk-team"},"expires_at":"2026-12-08T11:00:00Z"}}`))
	default:
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"status":404,"message":["no route","really"]}`)
	}
}

func newSource(t *testing.T) (*Source, *platform) {
	t.Helper()
	pub, sk, _ := ed25519.GenerateKey(nil)
	p := &platform{t: t, pub: pub, status: "approved", nonces: map[string]bool{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	home := t.TempDir()
	c := &Client{Base: srv.URL, Token: func(context.Context) (string, error) { return "tok", nil }}
	s := &Source{Client: c, Home: home, Now: func() time.Time { return time.Unix(1_796_000_000, 0) },
		Sign: func(kind string, payload []byte) (string, error) {
			return approvalsig.SignWith(sk, message(kind, payload)), nil
		}}
	return s, p
}

func enrol(t *testing.T, s *Source) {
	t.Helper()
	if err := SaveEnrolment(s.Home, Enrolment{DeviceID: "d1", BackendURL: s.Client.Base}); err != nil {
		t.Fatal(err)
	}
}

func TestAMachineThatIsNotEnrolledListsNoTeamAccounts(t *testing.T) {
	s, _ := newSource(t)
	if list, err := s.Accounts(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("%v %v", list, err)
	}
	if _, _, err := s.Request(context.Background(), model.VaultAccount{Team: &model.VaultTeam{ID: "a1"}}, model.VaultAsk{}); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("request: %v", err)
	}
	if err := SaveEnrolment(s.Home, Enrolment{DeviceID: "d1", BackendURL: "https://elsewhere"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accounts(context.Background()); err == nil || !strings.Contains(err.Error(), "enrolled with") {
		t.Fatalf("another deployment's enrolment: %v", err)
	}
}

func TestAccountsBecomeLaneAccounts(t *testing.T) {
	s, _ := newSource(t)
	enrol(t, s)
	list, err := s.Accounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("accounts %+v", list)
	}
	byName := map[string]model.VaultAccount{}
	for _, a := range list {
		byName[a.Name] = a
		if err := vault.CheckTeamAccount(&a); err != nil {
			t.Fatal(err)
		}
	}
	ai := byName["team.openai-prod"]
	if ai.Kind != model.VaultAPIKey || ai.APIURL != "https://api.openai.com/v1" || ai.KeyEnv != "OPENAI_API_KEY" || ai.MaxMinutes != 60 {
		t.Fatalf("api key %+v", ai)
	}
	gh := byName["team.github"]
	if gh.Kind != model.VaultGitHub || !gh.Team.Sensitive || len(gh.Repos) != 2 || gh.Permissions["contents"] != "write" {
		t.Fatalf("github %+v", gh)
	}
	if aws := byName["team.aws-dev"]; aws.Region != "eu-west-1" || aws.Scopes[0] != "arn:aws:iam::123456789012:role/dev" {
		t.Fatalf("aws %+v", aws)
	}
	if LaneName(strings.Repeat("x", 80)) != "team."+strings.Repeat("x", 43) || LaneName("!!") != "" {
		t.Fatal("lane names")
	}
}

func TestARequestAndFetchAreSignedByThisMachine(t *testing.T) {
	s, p := newSource(t)
	enrol(t, s)
	list, _ := s.Accounts(context.Background())
	var acct model.VaultAccount
	for _, a := range list {
		if a.Kind == model.VaultAPIKey {
			acct = a
		}
	}
	ask := model.VaultAsk{Account: acct.Name, Kind: acct.Kind, Scope: "full", Minutes: 2, Purpose: "list  models",
		Agent: "claude", Session: "claude:abc/def"}
	id, ok, err := s.Request(context.Background(), acct, ask)
	if err != nil || !ok || id != "g1" {
		t.Fatalf("request: %q %v %v", id, ok, err)
	}
	pl := p.grants[0]
	if pl["account_id"] != "a1" || pl["ttl_seconds"] != float64(300) || pl["purpose"] != "claude: list models" ||
		pl["session_ref"] != "claude:abc-def" || pl["issued_at"] != float64(1_796_000_000) {
		t.Fatalf("payload %v", pl)
	}
	m, exp, err := s.Fetch(context.Background(), acct, id)
	if err != nil || m["key"] != "sk-team" || !exp.Equal(time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("fetch: %v %v %v", m, exp, err)
	}
}

func TestFetchFollowsTheGrantsDecision(t *testing.T) {
	s, p := newSource(t)
	enrol(t, s)
	acct := model.VaultAccount{Name: "team.k", Kind: model.VaultAPIKey, Team: &model.VaultTeam{ID: "a1"}}
	p.status = "pending_approval"
	if _, _, err := s.Fetch(context.Background(), acct, "g1"); !errors.Is(err, vaultlane.ErrTeamPending) {
		t.Fatalf("pending: %v", err)
	}
	p.status = "denied"
	if _, _, err := s.Fetch(context.Background(), acct, "g1"); err == nil || !strings.Contains(err.Error(), "not today") {
		t.Fatalf("denied: %v", err)
	}
	p.status = "expired"
	if _, _, err := s.Fetch(context.Background(), acct, "g1"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired: %v", err)
	}
}

func TestGitHubScopeNamesTheAccountsRepositories(t *testing.T) {
	acct := model.VaultAccount{Name: "team.gh", Kind: model.VaultGitHub, Repos: []string{"github.com/acme/api", "github.com/acme/web"},
		Team: &model.VaultTeam{ID: "a2"}}
	sc, err := grantScope(acct, model.VaultAsk{Scope: "contents:read", Repos: []string{"web"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sc)
	if string(raw) != `{"permissions":{"contents":"read"},"repositories":["github.com/acme/web"]}` {
		t.Fatalf("scope %s", raw)
	}
	if _, err := grantScope(acct, model.VaultAsk{Scope: "contents:admin"}); err == nil {
		t.Fatal("admin asked")
	}
	if _, err := grantScope(acct, model.VaultAsk{Scope: "contents:read", Repos: []string{"other"}}); err == nil {
		t.Fatal("a repository outside the account")
	}
}

func TestErrorsCarryThePlatformsReason(t *testing.T) {
	s, _ := newSource(t)
	if _, err := s.Client.Grant(context.Background(), "nope"); err == nil || err.Error() != "the Team Vault refused: no route; really" {
		t.Fatalf("%v", err)
	}
	s.Client.Token = func(context.Context) (string, error) { return "bad", nil }
	var e *Error
	if _, err := s.Client.Accounts(context.Background()); !errors.As(err, &e) || e.Status != 401 || e.Message != "no login" {
		t.Fatalf("%v", err)
	}
	if _, err := s.Client.Enroll(context.Background(), "", "k", ""); err == nil {
		t.Fatal("enrolled without a fresh sign-in")
	}
}

func TestTeamRepositoryApprovalAndSignedScopeKeepTheOwner(t *testing.T) {
	s, p := newSource(t)
	enrol(t, s)
	acct := model.VaultAccount{Name: "team.gh", Kind: model.VaultGitHub, Team: &model.VaultTeam{ID: "a2"}, Repos: []string{"github.com/first/api", "github.com/second/api"}}
	for _, r := range []string{"api", "wrong/api", "github.com/wrong/api"} {
		ask := model.VaultAsk{Purpose: "test", Repos: []string{r}}
		if err := vault.Normalize(&acct, &ask); err == nil {
			t.Errorf("accepted repository %q as %+v", r, ask.Repos)
		}
		if _, err := grantScope(acct, model.VaultAsk{Scope: "contents:read", Repos: []string{r}}); err == nil {
			t.Errorf("would sign repository %q", r)
		}
	}
	for _, r := range []string{"first/api", "github.com/first/api"} {
		ask := model.VaultAsk{Purpose: "test", Repos: []string{r}}
		if err := vault.Normalize(&acct, &ask); err != nil {
			t.Fatal(err)
		}
		if len(ask.Repos) != 1 || ask.Repos[0] != "github.com/first/api" || !strings.Contains(vault.Describe(&ask), ask.Repos[0]) {
			t.Fatalf("incomplete approval %+v", ask)
		}
		if _, _, err := s.Request(t.Context(), acct, ask); err != nil {
			t.Fatal(err)
		}
		wire := p.grants[len(p.grants)-1]["scope"].(map[string]any)["repositories"].([]any)
		if len(wire) != 1 || wire[0] != ask.Repos[0] {
			t.Fatalf("signed %v after approving %v", wire, ask.Repos)
		}
	}
}

func TestCollidingAccountNamesAreUnavailableInEitherOrder(t *testing.T) {
	for _, names := range [][]string{{"Dev API", "dev-api"}, {"dev-api", "Dev API"}, {strings.Repeat("a", 43) + "1", strings.Repeat("a", 43) + "2"}} {
		s, _ := newSource(t)
		rows := []Account{}
		for i, name := range append(names, "Unique") {
			rows = append(rows, Account{ID: fmt.Sprint(i + 1), Name: name, Kind: "api_key", Config: map[string]any{"api_url": "https://example.test"}})
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": rows})
		}))
		t.Cleanup(srv.Close)
		s.Client.Base = srv.URL
		enrol(t, s)
		got, err := s.Accounts(t.Context())
		if err != nil || len(got) != 1 || got[0].Name != "team.unique" {
			t.Errorf("ambiguous accounts available for %v: %+v %v", names, got, err)
		}
	}
}

func TestFetchChecksTheGrantAccountBeforeSigning(t *testing.T) {
	s, _ := newSource(t)
	enrol(t, s)
	s.Sign = func(string, []byte) (string, error) {
		t.Fatal("signed a fetch for a different account")
		return "", nil
	}
	_, _, err := s.Fetch(t.Context(), model.VaultAccount{Team: &model.VaultTeam{ID: "replacement"}}, "g1")
	if err == nil {
		t.Fatal("fetched a different account")
	}
}

// A redirect is a refusal: following one would hand the login to its target.
func TestTheVaultClientNeverFollowsARedirect(t *testing.T) {
	reached := false
	mux := http.NewServeMux()
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		_, _ = io.WriteString(w, wrap(`[]`))
	})
	mux.Handle("/", http.RedirectHandler("/elsewhere", http.StatusTemporaryRedirect))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for name, hc := range map[string]*http.Client{"default client": nil, "supplied client": {}} {
		c := &Client{Base: srv.URL, HC: hc, Token: func(context.Context) (string, error) { return "tok", nil }}
		_, err := c.Accounts(context.Background())
		var e *Error
		if !errors.As(err, &e) || e.Status != http.StatusTemporaryRedirect {
			t.Errorf("%s: err = %v, want HTTP 307", name, err)
		}
	}
	if reached {
		t.Error("the login followed a redirect")
	}
}

// The platform refuses every Team Vault route for a plan without catalyst_team, with the
// billing rejection body its exception filter sends. The client names the plan, not a refusal.
func TestAPlanWithoutTheTeamVaultIsNamed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"status":403,"correlationId":"c-1","error":"feature_not_licensed",`+
			`"message":"The \"catalyst_team\" feature is not included in your current plan.","metric":"catalyst_team"}`)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL, Token: func(context.Context) (string, error) { return "tok", nil }}
	_, err := c.Accounts(context.Background())
	var e *Error
	if !errors.As(err, &e) || !e.NeedsPlan() || !errors.Is(err, vaultlane.ErrTeamPlan) {
		t.Fatalf("%#v", err)
	}
	// The test server is a self-hosted platform: no billing link, only the administrator.
	if !strings.Contains(err.Error(), "team plan") || !strings.Contains(err.Error(), "Ask your OpenBox administrator") ||
		strings.Contains(err.Error(), "https://") {
		t.Fatalf("self-hosted message: %v", err)
	}
	// On the hosted platform the same refusal names its billing page.
	hosted := &Error{Status: http.StatusForbidden, Code: PlanErrorCode, Backend: devconfig.DefaultBackendURL}
	if u := devconfig.PlanUpgradeURL(devconfig.DefaultBackendURL); u == "" || !strings.Contains(hosted.Error(), u) {
		t.Fatalf("hosted message: %v", hosted)
	}
	// Any other refusal is not a plan.
	if errors.Is(&Error{Status: http.StatusForbidden, Message: "Access denied"}, vaultlane.ErrTeamPlan) {
		t.Fatal("a plain refusal read as a plan")
	}
}
