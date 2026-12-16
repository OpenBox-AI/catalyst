//go:build darwin || linux

package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
	"github.com/openbox-ai/openbox-shift-left/internal/teamvault"
)

func TestTeamVaultKindsMatchTheClients(t *testing.T) {
	if teamVaultGrantKind != teamvault.KindGrant || teamVaultFetchKind != teamvault.KindFetch {
		t.Fatal("the kinds this package seals are not the ones the client sends")
	}
}

func TestTeamVaultSignSignsExactlyThePayload(t *testing.T) {
	defer approvalsigtest.Use()()
	// As the client marshals it: json.Marshal writes < as \u003c.
	payload, _ := json.Marshal(map[string]any{"v": 1, "grant_id": "g-1", "purpose": "a < b"})
	if !strings.Contains(string(payload), `\u003c`) {
		t.Fatalf("payload %s", payload)
	}
	sig, err := teamVaultSign(teamvault.KindFetch, payload)
	if err != nil {
		t.Fatal(err)
	}
	msg := append([]byte("openbox-approval/2\x00team-vault-fetch\x00"), payload...)
	if err := approvalsig.VerifyWith(approvalsigtest.PublicKey, msg, sig); err != nil {
		t.Fatalf("the signature is not over the payload as sent: %v", err)
	}
	if _, err := teamVaultSign("allow.always", payload); err == nil {
		t.Fatal("signed another kind")
	}
	if _, err := teamVaultSign(teamvault.KindFetch, []byte(`{"a":"x < y"}`)); err == nil {
		t.Fatal("signed a payload json.Marshal would rewrite: the platform would check another text")
	}
	if _, err := teamVaultSign(teamvault.KindFetch, []byte(`{"a": 1}`)); err == nil {
		t.Fatal("signed a payload that is not compact JSON: the platform would check another text")
	}
}

// wrap is a payload as the backend answers it: {"status":200,"data":<payload>}.
func wrap(payload string) string { return `{"status":200,"data":` + payload + `}` }

// teamPlatform is the Team Vault's endpoints for the CLI tests.
type teamPlatform struct {
	t        *testing.T
	mu       sync.Mutex
	enrolled []string // bearers enrolment came with
	grants   int
	fetched  int
}

func (p *teamPlatform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var rec teamvault.Signed
	_ = json.NewDecoder(r.Body).Decode(&rec)
	check := func(kind string) {
		msg := append(fmt.Appendf(nil, "openbox-approval/2\x00%s\x00", kind), rec.Payload...)
		if err := approvalsig.VerifyWith(approvalsigtest.PublicKey, msg, rec.Signature); err != nil {
			p.t.Errorf("%s not signed by this machine: %v", kind, err)
		}
	}
	switch r.Method + " " + r.URL.Path {
	case "POST /team-vault/devices":
		p.enrolled = append(p.enrolled, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, wrap(`{"id":"dev-1","public_key":"ed25519:x","label":"mac"}`))
	case "GET /team-vault/accounts":
		_, _ = io.WriteString(w, wrap(`[{"id":"a3","name":"AWS dev","kind":"aws","status":"active","max_ttl_seconds":3600,
			"config":{"role_arn":"arn:aws:iam::123456789012:role/dev","region":"eu-west-1"}}]`))
	case "POST /team-vault/grants":
		check(teamvault.KindGrant)
		p.grants++
		_, _ = io.WriteString(w, wrap(`{"id":"g1","account_id":"a3","status":"approved"}`))
	case "GET /team-vault/grants/g1":
		_, _ = io.WriteString(w, wrap(`{"id":"g1","account_id":"a3","status":"approved"}`))
	case "POST /team-vault/grants/g1/credential":
		check(teamvault.KindFetch)
		p.fetched++
		_, _ = io.WriteString(w, wrap(`{"grant_id":"g1","credential":{"kind":"aws","values":{"AWS_ACCESS_KEY_ID":"ASIA1","AWS_SECRET_ACCESS_KEY":"s","AWS_SESSION_TOKEN":"t"},"expires_at":"2099-01-01T00:00:00Z"}}`))
	case "GET /team-vault/grants":
		_, _ = io.WriteString(w, wrap(`[{"id":"g1","account_name":"AWS dev","status":"fetched","purpose":"deploy"}]`))
	default:
		w.WriteHeader(404)
	}
}

// The whole round for a team account: an agent asks for team.aws-dev, the developer approves
// with Touch ID alone (no Keychain item is read), the lane asks the platform for the grant
// and fetches it, both signed with this machine's approval key, and the agent's command gets
// the AWS session.
func TestTeamVaultAccountApprovedWithTouchIDAlone(t *testing.T) {
	defer approvalsigtest.Use()()
	p := &teamPlatform{t: t}
	srv := httptest.NewServer(p)
	defer srv.Close()
	home := t.TempDir()
	if err := teamvault.SaveEnrolment(home, teamvault.Enrolment{DeviceID: "dev-1", BackendURL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	src := &teamvault.Source{Client: &teamvault.Client{Base: srv.URL, Token: func(context.Context) (string, error) { return "tok", nil }},
		Home: home, Sign: teamVaultSign}
	v := startVaultLane(t, src)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var l api.VaultListResp
		if err := vaultCall("/vault/list", api.Req{}, &l, false); err == nil && len(l.Accounts) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the team account was not listed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	var g *api.VaultResp
	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		g, runErr = vaultAsk(io.Discard, api.Req{Via: "cli", Account: "team.aws-dev", Purpose: "deploy the fix"}, 10*time.Second)
	}()
	var st vaultlane.StatusResp
	for len(st.Approvals) == 0 && time.Now().Before(deadline) {
		if err := vaultCall("/vault/status", api.Req{}, &st, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.Approvals) != 1 || st.Team != "connected" {
		t.Fatalf("status %+v", st)
	}
	var ops []string
	vaultHelper = func(op, account, reason string, _ []byte) ([]byte, error) {
		ops = append(ops, op+" "+account)
		if op != "confirm" {
			return nil, errors.New("a team account's approval read the Keychain")
		}
		return nil, nil
	}
	code, out, errOut := runVaultCLI(t, "", "answer", st.Approvals[0].ID, "--approve", "--json")
	if code != 0 || !strings.Contains(out, `"state":"approved"`) {
		t.Fatalf("answer: %d %s %s", code, out, errOut)
	}
	<-done
	if runErr != nil {
		t.Fatal(runErr)
	}
	if len(ops) != 1 || ops[0] != "confirm team.aws-dev" {
		t.Fatalf("helper calls %v", ops)
	}
	if g.Env["AWS_ACCESS_KEY_ID"] != "ASIA1" || g.Env["AWS_REGION"] != "eu-west-1" || p.grants != 1 || p.fetched != 1 {
		t.Fatalf("grant %+v, platform %d/%d", g.Env, p.grants, p.fetched)
	}
	disk, _ := os.ReadFile(filepath.Join(v.dir, vaultlane.StateFile))
	if strings.Contains(string(disk), "ASIA1") {
		t.Fatalf("the session is on disk: %s", disk)
	}
}

func TestTeamVaultEnrolSignsInAgain(t *testing.T) {
	defer approvalsigtest.Use()()
	p := &teamPlatform{t: t}
	srv := httptest.NewServer(p)
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	t.Setenv(devconfig.EnvBackendURL, srv.URL)
	t.Setenv(devconfig.EnvOrganization, "acme")
	for _, k := range governedSessionMarkers {
		t.Setenv(k, "")
	}
	oldKey := approvalPublicKeyFn
	approvalPublicKeyFn = func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil }
	defer func() { approvalPublicKeyFn = oldKey }()
	logins := 0
	var out, errb strings.Builder
	a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv,
		newLogin: func(_ context.Context, backendURL, org string) (*devicelogin.Result, error) {
			logins++
			return &devicelogin.Result{AccessToken: "fresh", RefreshToken: "rt-fresh"}, nil
		}}
	if code := a.runVault([]string{"team", "enroll", "--label", "mac"}); code != 0 {
		t.Fatalf("enroll: %d %s %s", code, out.String(), errb.String())
	}
	e, err := teamvault.LoadEnrolment(home)
	if err != nil || e.DeviceID != "dev-1" || e.BackendURL != srv.URL || logins != 1 || len(p.enrolled) != 1 || p.enrolled[0] != "Bearer fresh" {
		t.Fatalf("enrolment %+v %v, logins %d, bearers %v", e, err, logins, p.enrolled)
	}
	// From inside an agent's shell, enrolling is refused before anyone is asked to sign in.
	t.Setenv("CLAUDECODE", "1")
	if code := a.runVault([]string{"team", "enroll"}); code == 0 || logins != 1 {
		t.Fatalf("an agent enrolled: %d, logins %d", code, logins)
	}
}
