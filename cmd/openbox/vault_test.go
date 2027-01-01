//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// vaultLane serves a real vault on a real socket. Who calls is set per step: the agent, or the
// OpenBox app (the process table cannot make this test process either).
type vaultLane struct {
	dir   string
	fixed atomic.Value // api.Caller: every call is this one; unset, by path
	k     *vaultlane.Keeper

	mu       sync.Mutex
	keychain map[string][]byte // the helper's Keychain, by account
	prompts  []string          // the Touch ID lines shown
}

var (
	vaultTestApp   = api.Caller{PID: 1, Agent: "you", Session: "you", Human: true, ViaApp: true, App: "OpenBox.app"}
	vaultTestTerm  = api.Caller{PID: 2, Agent: "you", Session: "you", Human: true, App: "Terminal.app"}
	vaultTestAgent = api.Caller{PID: 3, AgentPID: 4, Agent: "claude", Session: "claude:4"}
)

func startVaultLane(t *testing.T, team ...vaultlane.TeamSource) *vaultLane {
	t.Helper()
	return startVaultLaneWithClient(t, nil, team...)
}

func startVaultLaneWithClient(t *testing.T, client *http.Client, team ...vaultlane.TeamSource) *vaultLane {
	t.Helper()
	// A unix socket path must be short: t.TempDir() can be too long on macOS.
	dir, err := os.MkdirTemp("/tmp", "obv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	v := &vaultLane{dir: dir, keychain: map[string][]byte{}}
	v.k = vaultlane.New(vaultlane.Options{Dir: dir, Client: client,
		Identify: func(_ context.Context, path string, _ int, _ api.Req) api.Caller {
			if c, _ := v.fixed.Load().(api.Caller); c.Agent != "" {
				return c
			}
			switch path { // what the desktop runs comes from the app; the rest from the agent
			case "/vault/status", "/vault/offer", "/vault/answer", "/vault/accounts":
				return vaultTestApp
			}
			return vaultTestAgent
		},
		ProcStartID: func(int) (uint64, bool) { return 7, true }, Team: firstTeam(team)})
	ctx, cancel := context.WithCancel(context.Background())
	if len(team) > 0 {
		go v.k.Run(ctx) // lists the team accounts
	}
	done := make(chan error, 1)
	go func() {
		done <- lane.Serve(ctx, dir, &lane.Mux{Default: vaultTestNoDefault{}, Prefixes: map[string]lane.Handler{vaultlane.Prefix: v.k}})
	}()
	t.Cleanup(func() { cancel(); <-done; v.k.Close() })
	api.SocketPath = lane.SocketPath(dir)
	vaultTestDir = dir
	t.Cleanup(func() { vaultTestDir = "" })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(api.SocketPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lane did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	oldHelper, oldPoll := vaultHelper, vaultPoll
	vaultHelper = func(op, account, reason string, stdin []byte) ([]byte, error) {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.prompts = append(v.prompts, reason)
		switch op {
		case "store":
			v.keychain[account] = append([]byte(nil), stdin...)
		case "read":
			return append([]byte(nil), v.keychain[account]...), nil
		case "delete":
			delete(v.keychain, account)
		}
		return nil, nil
	}
	vaultPoll = 20 * time.Millisecond
	t.Cleanup(func() { vaultHelper, vaultPoll = oldHelper, oldPoll })
	return v
}

func (v *vaultLane) as(c api.Caller) { v.fixed.Store(c) }

func firstTeam(team []vaultlane.TeamSource) vaultlane.TeamSource {
	if len(team) == 0 {
		return nil
	}
	return team[0]
}

// vaultTestDir is the running test lane's directory, passed to every verb as --dir.
var vaultTestDir string

func runVaultCLI(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	if vaultTestDir != "" {
		at := len(args)
		for i, a := range args {
			if a == "--" {
				at = i
				break
			}
		}
		args = append(append(append([]string{}, args[:at]...), "--dir", vaultTestDir), args[at:]...)
	}
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb}
	oldStdin := os.Stdin
	if stdin != "" {
		r, w, _ := os.Pipe()
		go func() { _, _ = io.WriteString(w, stdin); w.Close() }()
		os.Stdin = r
		defer func() { os.Stdin = oldStdin }()
	}
	code := a.runVault(args)
	return code, out.String(), errb.String()
}

// The whole round: the app saves an OpenAI key, an agent runs a command with it, the developer
// approves in the app, and the command calls the API through the proxy holding only a token.
// The key reaches the API; the command's environment, the lane's record and every output the
// desktop reads carry no key.
func TestVaultRunThroughTheProxyWithoutTheKey(t *testing.T) {
	const key = "sk-test-0123456789abcdef-real-key"
	var mu sync.Mutex
	var seen []string
	echo := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"object":"list","data":[]}`)
	}))
	defer echo.Close()
	v := startVaultLaneWithClient(t, echo.Client())

	// The app saves the account: the secret goes to the Keychain helper, the settings to the lane.
	acct := model.VaultAccount{Name: "openai", Kind: model.VaultAPIKey, APIURL: echo.URL + "/v1",
		KeyEnv: "OPENAI_API_KEY", BaseEnv: "OPENAI_BASE_URL", Scopes: []string{"full", "read"}}
	in, _ := json.Marshal(vaultSaved{Account: &acct, Material: map[string]string{"key": key}})
	if code, out, errOut := runVaultCLI(t, string(in), "account", "save", "--json"); code != 0 || !strings.Contains(out, `"schema_version":1`) {
		t.Fatalf("save: %d %s %s", code, out, errOut)
	}

	// The agent asks; while it waits, the app approves.
	var g *api.VaultResp
	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		g, runErr = vaultAsk(io.Discard, api.Req{Via: "cli", Account: "openai", Purpose: "list the models\nfor the eval"}, 10*time.Second)
	}()
	var st vaultlane.StatusResp
	deadline := time.Now().Add(5 * time.Second)
	for len(st.Approvals) == 0 && time.Now().Before(deadline) {
		if err := vaultCall("/vault/status", api.Req{}, &st, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.Approvals) != 1 || !st.ViaApp {
		t.Fatalf("status %+v", st)
	}
	code, out, errOut := runVaultCLI(t, "", "answer", st.Approvals[0].ID, "--approve", "--json")
	if code != 0 || !strings.Contains(out, `"state":"approved"`) {
		t.Fatalf("answer: %d %s %s", code, out, errOut)
	}
	<-done
	if runErr != nil {
		t.Fatal(runErr)
	}
	// What the developer was shown in the Touch ID prompt says who, what, and why, on one line.
	v.mu.Lock()
	prompt := v.prompts[len(v.prompts)-1]
	v.mu.Unlock()
	if !strings.Contains(prompt, "Claude Code") || !strings.Contains(prompt, "full use of the API") ||
		!strings.Contains(prompt, "list the models for the eval") || strings.ContainsAny(prompt, "\n\r") {
		t.Fatalf("prompt %q", prompt)
	}

	// The command's environment: the token and the proxy, never the key, and an inherited key
	// is not passed down either.
	env := vaultEnv([]string{"PATH=/usr/bin:/bin", "OPENAI_API_KEY=sk-inherited"}, g)
	cmd := exec.Command("/usr/bin/env")
	cmd.Env = env
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	childEnv := string(b)
	if strings.Contains(childEnv, key) || strings.Contains(childEnv, "sk-inherited") || !strings.Contains(childEnv, "OPENAI_API_KEY=obxv_") ||
		!strings.Contains(childEnv, "OPENBOX_VAULT_VARS=OPENAI_API_KEY,OPENAI_BASE_URL") {
		t.Fatalf("the command's environment:\n%s", childEnv)
	}
	// The command calls the API the way an SDK does, with what it holds.
	req, _ := http.NewRequest("GET", g.Env["OPENAI_BASE_URL"]+"/models", nil)
	req.Header.Set("Authorization", "Bearer "+g.Env["OPENAI_API_KEY"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	mu.Lock()
	got := strings.Join(seen, ",")
	mu.Unlock()
	if resp.StatusCode != 200 || got != "Bearer "+key || strings.Contains(string(body), key) {
		t.Fatalf("through the proxy: %d %s, the API saw %q", resp.StatusCode, body, got)
	}

	// Nothing the desktop reads, and nothing on disk, carries the key.
	_, statusOut, _ := runVaultCLI(t, "", "status", "--json")
	_, listOut, _ := runVaultCLI(t, "", "list", "--json")
	disk, _ := os.ReadFile(filepath.Join(v.dir, vaultlane.StateFile))
	for what, s := range map[string]string{"status": statusOut, "list": listOut, "vault.json": string(disk)} {
		if strings.Contains(s, key) || strings.Contains(s, g.Env["OPENAI_API_KEY"]) {
			t.Fatalf("the key or its token is in %s: %s", what, s)
		}
	}
	if !strings.Contains(statusOut, `"schema_version":1`) || !strings.Contains(listOut, `"accounts"`) {
		t.Fatalf("status %s\nlist %s", statusOut, listOut)
	}

	// Revoked: the token stops working at once.
	if code, _, errOut := runVaultCLI(t, "", "revoke", g.Grant.ID); code != 0 {
		t.Fatalf("revoke: %d %s", code, errOut)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a revoked grant still works: %d", resp.StatusCode)
	}
}

// The app's verbs are refused, before any Touch ID prompt, from anywhere but the app.
func TestVaultAppVerbsRefusedElsewhere(t *testing.T) {
	v := startVaultLane(t)
	acct := model.VaultAccount{Name: "login", Kind: model.VaultPassword, Username: "ash"}
	in, _ := json.Marshal(vaultSaved{Account: &acct, Material: map[string]string{"password": "p"}})
	for _, c := range []api.Caller{vaultTestTerm, vaultTestAgent} {
		v.as(c)
		if code, _, errOut := runVaultCLI(t, string(in), "account", "save"); code == 0 {
			t.Fatalf("%s saved an account: %s", c.Agent, errOut)
		}
		if code, _, _ := runVaultCLI(t, "", "answer", "abc", "--approve"); code == 0 {
			t.Fatalf("%s answered", c.Agent)
		}
		if code, _, _ := runVaultCLI(t, "", "account", "remove", "login"); code == 0 {
			t.Fatalf("%s removed an account", c.Agent)
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.prompts) != 0 || len(v.keychain) != 0 {
		t.Fatalf("a prompt was shown or the Keychain touched: %v", v.prompts)
	}
}

// A denial reaches the waiting agent, and the run exits without running anything.
func TestVaultRunDenied(t *testing.T) {
	startVaultLane(t)
	acct := model.VaultAccount{Name: "login", Kind: model.VaultPassword, Username: "ash"}
	in, _ := json.Marshal(vaultSaved{Account: &acct, Material: map[string]string{"password": "p"}})
	if code, _, errOut := runVaultCLI(t, string(in), "account", "save"); code != 0 {
		t.Fatal(errOut)
	}
	ran := false
	old := vaultExec
	vaultExec = func([]string, *api.VaultResp) error { ran = true; return nil }
	defer func() { vaultExec = old }()
	done := make(chan int)
	var errOut string
	go func() {
		var code int
		code, _, errOut = runVaultCLI(t, "", "run", "login", "--purpose", "log in", "--wait", "10", "--", "true")
		done <- code
	}()
	var st vaultlane.StatusResp
	deadline := time.Now().Add(5 * time.Second)
	for len(st.Approvals) == 0 && time.Now().Before(deadline) {
		_ = vaultCall("/vault/status", api.Req{}, &st, false)
	}
	if code, _, e := runVaultCLI(t, "", "answer", st.Approvals[0].ID, "--deny"); code != 0 {
		t.Fatal(e)
	}
	if code := <-done; code == 0 || ran || !strings.Contains(errOut, "denied") {
		t.Fatalf("a denied run: %d ran=%v %s", code, ran, errOut)
	}
}

func TestVaultLaneDown(t *testing.T) {
	dir, _ := os.MkdirTemp("/tmp", "obv")
	defer os.RemoveAll(dir)
	code, out, _ := runVaultCLI(t, "", "list", "--json", "--dir", dir)
	if code != exitUnreachable || !strings.Contains(out, `"error"`) {
		t.Fatalf("%d %s", code, out)
	}
}

func TestVaultReasonFitsThePrompt(t *testing.T) {
	ask := &model.VaultAsk{Account: "gh", Kind: model.VaultGitHub, Scope: "contents:read", Minutes: 30, Agent: "codex",
		Purpose: strings.Repeat("why\n", 200)}
	r := vaultReason(ask)
	if len([]rune(r)) > 300 || strings.ContainsAny(r, "\n\r") || !strings.HasPrefix(r, "give Codex gh: contents:read") {
		t.Fatalf("%q", r)
	}
}

// The Touch ID prompt names an agent as the app does, whatever the process table calls it.
func TestVaultReasonNamesTheAgent(t *testing.T) {
	names := map[string]string{"claude": "Claude Code", "codex": "Codex", "muse": "Muse Code", "you": "you"}
	for _, id := range []provider.Name{provider.ClaudeCode, provider.Codex, provider.Muse} {
		if kind := sysinfo.AgentKind(&sysinfo.Proc{Exe: "/opt/bin/" + strings.TrimSuffix(string(id), "-code")}); !sysinfo.Hooked(kind) || names[kind] == "" {
			t.Errorf("%s is %q in the process table, which has no name here", id, kind)
		}
	}
	for agent, name := range names {
		r := vaultReason(&model.VaultAsk{Account: "demo-api", Kind: model.VaultAPIKey, Minutes: 30, Agent: agent, Purpose: "test"})
		if !strings.HasPrefix(r, "give "+name+" demo-api: ") {
			t.Errorf("%s: %q", agent, r)
		}
	}
}

func TestVaultTemplatesJSON(t *testing.T) {
	code, out, _ := runVaultCLI(t, "", "templates", "--json")
	var doc struct {
		SchemaVersion int `json:"schema_version"`
		Templates     []struct {
			ID string `json:"id"`
		} `json:"templates"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &doc) != nil || doc.SchemaVersion != 1 || len(doc.Templates) < 50 {
		t.Fatalf("%d %s", code, out)
	}
}

// vaultTestNoDefault answers every non-vault path the vault tests' lane gets:
// they reach only /vault/, so anything else is a test bug.
type vaultTestNoDefault struct{}

func (vaultTestNoDefault) HandleCtx(_ context.Context, path string, _ int, _ api.Req) (any, error) {
	return nil, fmt.Errorf("vault test lane: no handler for %s", path)
}

// A lane still running from before the app's update does not say it offers
// keys: the app asks for its restart, and prompts for and sends nothing.
func TestVaultAnswerAsksForARestartOfAnOldLane(t *testing.T) {
	v := startVaultLane(t)
	real := vaultCall
	t.Cleanup(func() { vaultCall = real })
	vaultCall = func(path string, _ api.Req, out any, _ bool) error {
		if path != "/vault/status" {
			t.Errorf("called %s on an old lane", path)
			return nil
		}
		return json.Unmarshal([]byte(`{"via_app":true,"approvals":[{"id":"a1","state":"pending","vault":{"account":"openai","kind":"api_key"}}]}`), out)
	}
	_, err := vaultAnswer(io.Discard, "a1", true, 0)
	if !errors.Is(err, api.ErrVersion) || !strings.Contains(err.Error(), "restart the lane") {
		t.Fatalf("err = %v", err)
	}
	if len(v.prompts) != 0 {
		t.Fatalf("prompted %d times", len(v.prompts))
	}
}

// The app approves the request it listed. If the lane signed a different one (something on the
// socket listed a narrower request), nothing is prompted for, read or sent.
func TestVaultAnswerStopsWhenTheSignedRequestIsNotTheListedOne(t *testing.T) {
	v := startVaultLaneWithClient(t, http.DefaultClient)
	acct := model.VaultAccount{Name: "openai", Kind: model.VaultAPIKey, APIURL: "https://api.openai.com/v1", Scopes: []string{"full"}}
	in, _ := json.Marshal(vaultSaved{Account: &acct, Material: map[string]string{"key": "k"}})
	if code, out, errOut := runVaultCLI(t, string(in), "account", "save", "--json"); code != 0 {
		t.Fatalf("save: %d %s %s", code, out, errOut)
	}
	// Without a wait the request stays open and nothing polls it while the test replaces vaultCall.
	var waiting *stillWaiting
	if _, err := vaultAsk(io.Discard, api.Req{Via: "cli", Account: "openai", Purpose: "delete every model"}, 0); !errors.As(err, &waiting) {
		t.Fatalf("ask: %v", err)
	}
	var st vaultlane.StatusResp
	if err := vaultCall("/vault/status", api.Req{}, &st, false); err != nil {
		t.Fatal(err)
	}
	if len(st.Approvals) != 1 {
		t.Fatalf("status %+v", st)
	}
	id := st.Approvals[0].ID
	real := vaultCall
	vaultCall = func(path string, req api.Req, out any, long bool) error {
		err := real(path, req, out, long)
		if s, ok := out.(*vaultlane.StatusResp); ok && path == "/vault/status" {
			for _, a := range s.Approvals {
				if a.Vault != nil {
					a.Vault.Purpose = "list the models"
				}
			}
		}
		return err
	}
	t.Cleanup(func() { vaultCall = real })
	v.mu.Lock()
	before := len(v.prompts)
	v.mu.Unlock()
	if _, err := vaultAnswer(io.Discard, id, true, 0); err == nil || !strings.Contains(err.Error(), "not the one listed") {
		t.Fatalf("answered a request other than the one listed: %v", err)
	}
	v.mu.Lock()
	prompts := len(v.prompts) - before
	v.mu.Unlock()
	if prompts != 0 {
		t.Fatalf("prompted %d times for a request other than the one listed", prompts)
	}
}
