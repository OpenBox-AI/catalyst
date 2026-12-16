package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
)

func TestClaimAgents_SignsInOnceAndClaimsEachAgentWithItsOwnNonce(t *testing.T) {
	a, out, errb := testApp(nil)
	var claims []string
	logins := 0
	code := a.claimAgents(context.Background(), loginDeps{
		agents: func() []registeredAgent {
			return []registeredAgent{{tool: "claude-code", agentID: "a-1"}, {tool: "codex", agentID: "a-2"}}
		},
		login: func(context.Context) (string, error) { logins++; return "user-jwt", nil },
		nonce: func(_ context.Context, tool string) (string, error) { return "nonce-" + tool, nil },
		claim: func(_ context.Context, jwt, agentID, nonce string) error {
			claims = append(claims, jwt+"|"+agentID+"|"+nonce)
			if agentID == "a-2" {
				return &backend.APIError{StatusCode: 409}
			}
			return nil
		},
	})
	// One agent linked, one owned by someone else: the run succeeds for the
	// linked one and names the conflict as an error.
	if code != exitOK || logins != 1 {
		t.Fatalf("code=%d logins=%d stderr=%s", code, logins, errb)
	}
	if strings.Join(claims, ",") != "user-jwt|a-1|nonce-claude-code,user-jwt|a-2|nonce-codex" {
		t.Fatalf("claims = %v", claims)
	}
	if !strings.Contains(out.String(), "a-1 is now linked") || !strings.Contains(out.String(), "not stored") {
		t.Fatalf("stdout = %s", out)
	}
	if !strings.Contains(errb.String(), "a-2 is owned by someone else") {
		t.Fatalf("stderr = %s; want the conflict named", errb)
	}
}

func TestClaimAgents_RefusesWithoutAnAgentAndReportsAFailedSignIn(t *testing.T) {
	a, _, errb := testApp(nil)
	if code := a.claimAgents(context.Background(), loginDeps{agents: func() []registeredAgent { return nil }}); code == exitOK ||
		!strings.Contains(errb.String(), "openbox init") {
		t.Fatalf("no agents: code=%d stderr=%s", code, errb)
	}
	a, _, errb = testApp(nil)
	code := a.claimAgents(context.Background(), loginDeps{
		agents: func() []registeredAgent { return []registeredAgent{{tool: "codex", agentID: "a-2"}} },
		login:  func(context.Context) (string, error) { return "", errors.New("access denied") },
	})
	if code == exitOK || !strings.Contains(errb.String(), "sign-in did not complete") {
		t.Fatalf("failed sign-in: code=%d stderr=%s", code, errb)
	}
}

func TestBackendClaim_SendsTheUserTokenAndNonce(t *testing.T) {
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/csrf" {
			w.Header().Set("x-csrf-token", "csrf-value")
			http.SetCookie(w, &http.Cookie{Name: "__Host-openbox.x-csrf-token", Value: "csrf-cookie"})
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/agent/a-1/claim" || r.Header.Get("Authorization") != "Bearer user-jwt" {
			t.Errorf("%s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var body strings.Builder
		buf := make([]byte, 256)
		n, _ := r.Body.Read(buf)
		body.Write(buf[:n])
		if !strings.Contains(body.String(), `"nonce":"n-1"`) {
			t.Errorf("body = %s", body.String())
		}
		_, _ = w.Write([]byte(`{"agent_id":"a-1","owner_id":"u-1"}`))
	}))
	defer srv.Close()
	c := backend.New(srv.URL, "user-jwt", "openbox-cli")
	c.HTTP = srv.Client()
	res, err := c.Claim(context.Background(), "a-1", "n-1")
	if err != nil || res.OwnerID != "u-1" {
		t.Fatalf("claim = %+v %v", res, err)
	}
}

// `openbox auth --login` signs in with the same login as `openbox auth`, so it
// needs the organization alias that login is for; without one it refuses
// before any sign-in starts.
func TestAuthLogin_RequiresOrganizationBeforeSignIn(t *testing.T) {
	isolateHome(t)
	t.Setenv("OPENBOX_ORGANIZATION", "")
	a, _, errb := testApp(nil)
	a.newLogin = func(context.Context, string, string) (*devicelogin.Result, error) {
		t.Fatal("sign-in started without an organization alias")
		return nil, nil
	}
	if code := a.runAuth([]string{"--login"}); code == exitOK {
		t.Fatal("--login succeeded without an organization alias")
	}
	if !strings.Contains(errb.String(), "organization alias") {
		t.Fatalf("stderr = %s", errb)
	}
}

// The org alias the login names is the one `openbox auth` resolves, and the
// claim uses the access token of that login.
func TestUserAccessToken_UsesTheDeveloperLogin(t *testing.T) {
	a, _, _ := testApp(nil)
	var gotOrg string
	a.newLogin = func(_ context.Context, _ string, org string) (*devicelogin.Result, error) {
		gotOrg = org
		return &devicelogin.Result{AccessToken: "user-jwt", RefreshToken: "unused"}, nil
	}
	tok, err := a.userAccessToken(context.Background(), "https://backend.example", "acme")
	if err != nil || tok != "user-jwt" || gotOrg != "acme" {
		t.Fatalf("token=%q err=%v org=%q", tok, err, gotOrg)
	}
}
