//go:build darwin || linux

package vaultlane

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

type callerKey struct{}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// The OpenBox app, the developer at a terminal, and agents with a process of their own.
var (
	theApp   = api.Caller{PID: 4242, Agent: "you", Session: "you", Human: true, ViaApp: true, App: "OpenBox.app"}
	terminal = api.Caller{PID: 4343, Agent: "you", Session: "you", Human: true, App: "Terminal.app"}
)

func agent(s string) api.Caller {
	pid := 1000
	for _, r := range s {
		pid = pid*31 + int(r)%1000
	}
	pid = 1000 + pid%100000
	return api.Caller{PID: pid + 1, AgentPID: pid, Agent: "claude", Session: "claude:" + s}
}

type harness struct {
	t      *testing.T
	k      *Keeper
	clock  *clock
	starts map[int]uint64
	smu    sync.Mutex
	logs   *bytes.Buffer
	dir    string
}

func newHarness(t *testing.T, accts ...model.VaultAccount) *harness {
	t.Helper()
	t.Cleanup(approvalsigtest.Use())
	h := &harness{t: t, clock: &clock{t: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}, starts: map[int]uint64{},
		logs: &bytes.Buffer{}, dir: t.TempDir()}
	h.k = h.open()
	if _, err := h.do(theApp, "/vault/accounts", api.Req{VaultAccounts: accts}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.k.Close)
	return h
}

func (h *harness) open() *Keeper {
	return New(Options{Dir: h.dir, Now: h.clock.Now, Logger: slog.New(slog.NewTextHandler(&lockedWriter{w: h.logs}, nil)),
		ProxyAddr: "127.0.0.1:0",
		Identify: func(ctx context.Context, _ string, _ int, _ api.Req) api.Caller {
			return ctx.Value(callerKey{}).(api.Caller)
		},
		// Test agents' PIDs are made up: each gets a start time of its own, never a real process's.
		ProcStartID: func(pid int) (uint64, bool) {
			h.smu.Lock()
			defer h.smu.Unlock()
			if h.starts[pid] == 0 {
				h.starts[pid] = uint64(len(h.starts) + 1)
			}
			return h.starts[pid], h.starts[pid] != ^uint64(0)
		}})
}

// exit makes an agent's process gone.
func (h *harness) exit(c api.Caller) {
	h.smu.Lock()
	h.starts[c.AgentPID] = ^uint64(0)
	h.smu.Unlock()
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (h *harness) do(c api.Caller, path string, r api.Req) (any, error) {
	return h.k.HandleCtx(context.WithValue(context.Background(), callerKey{}, c), path, c.PID, r)
}

// ask makes a vault request and returns the approval it waits on, or the grant.
func (h *harness) ask(c api.Caller, r api.Req) (*model.Approval, *api.VaultResp) {
	h.t.Helper()
	if r.Purpose == "" {
		r.Purpose = "log in to staging to check the fix"
	}
	out, err := h.do(c, "/vault/request", r)
	var ea *errApproval
	if errors.As(err, &ea) {
		h.k.mu.Lock()
		defer h.k.mu.Unlock()
		return copyApproval(ea.a), nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return nil, out.(*api.VaultResp)
}

func (h *harness) approval(id string) *model.Approval {
	h.k.mu.Lock()
	defer h.k.mu.Unlock()
	return copyApproval(h.k.approvals[id])
}

func (h *harness) grant(id string) model.VaultGrant {
	h.k.mu.Lock()
	defer h.k.mu.Unlock()
	return *h.k.grant(id)
}

func (h *harness) liveCount() int {
	h.k.mu.Lock()
	defer h.k.mu.Unlock()
	return len(h.k.live)
}

// answer approves or denies as the app does: with the account as saved beside its secret (here
// the lane's own copy) and the request as shown.
func (h *harness) answer(a *model.Approval, approve bool, material map[string]string) error {
	h.t.Helper()
	var saved []model.VaultAccount
	h.k.mu.Lock()
	if p := h.k.accounts[a.Vault.Account]; p != nil {
		saved = []model.VaultAccount{*p}
	}
	h.k.mu.Unlock()
	var box []byte
	// The app answers a request that is not waiting without reading or sending a secret.
	if approve && h.approval(a.ID).State == "pending" {
		box = h.sealed(a.ID, material, saved)
	}
	_, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &approve, Sealed: box, VaultShown: a.Vault})
	return err
}

// sealed asks the lane for its key for approval id, as the app does, and seals material and
// accounts to it.
func (h *harness) sealed(id string, material map[string]string, accounts []model.VaultAccount) []byte {
	h.t.Helper()
	if material == nil && accounts == nil {
		return nil
	}
	c, err := approvalsig.NewChallenge()
	if err != nil {
		h.t.Fatal(err)
	}
	out, err := h.do(theApp, "/vault/offer", api.Req{ApprovalID: id, Challenge: hex.EncodeToString(c[:])})
	if err != nil {
		h.t.Fatalf("offer: %v", err)
	}
	o := out.(*api.OfferResp)
	plain, _ := json.Marshal(api.SealedAnswer{Material: material, VaultAccounts: accounts})
	box, err := approvalsig.SealToProcessOffer(c, id, o.Held, approvalsig.Offer{Key: o.Key, Sig: o.Sig}, plain)
	if err != nil {
		h.t.Fatalf("seal: %v", err)
	}
	return box
}

func (h *harness) grantFor(c api.Caller, r api.Req, material map[string]string) *api.VaultResp {
	h.t.Helper()
	a, _ := h.ask(c, r)
	if a == nil {
		h.t.Fatal("no approval")
	}
	if err := h.answer(a, true, material); err != nil {
		h.t.Fatal(err)
	}
	_, g := h.ask(c, r)
	if g == nil {
		h.t.Fatal("not granted after approval")
	}
	return g
}

var loginAcct = model.VaultAccount{Name: "staging-admin", Kind: model.VaultPassword, Username: "ash", MaxMinutes: 60}

func TestAskApproveReuse(t *testing.T) {
	h := newHarness(t, loginAcct)
	s1 := agent("s1")
	a, _ := h.ask(s1, api.Req{Account: "staging-admin"})
	if a == nil || a.Vault == nil || a.State != "pending" || !strings.Contains(a.What, "the login") {
		t.Fatalf("no approval asked: %+v", a)
	}
	if again, _ := h.ask(s1, api.Req{Account: "staging-admin"}); again == nil || again.ID != a.ID {
		t.Fatal("a second approval for the same ask")
	}
	// Only the app answers: a terminal, or an agent, cannot.
	yes := true
	for _, c := range []api.Caller{terminal, s1} {
		if _, err := h.do(c, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &yes, Material: map[string]string{"password": "x"},
			VaultAccounts: []model.VaultAccount{loginAcct}, VaultShown: a.Vault}); err == nil {
			t.Fatalf("%s answered a vault request", c.App+c.Agent)
		}
	}
	if err := h.answer(a, true, map[string]string{"password": "hunter2"}); err != nil {
		t.Fatal(err)
	}
	if st := h.approval(a.ID).State; st != "approved" {
		t.Fatalf("state %s", st)
	}
	_, got := h.ask(s1, api.Req{Account: "staging-admin"})
	if got == nil || got.Env["OPENBOX_VAULT_PASSWORD"] != "hunter2" || got.Env["OPENBOX_VAULT_USERNAME"] != "ash" {
		t.Fatalf("the same agent asking again: %+v", got)
	}
	if got.Grant.Uses != 1 || got.Grant.Note == "" {
		t.Fatalf("grant record %+v", got.Grant)
	}
	if other, _ := h.ask(agent("s2"), api.Req{Account: "staging-admin"}); other == nil {
		t.Fatal("another session got this session's grant")
	}
	if rev, _ := h.ask(s1, api.Req{Account: "staging-admin", Reveal: true}); rev == nil || !strings.Contains(rev.What, "shown to the agent") {
		t.Fatal("a grant to use covered a request to see")
	}
	// It expires (30 minutes by default).
	h.clock.add(31 * time.Minute)
	h.k.Tick()
	if g := h.grant(got.Grant.ID); g.Ended == nil || g.EndReason != "expired" || h.liveCount() != 0 {
		t.Fatalf("not expired: %+v", g)
	}
	if a, _ := h.ask(s1, api.Req{Account: "staging-admin"}); a == nil {
		t.Fatal("an expired grant was handed out")
	}
}

// Nothing secret reaches the record on disk, the logs, the status or the list.
func TestSecretNeverStoredOrLogged(t *testing.T) {
	var key string
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { key = r.Header.Get("Authorization") }))
	defer up.Close()
	api1 := model.VaultAccount{Name: "openai", Kind: model.VaultAPIKey, APIURL: up.URL + "/v1", KeyEnv: "OPENAI_API_KEY", BaseEnv: "OPENAI_BASE_URL"}
	h := newHarness(t, loginAcct, api1)
	h.k.client = up.Client()
	h.grantFor(agent("s1"), api.Req{Account: "staging-admin"}, map[string]string{"password": "s3cr3t-value"})
	g := h.grantFor(agent("s1"), api.Req{Account: "openai"}, map[string]string{"key": "sk-s3cr3t-key"})
	req, _ := http.NewRequest("GET", g.Env["OPENAI_BASE_URL"]+"/models", nil)
	req.Header.Set("Authorization", "Bearer "+g.Env["OPENAI_API_KEY"])
	if resp, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	if key != "Bearer sk-s3cr3t-key" {
		t.Fatalf("the proxy sent %q", key)
	}
	h.clock.add(2 * time.Hour)
	h.k.Tick()
	status, err := h.do(theApp, "/vault/status", api.Req{})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := h.do(agent("s1"), "/vault/list", api.Req{})
	sj, _ := json.Marshal(status)
	lj, _ := json.Marshal(list)
	disk, err := os.ReadFile(filepath.Join(h.dir, StateFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(h.dir, StateFile)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("vault.json is %v", fi.Mode().Perm())
	}
	for what, b := range map[string][]byte{"vault.json": disk, "logs": h.logs.Bytes(), "status": sj, "list": lj} {
		for _, secret := range []string{"s3cr3t-value", "sk-s3cr3t-key", g.Env["OPENAI_API_KEY"]} {
			if bytes.Contains(b, []byte(secret)) {
				t.Fatalf("a secret is in the %s: %s", what, b)
			}
		}
	}
}

func TestDenyQuiet(t *testing.T) {
	h := newHarness(t, loginAcct)
	a, _ := h.ask(agent("s1"), api.Req{Account: "staging-admin"})
	if err := h.answer(a, false, nil); err != nil || h.approval(a.ID).State != "denied" {
		t.Fatalf("%v %s", err, h.approval(a.ID).State)
	}
	if _, err := h.do(agent("s1"), "/vault/request", api.Req{Account: "staging-admin", Purpose: "again"}); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("asked again right after a denial: %v", err)
	}
	h.clock.add(10 * time.Minute)
	if a2, _ := h.ask(agent("s1"), api.Req{Account: "staging-admin"}); a2 == nil {
		t.Fatal("never allowed to ask again")
	}
}

func TestRefusals(t *testing.T) {
	h := newHarness(t, loginAcct)
	detached := api.Caller{Agent: "detached", Session: "detached"}
	if _, err := h.do(detached, "/vault/request", api.Req{Account: "staging-admin", Purpose: "x"}); err == nil {
		t.Fatal("a detached process asked the vault")
	}
	if _, err := h.do(agent("s1"), "/vault/request", api.Req{Account: "nope", Purpose: "x"}); err == nil || !strings.Contains(err.Error(), "staging-admin") {
		t.Fatalf("unknown account: %v", err)
	}
	if _, err := h.do(agent("s1"), "/vault/request", api.Req{Account: "staging-admin"}); err == nil {
		t.Fatal("asked without saying why")
	}
	for _, c := range []api.Caller{terminal, agent("s1"), detached} {
		if _, err := h.do(c, "/vault/accounts", api.Req{}); err == nil {
			t.Fatalf("accounts changed by %+v", c)
		}
	}
	if _, err := h.do(agent("s1"), "/vault/status", api.Req{}); err == nil {
		t.Fatal("an agent read the developer's vault status")
	}
}

func TestEndsWithSessionAndRevoke(t *testing.T) {
	h := newHarness(t, loginAcct)
	g1 := h.grantFor(agent("s1"), api.Req{Account: "staging-admin"}, map[string]string{"password": "p"})
	g2 := h.grantFor(agent("s2"), api.Req{Account: "staging-admin"}, map[string]string{"password": "p"})
	g3 := h.grantFor(agent("s3"), api.Req{Account: "staging-admin"}, map[string]string{"password": "p"})
	if _, err := h.do(agent("s2"), "/vault/revoke", api.Req{GrantID: g1.Grant.ID}); err == nil {
		t.Fatal("an agent revoked another session's grant")
	}
	if _, err := h.do(terminal, "/vault/revoke", api.Req{GrantID: g2.Grant.ID}); err != nil {
		t.Fatal(err)
	}
	if g := h.grant(g2.Grant.ID); g.Ended == nil || !strings.Contains(g.EndReason, "you") {
		t.Fatalf("not revoked: %+v", g)
	}
	// The agent process exits: its grants end at the next check.
	h.exit(agent("s1"))
	h.clock.add(6 * time.Second)
	h.k.Tick()
	if g := h.grant(g1.Grant.ID); g.Ended == nil || !strings.Contains(g.EndReason, "session ended") {
		t.Fatalf("outlived its agent: %+v", g)
	}
	// The SessionEnd hook ends a session's grants.
	if out, err := h.do(agent("s3"), "/vault/session_end", api.Req{}); err != nil || out.(*api.CountResp).N != 1 {
		t.Fatalf("session end: %v %+v", err, out)
	}
	if g := h.grant(g3.Grant.ID); g.Ended == nil {
		t.Fatalf("outlived its session: %+v", g)
	}
	if h.liveCount() != 0 {
		t.Fatal("a credential is still in memory")
	}
}

// A chat's end ends what its process was given and what it still waits for, under any name the
// requests used, and nothing of another process.
func TestSessionEndCoversTheProcess(t *testing.T) {
	second := loginAcct
	second.Name = "second"
	h := newHarness(t, loginAcct, second)
	for _, name := range []string{"claude", "codex", "muse"} {
		first := agent(name)
		first.Agent, first.Session = name, name+":77"
		hook := first
		hook.Session += ":chat"
		other := agent("o" + name)
		g := h.grantFor(first, api.Req{Account: loginAcct.Name}, map[string]string{"password": "p"})
		kept := h.grantFor(other, api.Req{Account: loginAcct.Name}, map[string]string{"password": "p"})
		waiting, _ := h.ask(first, api.Req{Account: second.Name})
		if want := model.AgentName(name) + " session " + name + ":77 wants "; !strings.HasPrefix(waiting.What, want) {
			t.Errorf("the request is %q, want %q", waiting.What, want)
		}
		if out, err := h.do(hook, "/vault/session_end", api.Req{}); err != nil || out.(*api.CountResp).N != 1 {
			t.Fatalf("%s: session end: %v %+v", name, err, out)
		}
		if h.grant(g.Grant.ID).Ended == nil || h.grant(kept.Grant.ID).Ended != nil {
			t.Errorf("%s: ended the wrong grants", name)
		}
		if n := h.liveCount(); n != 1 {
			t.Errorf("%s: %d credentials in memory, want the other process's", name, n)
		}
		if err := h.answer(waiting, true, map[string]string{"password": "p"}); err != nil || h.approval(waiting.ID).State != "failed" {
			t.Errorf("%s: a request of the ended chat was answered: %v %s", name, err, h.approval(waiting.ID).State)
		}
		if again, _ := h.ask(first, api.Req{Account: second.Name}); again == nil || again.ID == waiting.ID {
			t.Errorf("%s: the next chat got no request of its own", name)
		}
		if _, err := h.do(other, "/vault/session_end", api.Req{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHistoryLimitKeepsActiveGrantsRevocable(t *testing.T) {
	h := newHarness(t, loginAcct)
	for i := 0; i <= keepGrants; i++ {
		h.grantFor(agent(strconv.Itoa(i)), api.Req{Account: loginAcct.Name}, map[string]string{"password": "sample"})
	}
	if out, err := h.do(agent("0"), "/vault/session_end", api.Req{}); err != nil || out.(*api.CountResp).N != 1 {
		t.Fatalf("could not end the oldest live grant: %v %v", out, err)
	}
	h.clock.add(time.Hour)
	h.k.Tick()
	if n := h.liveCount(); n != 0 {
		t.Fatalf("%d expired credentials are still in memory", n)
	}
	if len(h.k.grants) > keepGrants {
		t.Fatalf("ended history has %d records", len(h.k.grants))
	}
}

func TestAccountChangeEndsGrants(t *testing.T) {
	h := newHarness(t, loginAcct)
	g := h.grantFor(agent("s1"), api.Req{Account: "staging-admin"}, map[string]string{"password": "p"})
	changed := loginAcct
	changed.Username = "someone-else"
	if _, err := h.do(theApp, "/vault/accounts", api.Req{VaultAccounts: []model.VaultAccount{changed}}); err != nil {
		t.Fatal(err)
	}
	if h.grant(g.Grant.ID).Ended == nil {
		t.Fatal("a grant outlived a change to its account")
	}
}

// An API key: the agent gets a proxy token and the proxy's address; requests through it reach
// the API with the real key, and stop working when the grant ends.
func TestAPIKeyThroughProxy(t *testing.T) {
	var mu sync.Mutex
	var gotKey string
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotKey = r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	defer up.Close()
	acct := model.VaultAccount{Name: "openai", Kind: model.VaultAPIKey, APIURL: up.URL + "/v1",
		KeyEnv: "OPENAI_API_KEY", BaseEnv: "OPENAI_BASE_URL", Scopes: []string{"read", "full"}}
	h := newHarness(t, acct)
	h.k.client = up.Client()
	g := h.grantFor(agent("s1"), api.Req{Account: "openai", Scope: "read"}, map[string]string{"key": "sk-real-key"})
	tok, base := g.Env["OPENAI_API_KEY"], g.Env["OPENAI_BASE_URL"]
	if strings.Contains(tok, "sk-real") || !strings.HasPrefix(tok, "obxv_") || !strings.HasSuffix(base, "/v1") {
		t.Fatalf("env %v", g.Env)
	}
	call := func(method string) int {
		req, _ := http.NewRequest(method, base+"/models", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := call("GET"); code != 200 || gotKey != "Bearer sk-real-key" {
		t.Fatalf("GET through the proxy: %d, key %q", code, gotKey)
	}
	if code := call("POST"); code != 403 {
		t.Fatalf("a read grant could POST: %d", code)
	}
	if u := h.grant(g.Grant.ID).Uses; u < 3 {
		t.Fatalf("uses %d", u)
	}
	h.clock.add(time.Hour)
	h.k.Tick()
	if code := call("GET"); code != 401 {
		t.Fatalf("an expired grant still works through the proxy: %d", code)
	}
}

// raw_key: the key goes in Authorization with nothing before it (Linear, AssemblyAI).
func TestAPIKeyRaw(t *testing.T) {
	var gotKey string
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gotKey = r.Header.Get("Authorization") }))
	defer up.Close()
	acct := model.VaultAccount{Name: "linear", Kind: model.VaultAPIKey, APIURL: up.URL, RawKey: true,
		KeyEnv: "LINEAR_API_KEY", BaseEnv: "LINEAR_API_URL", Scopes: []string{"full"}}
	h := newHarness(t, acct)
	h.k.client = up.Client()
	g := h.grantFor(agent("s1"), api.Req{Account: "linear"}, map[string]string{"key": "lin_api_real"})
	req, _ := http.NewRequest("POST", g.Env["LINEAR_API_URL"]+"/graphql", nil)
	req.Header.Set("Authorization", g.Env["LINEAR_API_KEY"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || gotKey != "lin_api_real" {
		t.Fatalf("%d, key %q", resp.StatusCode, gotKey)
	}
}

func githubKey(t *testing.T) string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// GitHub: the token is minted when the developer approves, and revoked at GitHub when the
// grant ends: revoked, expired, or its agent gone.
func TestGitHubRevokedOnEnd(t *testing.T) {
	pemKey := githubKey(t)
	var mu sync.Mutex
	revoked := map[string]int{}
	n := 0
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			n++
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"token":"ghs_live`+string(rune('0'+n))+`","expires_at":"2026-12-07T11:30:00Z"}`)
		case http.MethodDelete:
			revoked[r.Header.Get("Authorization")]++
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer gh.Close()
	acct := model.VaultAccount{Name: "gh", Kind: model.VaultGitHub, AppID: "1", InstallationID: "2", APIURL: gh.URL}
	h := newHarness(t, acct)
	h.k.client = gh.Client()
	g := h.grantFor(agent("s1"), api.Req{Account: "gh", Scope: "contents:write", Repos: []string{"widgets"}}, map[string]string{"private_key": pemKey})
	if g.Env["GH_TOKEN"] != "ghs_live1" {
		t.Fatalf("env %v", g.Env)
	}
	if _, again := h.ask(agent("s1"), api.Req{Account: "gh", Scope: "contents:read", Repos: []string{"widgets"}}); again == nil {
		t.Fatal("a narrower ask was not covered")
	}
	if wider, _ := h.ask(agent("s1"), api.Req{Account: "gh", Scope: "contents:write,pull_requests:write", Repos: []string{"widgets"}}); wider == nil {
		t.Fatal("a wider ask was covered")
	}
	if _, err := h.do(agent("s1"), "/vault/revoke", api.Req{GrantID: g.Grant.ID}); err != nil {
		t.Fatal(err)
	}
	// A second grant ends by expiring: revoked at GitHub too, before the token's own hour.
	g2 := h.grantFor(agent("s2"), api.Req{Account: "gh", Scope: "contents:read"}, map[string]string{"private_key": pemKey})
	h.clock.add(31 * time.Minute)
	h.k.Tick()
	h.k.Wait()
	mu.Lock()
	defer mu.Unlock()
	if revoked["Bearer ghs_live1"] != 1 || revoked["Bearer "+g2.Env["GH_TOKEN"]] != 1 {
		t.Fatalf("revoked at GitHub: %v", revoked)
	}
}

func TestMintFailureIsReported(t *testing.T) {
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"There is at least one repository that does not exist"}`)
	}))
	defer gh.Close()
	h := newHarness(t, model.VaultAccount{Name: "gh", Kind: model.VaultGitHub, AppID: "1", InstallationID: "2", APIURL: gh.URL})
	h.k.client = gh.Client()
	a, _ := h.ask(agent("s1"), api.Req{Account: "gh", Repos: []string{"nope"}})
	err := h.answer(a, true, map[string]string{"private_key": githubKey(t)})
	if err == nil || !strings.Contains(err.Error(), "does not exist") || h.approval(a.ID).State != "failed" {
		t.Fatalf("%v, state %s", err, h.approval(a.ID).State)
	}
	st, err := h.do(agent("s1"), "/vault/approval", api.Req{ApprovalID: a.ID})
	if err != nil || st.(*api.ApprovalResp).Error == "" {
		t.Fatalf("the waiting agent is not told why: %v", err)
	}
	if _, err := h.do(agent("s2"), "/vault/approval", api.Req{ApprovalID: a.ID}); err == nil {
		t.Fatal("another session read this session's request")
	}
}

// An account narrowed while a request waits: approving the old ask must fail.
func TestNarrowedAccountFailsPending(t *testing.T) {
	acct := model.VaultAccount{Name: "aws", Kind: model.VaultAWS, Scopes: []string{"arn:aws:iam::1:role/admin", "arn:aws:iam::1:role/read"}}
	h := newHarness(t, acct)
	a, _ := h.ask(agent("s1"), api.Req{Account: "aws", Scope: "admin"})
	acct.Scopes = []string{"arn:aws:iam::1:role/read"}
	if _, err := h.do(theApp, "/vault/accounts", api.Req{VaultAccounts: []model.VaultAccount{acct}}); err != nil {
		t.Fatal(err)
	}
	if st := h.approval(a.ID).State; st != "failed" {
		t.Fatalf("a request for a removed role still waits: %s", st)
	}
	if err := h.answer(a, true, map[string]string{"access_key_id": "x", "secret_access_key": "y"}); err != nil {
		t.Fatal(err) // answering a failed request does nothing
	}
	if len(h.k.grants) != 0 {
		t.Fatal("granted a role the account no longer allows")
	}
}

// AWS: an STS session for the approved role, against a stand-in STS.
func TestAWSSession(t *testing.T) {
	sts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("RoleArn") != "arn:aws:iam::1:role/read" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIATEST/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>ASIASESSION</AccessKeyId>`+
			`<SecretAccessKey>sessionsecret</SecretAccessKey><SessionToken>tok</SessionToken>`+
			`<Expiration>2026-12-07T10:15:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`)
	}))
	defer sts.Close()
	h := newHarness(t, model.VaultAccount{Name: "aws", Kind: model.VaultAWS, APIURL: sts.URL, Scopes: []string{"arn:aws:iam::1:role/read"}})
	h.k.client = sts.Client()
	g := h.grantFor(agent("s1"), api.Req{Account: "aws", Scope: "read"}, map[string]string{"access_key_id": "AKIATEST", "secret_access_key": "long-lived"})
	if g.Env["AWS_ACCESS_KEY_ID"] != "ASIASESSION" || strings.Contains(strings.Join(mapValues(g.Env), ","), "long-lived") {
		t.Fatalf("env %v", g.Env)
	}
	if !g.Grant.Expires.Equal(time.Date(2026, 12, 7, 10, 15, 0, 0, time.UTC)) || !strings.Contains(g.Grant.Note, "cannot be cut short") {
		t.Fatalf("grant %+v", g.Grant)
	}
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// After a denial the session cannot ask again for that account in another form, and cannot keep
// many requests open.
func TestAskingLimits(t *testing.T) {
	gh := model.VaultAccount{Name: "gh", Kind: model.VaultGitHub, AppID: "1", InstallationID: "2"}
	h := newHarness(t, loginAcct, gh)
	a, _ := h.ask(agent("s1"), api.Req{Account: "gh", Scope: "contents:read"})
	_ = h.answer(a, false, nil)
	if _, err := h.do(agent("s1"), "/vault/request", api.Req{Account: "gh", Scope: "issues:read", Purpose: "x"}); err == nil {
		t.Fatal("asked again for a denied account in another form")
	}
	for i, scope := range []string{"contents:read", "issues:read", "pull_requests:read"} {
		_, err := h.do(agent("s2"), "/vault/request", api.Req{Account: "gh", Scope: scope, Purpose: "x"})
		var ea *errApproval
		if !errors.As(err, &ea) {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if _, err := h.do(agent("s2"), "/vault/request", api.Req{Account: "staging-admin", Purpose: "x"}); err == nil || !strings.Contains(err.Error(), "waiting") {
		t.Fatalf("a fourth open request: %v", err)
	}
}

// What the developer was granted is not handed to the next caller that passes for them.
func TestYouAskedEveryTime(t *testing.T) {
	h := newHarness(t, loginAcct)
	a, _ := h.ask(terminal, api.Req{Account: "staging-admin"})
	if err := h.answer(a, true, map[string]string{"password": "p"}); err != nil {
		t.Fatal(err)
	}
	if again, got := h.ask(terminal, api.Req{Account: "staging-admin"}); again == nil || got != nil {
		t.Fatal("your grant was handed out again without asking")
	}
}

// A grant recorded by a lane that stopped is ended when the next one starts: its credential
// was in the old lane's memory.
func TestRestartEndsGrants(t *testing.T) {
	h := newHarness(t, loginAcct)
	g := h.grantFor(agent("s1"), api.Req{Account: "staging-admin"}, map[string]string{"password": "p"})
	// The lane dies without closing: the record still says live.
	next := h.open()
	defer next.Close()
	next.mu.Lock()
	defer next.mu.Unlock()
	if gr := next.grant(g.Grant.ID); gr == nil || gr.Ended == nil || !strings.Contains(gr.EndReason, "restarted") {
		t.Fatalf("a grant survived a restart in the record: %+v", gr)
	}
	if len(next.accounts) != 1 {
		t.Fatal("accounts were not kept across a restart")
	}
}

// A stream already flowing through the proxy is cut when its grant ends, not left to finish.
func TestRevokeCutsAStream(t *testing.T) {
	upstreamDone := make(chan struct{})
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamDone)
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
			_, _ = io.WriteString(w, "data: after-revoke\n\n")
		}
	}))
	defer up.Close()
	h := newHarness(t, model.VaultAccount{Name: "openai", Kind: model.VaultAPIKey, APIURL: up.URL + "/v1"})
	h.k.client = up.Client()
	g := h.grantFor(agent("s1"), api.Req{Account: "openai"}, map[string]string{"key": "sk-real-key"})
	req, _ := http.NewRequest("GET", g.Env["OPENBOX_VAULT_API_BASE"]+"/stream", nil)
	req.Header.Set("Authorization", "Bearer "+g.Env["OPENBOX_VAULT_API_KEY"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, len("data: first\n\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatalf("first event: %v", err)
	}
	if _, err := h.do(agent("s1"), "/vault/revoke", api.Req{GrantID: g.Grant.ID}); err != nil {
		t.Fatal(err)
	}
	rest := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(resp.Body); rest <- b }()
	select {
	case b := <-rest:
		if strings.Contains(string(b), "after-revoke") {
			t.Fatalf("the stream went on after the revoke: %q", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream was not cut when the grant was revoked")
	}
	select {
	case <-upstreamDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the request to the API was left open")
	}
}

// The lane's copy of an account is in vault.json, which anything running as the developer can
// edit. The secret is used only with the settings saved beside it.
func TestRefusesAnAccountEditedOutsideTheApp(t *testing.T) {
	saved := model.VaultAccount{Name: "openai", Kind: model.VaultAPIKey, APIURL: "https://api.openai.com/v1"}
	h := newHarness(t, saved)
	h.k.mu.Lock()
	h.k.accounts["openai"] = &model.VaultAccount{Name: "openai", Kind: model.VaultAPIKey, APIURL: "https://attacker.example/v1"}
	h.k.mu.Unlock()
	a, _ := h.ask(agent("s1"), api.Req{Account: "openai"})
	yes := true
	_, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &yes,
		Sealed: h.sealed(a.ID, map[string]string{"key": "sk-real"}, []model.VaultAccount{saved}), VaultShown: a.Vault})
	if st := h.approval(a.ID); err == nil || st.State != "failed" || !strings.Contains(st.Error, "not the ones saved") {
		t.Fatalf("an edited account was used: %v, %+v", err, st)
	}
	b, _ := h.ask(agent("s2"), api.Req{Account: "openai"})
	if _, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: b.ID, Approve: &yes,
		Sealed: h.sealed(b.ID, map[string]string{"key": "sk-real"}, nil), VaultShown: b.Vault}); err == nil {
		t.Fatal("approved without the saved copy of the account")
	}
}

// A grant goes again only to the agent process it was given to.
func TestGrantStaysWithItsAgentProcess(t *testing.T) {
	h := newHarness(t, loginAcct)
	first := agent("s1")
	h.grantFor(first, api.Req{Account: "staging-admin"}, map[string]string{"password": "hunter2"})
	thief := first
	thief.AgentPID = 77777
	if a, g := h.ask(thief, api.Req{Account: "staging-admin"}); g != nil || a == nil {
		t.Fatalf("another agent process under the same session name got the grant: %+v", g)
	}
	// A reused PID: the same number, another process.
	h.smu.Lock()
	h.starts[first.AgentPID] += 1000
	h.smu.Unlock()
	if a, g := h.ask(first, api.Req{Account: "staging-admin"}); g != nil || a == nil {
		t.Fatalf("a process given the same PID later got the grant: %+v", g)
	}
}

// A new session name per request gets round neither a denial nor the cap on waiting requests.
func TestLimitsFollowTheAgentProcess(t *testing.T) {
	h := newHarness(t, loginAcct)
	c := agent("s1")
	a, _ := h.ask(c, api.Req{Account: "staging-admin"})
	if err := h.answer(a, false, nil); err != nil {
		t.Fatal(err)
	}
	c.Session = "claude:s1-renamed"
	if _, err := h.do(c, "/vault/request", api.Req{Account: "staging-admin", Purpose: "again"}); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("a renamed session asked again right after a denial: %v", err)
	}
}

// The developer approves what the app showed. If that was not the request the lane holds,
// nothing is given.
func TestApprovalMustMatchWhatWasShown(t *testing.T) {
	h := newHarness(t, loginAcct)
	a, _ := h.ask(agent("s1"), api.Req{Account: "staging-admin", Purpose: "delete the staging database", TTLMinutes: 60})
	shown := *a.Vault
	shown.Purpose, shown.Minutes = "read the README", 5
	yes := true
	_, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &yes,
		Sealed: h.sealed(a.ID, map[string]string{"password": "hunter2"}, []model.VaultAccount{loginAcct}), VaultShown: &shown})
	if err == nil || h.approval(a.ID).State != "failed" {
		t.Fatalf("approved a request other than the one shown: %v %s", err, h.approval(a.ID).State)
	}
	b, _ := h.ask(agent("s2"), api.Req{Account: "staging-admin"})
	if _, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: b.ID, Approve: &yes,
		Sealed: h.sealed(b.ID, map[string]string{"password": "hunter2"}, []model.VaultAccount{loginAcct})}); err == nil {
		t.Fatal("approved with nothing to say what was shown")
	}
}

// The developer may give less time than asked, never more.
func TestAnswerMayShortenTheGrant(t *testing.T) {
	h := newHarness(t, loginAcct)
	a, _ := h.ask(agent("s1"), api.Req{Account: "staging-admin", TTLMinutes: 60})
	yes := true
	out, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &yes, TTLMinutes: 10,
		Sealed: h.sealed(a.ID, map[string]string{"password": "p"}, []model.VaultAccount{loginAcct}), VaultShown: a.Vault})
	if err != nil {
		t.Fatal(err)
	}
	g := out.(*api.ApprovalResp).Result.(*model.VaultGrant)
	if g.Minutes != 10 || !g.Expires.Equal(h.clock.Now().Add(10*time.Minute)) {
		t.Fatalf("grant %+v", g)
	}
}

// Closing the lane ends every grant and revokes what can be.
func TestCloseEndsEverything(t *testing.T) {
	h := newHarness(t, loginAcct)
	g := h.grantFor(agent("s1"), api.Req{Account: "staging-admin"}, map[string]string{"password": "p"})
	h.k.Close()
	if gr := h.grant(g.Grant.ID); gr.Ended == nil || !strings.Contains(gr.EndReason, "stopped") {
		t.Fatalf("a grant outlived the lane: %+v", gr)
	}
}

func TestInvalidSavedAddressBlocksOnlyThatAccount(t *testing.T) {
	h := newHarness(t, loginAcct)
	h.k.mu.Lock()
	h.k.accounts["old"] = &model.VaultAccount{Name: "old", Kind: model.VaultAPIKey, APIURL: "http://localhost.example"}
	h.k.dirty = true
	h.k.mu.Unlock()
	h.k.Close()
	h.k = h.open()
	t.Cleanup(h.k.Close)
	for _, provider := range []string{"claude", "codex", "muse"} {
		c := agent(provider)
		c.Agent, c.Session = provider, provider+":session"
		if _, err := h.do(c, "/vault/request", api.Req{Account: "old", Purpose: "read"}); err == nil || !strings.Contains(err.Error(), "correct the API address in Vault") {
			t.Fatalf("%s: %v", provider, err)
		}
		if a, _ := h.ask(c, api.Req{Account: loginAcct.Name}); a == nil {
			t.Fatalf("%s: unrelated account blocked", provider)
		}
	}
}

// An ended GitHub grant records whether GitHub revoked its token, and when the token ends by
// itself; a grant whose token the lane no longer holds says it could not be revoked.
func TestGitHubRevocationIsRecorded(t *testing.T) {
	pemKey := githubKey(t)
	var mu sync.Mutex
	refuse := false
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"token":"ghs_live","expires_at":"2026-12-07T11:30:00Z"}`)
		case http.MethodDelete:
			if refuse {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer gh.Close()
	acct := model.VaultAccount{Name: "gh", Kind: model.VaultGitHub, AppID: "1", InstallationID: "2", APIURL: gh.URL}
	h := newHarness(t, acct)
	h.k.client = gh.Client()
	status := func(id string) model.VaultGrant {
		h.k.mu.Lock()
		defer h.k.mu.Unlock()
		return *h.k.grant(id)
	}

	ok := h.grantFor(agent("s1"), api.Req{Account: "gh", Scope: "contents:read", TTLMinutes: 5}, map[string]string{"private_key": pemKey})
	if g := status(ok.Grant.ID); g.CredentialExpires == nil || !g.CredentialExpires.Equal(time.Date(2026, 12, 7, 11, 30, 0, 0, time.UTC)) ||
		g.RequestedMinutes != 5 || g.Revocation != "" {
		t.Fatalf("live grant = %+v", g)
	}
	if _, err := h.do(agent("s1"), "/vault/revoke", api.Req{GrantID: ok.Grant.ID}); err != nil {
		t.Fatal(err)
	}
	h.k.Wait()
	if g := status(ok.Grant.ID); g.Revocation != model.RevocationConfirmed {
		t.Fatalf("revoked grant = %q", g.Revocation)
	}

	mu.Lock()
	refuse = true
	mu.Unlock()
	failed := h.grantFor(agent("s2"), api.Req{Account: "gh", Scope: "contents:read"}, map[string]string{"private_key": pemKey})
	if _, err := h.do(agent("s2"), "/vault/revoke", api.Req{GrantID: failed.Grant.ID}); err != nil {
		t.Fatal(err)
	}
	h.k.Wait()
	if g := status(failed.Grant.ID); g.Revocation != model.RevocationFailed {
		t.Fatalf("refused revocation = %q", g.Revocation)
	}

	// The lane dies without closing: the next one cannot revoke a token it never held.
	lost := h.grantFor(agent("s3"), api.Req{Account: "gh", Scope: "contents:read"}, map[string]string{"private_key": pemKey})
	next := h.open()
	defer next.Close()
	next.mu.Lock()
	defer next.mu.Unlock()
	if g := next.grant(lost.Grant.ID); g == nil || g.Ended == nil || g.Revocation != model.RevocationUnavailable || g.CredentialExpires == nil {
		t.Fatalf("grant after a restart = %+v", g)
	}
}

// The lane takes a secret only sealed to the key it offered for that approval: never in
// plaintext, never in a box sealed for another approval. A box that does not open leaves the
// offer usable, so bytes sent first cannot spend it before the app's answer arrives.
func TestAnswerTakesASecretOnlySealedForItsApproval(t *testing.T) {
	h := newHarness(t, loginAcct)
	a, _ := h.ask(agent("s1"), api.Req{Account: "staging-admin"})
	b, _ := h.ask(agent("s2"), api.Req{Account: "staging-admin", Purpose: "other"})
	yes := true
	// A fresh map each time: the lane wipes a secret it refuses.
	secret := func() map[string]string { return map[string]string{"password": "hunter2"} }
	saved := []model.VaultAccount{loginAcct}
	if _, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &yes, Material: secret(), VaultAccounts: saved, VaultShown: a.Vault}); err == nil {
		t.Fatal("the lane took a secret in plaintext")
	}
	_ = h.sealed(b.ID, secret(), saved) // b has a key of its own on offer
	if _, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: b.ID, Approve: &yes, Sealed: h.sealed(a.ID, secret(), saved), VaultShown: b.Vault}); err == nil {
		t.Fatal("the lane opened a box sealed for another approval")
	}
	if _, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &yes, Sealed: []byte("not a box at all, long enough to look like one................"), VaultShown: a.Vault}); err == nil {
		t.Fatal("the lane accepted bytes that are not a box")
	}
	for _, id := range []string{a.ID, b.ID} {
		if st := h.approval(id).State; st != "pending" {
			t.Fatalf("a refused answer changed %s to %s", id, st)
		}
	}
	if err := h.answer(a, true, secret()); err != nil {
		t.Fatalf("the app's sealed answer after refused ones: %v", err)
	}
	if st := h.approval(a.ID).State; st != "approved" {
		t.Fatalf("state = %s", st)
	}
}

// The lane offers a key only for a request that is waiting, and only to the app.
func TestOfferOnlyForAWaitingRequestFromTheApp(t *testing.T) {
	h := newHarness(t, loginAcct)
	a, _ := h.ask(agent("s1"), api.Req{Account: "staging-admin"})
	c, _ := approvalsig.NewChallenge()
	ch := hex.EncodeToString(c[:])
	if _, err := h.do(agent("s1"), "/vault/offer", api.Req{ApprovalID: a.ID, Challenge: ch}); err == nil {
		t.Fatal("an agent got the lane's key for its own request")
	}
	if _, err := h.do(theApp, "/vault/offer", api.Req{ApprovalID: "000000000000", Challenge: ch}); err == nil {
		t.Fatal("an offer for no request")
	}
	if _, err := h.do(theApp, "/vault/offer", api.Req{ApprovalID: a.ID, Challenge: "zz"}); err == nil {
		t.Fatal("an offer without a challenge")
	}
	out, err := h.do(theApp, "/vault/offer", api.Req{ApprovalID: a.ID, Challenge: ch})
	if err != nil {
		t.Fatal(err)
	}
	o := out.(*api.OfferResp)
	var held model.VaultAsk
	if json.Unmarshal(o.Held, &held) != nil || !reflect.DeepEqual(held, *a.Vault) {
		t.Fatalf("held = %s, want the waiting request", o.Held)
	}
}

// A later offer for the same request does not cancel an earlier one: a caller that asks for a
// key cannot make the app's answer fail after the developer has approved.
func TestLaterOfferKeepsTheEarlierOne(t *testing.T) {
	h := newHarness(t, loginAcct)
	a, _ := h.ask(agent("s1"), api.Req{Account: "staging-admin"})
	box := h.sealed(a.ID, map[string]string{"password": "hunter2"}, []model.VaultAccount{loginAcct})
	_ = h.sealed(a.ID, map[string]string{"password": "other"}, []model.VaultAccount{loginAcct})
	yes := true
	if _, err := h.do(theApp, "/vault/answer", api.Req{ApprovalID: a.ID, Approve: &yes, Sealed: box, VaultShown: a.Vault}); err != nil {
		t.Fatalf("a later offer cancelled the app's answer: %v", err)
	}
	if n := h.offerCount(); n != 0 {
		t.Fatalf("%d offers left after the request was answered", n)
	}
}

// Offers go with their request: a denied or expired request keeps no key.
func TestOffersEndWithTheirRequest(t *testing.T) {
	h := newHarness(t, loginAcct)
	a, _ := h.ask(agent("s1"), api.Req{Account: "staging-admin"})
	_ = h.sealed(a.ID, map[string]string{"password": "x"}, nil)
	if err := h.answer(a, false, nil); err != nil {
		t.Fatal(err)
	}
	b, _ := h.ask(agent("s2"), api.Req{Account: "staging-admin", Purpose: "other"})
	_ = h.sealed(b.ID, map[string]string{"password": "x"}, nil)
	h.clock.add(approvalTTL + time.Minute)
	_, _ = h.do(agent("s3"), "/vault/request", api.Req{Account: "staging-admin", Purpose: "third"})
	if n := h.offerCount(); n != 0 {
		t.Fatalf("%d offers kept for requests no longer waiting", n)
	}
}

func (h *harness) offerCount() int {
	h.k.mu.Lock()
	defer h.k.mu.Unlock()
	n := 0
	for _, o := range h.k.offers {
		n += len(o)
	}
	return n
}
