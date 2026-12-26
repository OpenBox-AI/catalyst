package devicelogin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"golang.org/x/oauth2"
)

// asTerminal stands in for a developer at a terminal: the tests run without
// one, and the terminal check is the one input Login does not take from its
// Config. TestLoginWithoutATerminalRefuses runs the real check.
func asTerminal(t *testing.T) {
	t.Helper()
	prev := requireTerminal
	requireTerminal = func(*os.File) error { return nil }
	t.Cleanup(func() { requireTerminal = prev })
}

func discover(t *testing.T, f *fakeIdP) *Discovery {
	t.Helper()
	d, err := Discover(context.Background(), f.srv.Client(), f.srv.URL)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	return d
}

func login(t *testing.T, f *fakeIdP, out *bytes.Buffer) (*Result, error) {
	t.Helper()
	d := discover(t, f)
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, f.srv.Client())
	return Login(ctx, Config{Discovery: d, Organization: "acme", HTTP: f.srv.Client(), Out: out})
}

func TestLoginCompletesAfterPendingPolls(t *testing.T) {
	asTerminal(t)
	f := newFakeIdP(t)
	access := fakeJWT(t, goodClaims())
	f.tokenScript = []tokenAnswer{
		{errorCode: "authorization_pending"},
		{errorCode: "authorization_pending"},
		{accessToken: access, refreshToken: "refresh-1"},
	}
	var out bytes.Buffer
	res, err := login(t, f, &out)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if res.AccessToken != access {
		t.Fatalf("AccessToken = %q, want the fake's token", res.AccessToken)
	}
	if res.Subject != "user-sub-1" || res.Email != "dev@example.test" {
		t.Fatalf("Subject/Email = %q/%q", res.Subject, res.Email)
	}
	if len(f.tokenForms) != 3 {
		t.Fatalf("token polls = %d, want 3", len(f.tokenForms))
	}
	for i, form := range f.tokenForms {
		if got := form.Get("grant_type"); got != "urn:ietf:params:oauth:grant-type:device_code" {
			t.Errorf("poll %d grant_type = %q", i, got)
		}
		if got := form.Get("client_id"); got != "openbox-cli" {
			t.Errorf("poll %d client_id in the form body = %q", i, got)
		}
		if got := form.Get("device_code"); got != fakeDeviceCode {
			t.Errorf("poll %d device_code = %q", i, got)
		}
	}
	if f.tokenBasicAuth {
		t.Fatal("a poll carried HTTP Basic auth; the client must send its id in the form body only")
	}
}

func TestLoginRequestsTheOrganizationScope(t *testing.T) {
	asTerminal(t)
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{accessToken: fakeJWT(t, goodClaims()), refreshToken: "refresh-1"}}
	res, err := login(t, f, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if len(f.deviceForms) != 1 {
		t.Fatalf("device requests = %d, want 1", len(f.deviceForms))
	}
	if got := f.deviceForms[0].Get("scope"); got != "openid offline_access organization:acme" {
		t.Fatalf("scope = %q", got)
	}
	if got := f.deviceForms[0].Get("client_id"); got != "openbox-cli" {
		t.Fatalf("client_id = %q", got)
	}
	if res.RefreshToken != "refresh-1" {
		t.Fatalf("RefreshToken = %q, want refresh-1", res.RefreshToken)
	}
}

// The realm enforces PKCE on openbox-cli (its browser step-up needs it), and
// Keycloak then demands it on the device grant too: the device request
// carries an S256 challenge and every poll the verifier behind it.
func TestLoginSendsPKCE(t *testing.T) {
	asTerminal(t)
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{errorCode: "authorization_pending"}, {accessToken: fakeJWT(t, goodClaims()), refreshToken: "refresh-1"}}
	if _, err := login(t, f, &bytes.Buffer{}); err != nil {
		t.Fatalf("Login: %v", err)
	}
	device := f.deviceForms[0]
	if device.Get("code_challenge_method") != "S256" || device.Get("code_challenge") == "" {
		t.Fatalf("device request = %v, want an S256 code_challenge", device)
	}
	for i, form := range f.tokenForms {
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != device.Get("code_challenge") {
			t.Fatalf("poll %d carries no verifier for the challenge", i)
		}
	}
}

func TestLoginPrintsTheCodeAndURLOnce(t *testing.T) {
	t.Run("without a complete URI", func(t *testing.T) {
		asTerminal(t)
		f := newFakeIdP(t)
		access := fakeJWT(t, goodClaims())
		f.tokenScript = []tokenAnswer{{accessToken: access, refreshToken: "refresh-1"}}
		var out bytes.Buffer
		if _, err := login(t, f, &out); err != nil {
			t.Fatalf("Login: %v", err)
		}
		s := out.String()
		if n := strings.Count(s, fakeUserCode); n != 1 {
			t.Errorf("user code printed %d times:\n%s", n, s)
		}
		if n := strings.Count(s, f.verificationURI()); n != 1 {
			t.Errorf("verification URI printed %d times:\n%s", n, s)
		}
		if strings.Contains(s, "Or open:") {
			t.Errorf("printed an Or open: line with no complete URI:\n%s", s)
		}
		for _, want := range []string{"Log in to OpenBox as a developer.", "  Open: " + f.verificationURI(), "  Code: " + fakeUserCode, "expires in 5 minutes"} {
			if !strings.Contains(s, want) {
				t.Errorf("output lacks %q:\n%s", want, s)
			}
		}
		if strings.Contains(s, access) || strings.Contains(s, "refresh-1") {
			t.Fatalf("output contains a token:\n%s", s)
		}
	})
	t.Run("with a complete URI", func(t *testing.T) {
		// The complete URI embeds the user code and skips the step where the
		// person compares codes, so it is never shown: only the URI and the
		// code, for the person to put together.
		asTerminal(t)
		f := newFakeIdP(t)
		f.verifyComplete = f.verificationURI() + "?user_code=" + fakeUserCode
		f.tokenScript = []tokenAnswer{{accessToken: fakeJWT(t, goodClaims()), refreshToken: "refresh-1"}}
		var out bytes.Buffer
		if _, err := login(t, f, &out); err != nil {
			t.Fatalf("Login: %v", err)
		}
		s := out.String()
		if strings.Contains(s, f.verifyComplete) || strings.Contains(s, "Or open:") {
			t.Errorf("the code-bearing URI was printed:\n%s", s)
		}
		if n := strings.Count(s, "  Code: "+fakeUserCode+"\n"); n != 1 {
			t.Errorf("Code: line printed %d times:\n%s", n, s)
		}
		if n := strings.Count(s, "  Open: "+f.verificationURI()+"\n"); n != 1 {
			t.Errorf("Open: line printed %d times:\n%s", n, s)
		}
	})
}

func TestLoginSlowDownIsHonoured(t *testing.T) {
	asTerminal(t)
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{
		{errorCode: "slow_down"},
		{accessToken: fakeJWT(t, goodClaims()), refreshToken: "refresh-1"},
	}
	if _, err := login(t, f, &bytes.Buffer{}); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if len(f.tokenTimes) != 2 {
		t.Fatalf("token polls = %d, want 2", len(f.tokenTimes))
	}
	// The interval is 1 s; slow_down adds 5 s for this and every later poll.
	gap := f.tokenTimes[1].Sub(f.tokenTimes[0])
	if gap < 5500*time.Millisecond {
		t.Fatalf("poll gap after slow_down = %v, want at least interval+5s", gap)
	}
}

func TestLoginAccessDeniedIsAClearError(t *testing.T) {
	asTerminal(t)
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{errorCode: "access_denied"}}
	_, err := login(t, f, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "declined") {
		t.Fatalf("err = %v, want a sentence saying the login was declined", err)
	}
}

func TestLoginExpiryIsAClearError(t *testing.T) {
	t.Run("expired_token", func(t *testing.T) {
		asTerminal(t)
		f := newFakeIdP(t)
		f.tokenScript = []tokenAnswer{{errorCode: "expired_token"}}
		_, err := login(t, f, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("err = %v, want a sentence saying the login timed out", err)
		}
	})
	t.Run("deadline passed", func(t *testing.T) {
		f := newFakeIdP(t)
		d := discover(t, f)
		ctx := context.WithValue(context.Background(), oauth2.HTTPClient, f.srv.Client())
		resp := &oauth2.DeviceAuthResponse{DeviceCode: fakeDeviceCode, UserCode: fakeUserCode, Interval: 1, Expiry: time.Now().Add(-time.Second)}
		_, err := awaitToken(ctx, oauthConfig(d, "acme"), resp, oauth2.GenerateVerifier())
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("err = %v, want a sentence saying the login timed out", err)
		}
	})
}

func TestDiscoveryIssuerMismatchRefuses(t *testing.T) {
	f := newFakeIdP(t)
	f.discoveryIssuer = f.srv.URL + "/realms/other"
	_, err := Discover(context.Background(), f.srv.Client(), f.srv.URL)
	if err == nil {
		t.Fatal("Discover accepted a discovery document naming another issuer")
	}
	for _, want := range []string{f.issuer(), f.discoveryIssuer} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if len(f.deviceForms) != 0 {
		t.Fatal("a device request was made after the mismatch")
	}
}

func TestDiscoveryRefusesPlainHTTPAndAForeignIssuer(t *testing.T) {
	t.Run("plain http to a remote backend", func(t *testing.T) {
		f := newFakeIdP(t)
		_, err := Discover(context.Background(), f.srv.Client(), "http://api.openbox.example")
		if err == nil || !strings.Contains(err.Error(), "https") {
			t.Fatalf("err = %v, want a refusal naming https", err)
		}
		if f.requests != 0 {
			t.Fatalf("%d requests made before the refusal", f.requests)
		}
	})
	t.Run("an issuer outside the deployment", func(t *testing.T) {
		f := newFakeIdP(t)
		f.cliLoginIssuer = "https://login.attacker.example/realms/openbox"
		_, err := Discover(context.Background(), f.srv.Client(), f.srv.URL)
		if err == nil {
			t.Fatal("Discover accepted an issuer on another domain")
		}
		for _, want := range []string{"127.0.0.1", "login.attacker.example", "not part of the same deployment"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lacks %q", err, want)
			}
		}
		if f.discoveryCalls != 0 {
			t.Fatal("the foreign issuer's discovery document was fetched")
		}
	})
	t.Run("loopback over http is allowed", func(t *testing.T) {
		f := newFakeIdP(t)
		d := discover(t, f)
		if d.ClientID != "openbox-cli" || d.Issuer != f.issuer() || d.DeviceAuthURL == "" || d.TokenURL == "" || d.RevocationURL == "" {
			t.Fatalf("Discovery = %+v", d)
		}
	})
	t.Run("loopback hosts", func(t *testing.T) {
		for _, h := range []string{"127.0.0.1", "::1", "localhost", "LOCALHOST"} {
			if !IsLoopback(h) {
				t.Errorf("IsLoopback(%q) = false", h)
			}
		}
		for _, h := range []string{"", "api.openbox.ai", "10.0.0.1", "localhost.attacker.example"} {
			if IsLoopback(h) {
				t.Errorf("IsLoopback(%q) = true", h)
			}
		}
	})
}

func tokenWith(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	c := goodClaims()
	mutate(c)
	return fakeJWT(t, c)
}

func TestTokenWithoutTheOrganizationClaimRefuses(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"other alias key": func(c map[string]any) {
			c["organization"] = map[string]any{"other": map[string]any{"id": "x"}}
		},
		"no claim": func(c map[string]any) { delete(c, "organization") },
		"scope for another alias": func(c map[string]any) {
			c["scope"] = "openid organization:other"
		},
		"no organization scope": func(c map[string]any) { c["scope"] = "openid" },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := checkClaims(tokenWith(t, mutate), "acme", "openbox-cli", time.Now())
			if err == nil || !strings.Contains(err.Error(), `not a member of organization "acme"`) {
				t.Fatalf("err = %v, want the not-a-member sentence", err)
			}
		})
	}
}

func TestTokenWithWrongAzpRefuses(t *testing.T) {
	_, err := checkClaims(tokenWith(t, func(c map[string]any) { c["azp"] = "openbox" }), "acme", "openbox-cli", time.Now())
	if err == nil || !strings.Contains(err.Error(), `"openbox-cli"`) {
		t.Fatalf("err = %v, want one naming openbox-cli", err)
	}
}

const shapeSentence = "organization claim the backend will not accept"

func TestTokenWithArrayOrganizationClaimRefuses(t *testing.T) {
	_, err := checkClaims(tokenWith(t, func(c map[string]any) { c["organization"] = []any{"acme"} }), "acme", "openbox-cli", time.Now())
	if err == nil || !strings.Contains(err.Error(), shapeSentence) {
		t.Fatalf("err = %v, want the claim-shape sentence", err)
	}
}

func TestTokenWithoutOrganizationIdRefuses(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"no id":    func(c map[string]any) { c["organization"] = map[string]any{"acme": map[string]any{}} },
		"empty id": func(c map[string]any) { c["organization"] = map[string]any{"acme": map[string]any{"id": ""}} },
		"extra key": func(c map[string]any) {
			c["organization"] = map[string]any{"acme": map[string]any{"id": "a"}, "beta": map[string]any{"id": "b"}}
		},
		"two selectors": func(c map[string]any) { c["scope"] = "openid organization:acme organization:beta" },
		"bare selector": func(c map[string]any) { c["scope"] = "openid organization organization:acme" },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := checkClaims(tokenWith(t, mutate), "acme", "openbox-cli", time.Now())
			if err == nil || !strings.Contains(err.Error(), shapeSentence) {
				t.Fatalf("err = %v, want the claim-shape sentence", err)
			}
		})
	}
}

func TestTokenAcceptedFallsBackToPreferredUsername(t *testing.T) {
	c, err := checkClaims(tokenWith(t, func(c map[string]any) {
		delete(c, "email")
		c["preferred_username"] = "dev"
	}), "acme", "openbox-cli", time.Now())
	if err != nil {
		t.Fatalf("checkClaims: %v", err)
	}
	if c.email != "dev" || c.sub != "user-sub-1" || c.azp != "openbox-cli" || c.exp.IsZero() {
		t.Fatalf("claims = %+v", c)
	}
}

func TestLoginWithoutATerminalRefuses(t *testing.T) {
	f := newFakeIdP(t)
	d := discover(t, f)
	before := f.requests
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	_, err = Login(context.Background(), Config{Discovery: d, Organization: "acme", HTTP: f.srv.Client(), Out: &bytes.Buffer{}, Stdin: r})
	if !errors.Is(err, prompt.ErrNotATerminal) {
		t.Fatalf("err = %v, want prompt.ErrNotATerminal", err)
	}
	if f.requests != before {
		t.Fatalf("%d requests made without a terminal", f.requests-before)
	}
}

func TestLoginWithoutARefreshTokenRefuses(t *testing.T) {
	asTerminal(t)
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{accessToken: fakeJWT(t, goodClaims())}}
	_, err := login(t, f, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "issued no refresh token") {
		t.Fatalf("err = %v, want the no-refresh-token sentence", err)
	}
}

func TestNothingSecretReachesTheTrace(t *testing.T) {
	dir := t.TempDir()
	prev := trace.Dir()
	trace.SetDir(dir)
	t.Cleanup(func() { trace.SetDir(prev) })

	asTerminal(t)
	f := newFakeIdP(t)
	access := fakeJWT(t, goodClaims())
	f.tokenScript = []tokenAnswer{
		{accessToken: access, refreshToken: "refresh-secret-1"},
		{accessToken: access, refreshToken: "refresh-secret-2"},
	}
	res, err := login(t, f, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if _, err := Refresh(context.Background(), f.srv.Client(), discover(t, f), "acme", res.RefreshToken); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	var all strings.Builder
	authRecords := 0
	err = filepath.WalkDir(dir, func(p string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		all.Write(raw)
		authRecords += strings.Count(string(raw), `"stage":"auth"`)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if authRecords < 2 {
		t.Fatalf("%d auth records in the trace; the grep below would pass vacuously", authRecords)
	}
	for _, secret := range []string{access, fakeDeviceCode, fakeUserCode, "refresh-secret-1", "refresh-secret-2"} {
		if strings.Contains(all.String(), secret) {
			t.Errorf("the trace contains %q", secret)
		}
	}
}

func TestRefreshReturnsARotatedToken(t *testing.T) {
	f := newFakeIdP(t)
	access := fakeJWT(t, goodClaims())
	f.tokenScript = []tokenAnswer{{accessToken: access, refreshToken: "refresh-2"}}
	res, err := Refresh(context.Background(), f.srv.Client(), discover(t, f), "acme", "refresh-1")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if res.AccessToken != access || res.RefreshToken != "refresh-2" || res.Email != "dev@example.test" {
		t.Fatalf("Result = %+v", res)
	}
	form := f.tokenForms[0]
	if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "refresh-1" || form.Get("client_id") != "openbox-cli" {
		t.Fatalf("refresh form = %v", form)
	}
	if f.tokenBasicAuth {
		t.Fatal("the refresh carried HTTP Basic auth")
	}

	t.Run("an unrotated token is kept", func(t *testing.T) {
		f.tokenScript = []tokenAnswer{{accessToken: access}}
		res, err := Refresh(context.Background(), f.srv.Client(), discover(t, f), "acme", "refresh-1")
		if err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if res.RefreshToken != "refresh-1" {
			t.Fatalf("RefreshToken = %q, want the input kept", res.RefreshToken)
		}
	})
	t.Run("claims are checked", func(t *testing.T) {
		f.tokenScript = []tokenAnswer{{accessToken: tokenWith(t, func(c map[string]any) { c["azp"] = "openbox" }), refreshToken: "refresh-3"}}
		_, err := Refresh(context.Background(), f.srv.Client(), discover(t, f), "acme", "refresh-1")
		if err == nil || !strings.Contains(err.Error(), `"openbox-cli"`) {
			t.Fatalf("err = %v, want the azp refusal", err)
		}
	})
}

func TestRefreshInvalidGrantIsLoginExpired(t *testing.T) {
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{errorCode: "invalid_grant"}}
	_, err := Refresh(context.Background(), f.srv.Client(), discover(t, f), "acme", "refresh-1")
	if !errors.Is(err, ErrLoginExpired) {
		t.Fatalf("err = %v, want ErrLoginExpired", err)
	}
}

func TestRevokePostsToTheRevocationEndpoint(t *testing.T) {
	f := newFakeIdP(t)
	d := discover(t, f)
	if err := Revoke(context.Background(), f.srv.Client(), d, "refresh-1"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if len(f.revokeForms) != 1 {
		t.Fatalf("revoke calls = %d", len(f.revokeForms))
	}
	form := f.revokeForms[0]
	if form.Get("token") != "refresh-1" || form.Get("token_type_hint") != "refresh_token" || form.Get("client_id") != "openbox-cli" {
		t.Fatalf("revoke form = %v", form)
	}

	t.Run("a failing POST is an error", func(t *testing.T) {
		f.revokeStatus = 503
		if err := Revoke(context.Background(), f.srv.Client(), d, "refresh-1"); err == nil {
			t.Fatal("Revoke returned nil on a 503")
		}
	})
	t.Run("no endpoint is an error", func(t *testing.T) {
		f2 := newFakeIdP(t)
		f2.revocation = false
		d2 := discover(t, f2)
		if err := Revoke(context.Background(), f2.srv.Client(), d2, "refresh-1"); err == nil {
			t.Fatal("Revoke returned nil with no revocation endpoint")
		}
		if len(f2.revokeForms) != 0 {
			t.Fatal("a revocation was posted with no endpoint advertised")
		}
	})
}

// TestDiscoveryRefusesEndpointsOutsideTheDeployment the discovery document
// names where the device code, the refresh token and its revocation are sent.
// Each must be https (loopback excepted) and on the issuer's own deployment,
// or a document that merely echoes the right issuer could route the login
// elsewhere.
func TestDiscoveryRefusesEndpointsOutsideTheDeployment(t *testing.T) {
	for _, key := range []string{"device_authorization_endpoint", "token_endpoint", "revocation_endpoint", "authorization_endpoint"} {
		for name, value := range map[string]string{
			"plain http":     "http://idp.attacker.example/endpoint",
			"foreign domain": "https://login.attacker.example/endpoint",
		} {
			t.Run(key+" "+name, func(t *testing.T) {
				f := newFakeIdP(t)
				f.endpoints = map[string]string{key: value}
				_, err := Discover(context.Background(), f.srv.Client(), f.srv.URL)
				if err == nil {
					t.Fatalf("Discover accepted %s = %s", key, value)
				}
				if !strings.Contains(err.Error(), key) {
					t.Errorf("error %q does not name %s", err, key)
				}
			})
		}
	}
}

// TestRedirectsAreRefused no request this package makes follows a redirect:
// a 307 would re-POST the form carrying a refresh token to wherever it points,
// and a 302 on discovery would swap in another document.
func TestRedirectsAreRefused(t *testing.T) {
	t.Run("discovery", func(t *testing.T) {
		f := newFakeIdP(t)
		f.redirect = "/auth/cli-login"
		if _, err := Discover(context.Background(), f.srv.Client(), f.srv.URL); err == nil {
			t.Fatal("Discover followed a redirect")
		}
		if f.elsewhereHits != 0 {
			t.Fatal("the redirect target was requested")
		}
	})
	t.Run("refresh", func(t *testing.T) {
		f := newFakeIdP(t)
		d := discover(t, f)
		f.redirect = "/realms/openbox/protocol/openid-connect/token"
		if _, err := Refresh(context.Background(), f.srv.Client(), d, "acme", "refresh-1"); err == nil {
			t.Fatal("Refresh followed a redirect")
		}
		if f.elsewhereHits != 0 {
			t.Fatal("the refresh token was re-posted to the redirect target")
		}
	})
	t.Run("revoke", func(t *testing.T) {
		f := newFakeIdP(t)
		d := discover(t, f)
		f.redirect = "/realms/openbox/protocol/openid-connect/revoke"
		if err := Revoke(context.Background(), f.srv.Client(), d, "refresh-1"); err == nil {
			t.Fatal("Revoke followed a redirect")
		}
		if f.elsewhereHits != 0 {
			t.Fatal("the refresh token was re-posted to the redirect target")
		}
	})
	t.Run("login", func(t *testing.T) {
		asTerminal(t)
		f := newFakeIdP(t)
		d := discover(t, f)
		f.redirect = "/realms/openbox/protocol/openid-connect/auth/device"
		_, err := Login(context.Background(), Config{Discovery: d, Organization: "acme", HTTP: f.srv.Client(), Out: &bytes.Buffer{}})
		if err == nil || f.elsewhereHits != 0 {
			t.Fatalf("Login followed a redirect (err=%v, hits=%d)", err, f.elsewhereHits)
		}
	})
}

// TestTokenAlreadyExpiredRefuses an access token whose exp has passed (beyond
// a small clock skew) is refused here, with the likely cause, rather than sent
// to the backend for a bare 401.
func TestTokenAlreadyExpiredRefuses(t *testing.T) {
	expired := tokenWith(t, func(c map[string]any) { c["exp"] = time.Now().Add(-10 * time.Minute).Unix() })
	_, err := checkClaims(expired, "acme", "openbox-cli", time.Now())
	if err == nil || !strings.Contains(err.Error(), "already expired") {
		t.Fatalf("err = %v, want the expired-token sentence", err)
	}
	skewed := tokenWith(t, func(c map[string]any) { c["exp"] = time.Now().Add(-10 * time.Second).Unix() })
	if _, err := checkClaims(skewed, "acme", "openbox-cli", time.Now()); err != nil {
		t.Fatalf("a token inside the clock skew was refused: %v", err)
	}
}

// TestLoginWithoutAnExpiryStillTimesOut an identity provider that omits
// expires_in must not leave the poll running forever: the wait falls back to
// a fixed lifetime.
func TestLoginWithoutAnExpiryStillTimesOut(t *testing.T) {
	prev := defaultDeviceCodeLifetime
	defaultDeviceCodeLifetime = 1500 * time.Millisecond
	t.Cleanup(func() { defaultDeviceCodeLifetime = prev })

	f := newFakeIdP(t)
	d := discover(t, f)
	for i := 0; i < 10; i++ {
		f.tokenScript = append(f.tokenScript, tokenAnswer{errorCode: "authorization_pending"})
	}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, f.srv.Client())
	resp := &oauth2.DeviceAuthResponse{DeviceCode: fakeDeviceCode, UserCode: fakeUserCode, Interval: 1}
	start := time.Now()
	_, err := awaitToken(ctx, oauthConfig(d, "acme"), resp, oauth2.GenerateVerifier())
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the wait took %v; the fallback lifetime did not apply", time.Since(start))
	}
}

// TestRefreshKeepsTheRotatedTokenOnAClaimsFailure the realm rotates the
// refresh token on every use and accepts no reuse, so once the exchange has
// answered, the stored token is spent: even when the new access token fails
// the claim check, the rotated refresh token comes back for the caller to save.
func TestRefreshKeepsTheRotatedTokenOnAClaimsFailure(t *testing.T) {
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{accessToken: tokenWith(t, func(c map[string]any) { c["azp"] = "openbox" }), refreshToken: "refresh-rotated"}}
	res, err := Refresh(context.Background(), f.srv.Client(), discover(t, f), "acme", "refresh-1")
	if err == nil {
		t.Fatal("Refresh accepted a token issued to another client")
	}
	if res == nil || res.RefreshToken != "refresh-rotated" {
		t.Fatalf("Result = %+v; the rotated refresh token must survive a claims failure", res)
	}
	if res.AccessToken != "" {
		t.Fatal("an access token that failed its claim check was returned")
	}
}

// TestSessionIDReadsTheRefreshTokensSid the sid says which identity-provider
// session a refresh token belongs to; it is read without verification, and
// anything that is not a JWT with a string sid has none.
func TestSessionIDReadsTheRefreshTokensSid(t *testing.T) {
	if got := SessionID(fakeJWT(t, map[string]any{"sid": "session-1", "typ": "Offline"})); got != "session-1" {
		t.Fatalf("SessionID = %q, want session-1", got)
	}
	for _, opaque := range []string{"", "not-a-jwt", fakeJWT(t, map[string]any{"typ": "Offline"}), fakeJWT(t, map[string]any{"sid": 7})} {
		if got := SessionID(opaque); got != "" {
			t.Errorf("SessionID(%q) = %q, want empty", opaque, got)
		}
	}
}

// TestDiscoveryAcceptsALocalStackAcrossLoopbackNames a local run serves the
// backend on 127.0.0.1 and the identity provider on localhost (different
// ports): both are this machine, so discovery accepts the pair.
func TestDiscoveryAcceptsALocalStackAcrossLoopbackNames(t *testing.T) {
	f := newFakeIdP(t)
	idp := newFakeIdP(t)
	f.cliLoginIssuer = strings.Replace(idp.issuer(), "127.0.0.1", "localhost", 1)
	idp.cliLoginIssuer = f.cliLoginIssuer
	idp.endpoints = map[string]string{
		"token_endpoint":      f.cliLoginIssuer + "/protocol/openid-connect/token",
		"revocation_endpoint": f.cliLoginIssuer + "/protocol/openid-connect/revoke",
	}
	d, err := Discover(context.Background(), f.srv.Client(), f.srv.URL)
	if err != nil {
		t.Fatalf("Discover refused a loopback backend and a localhost issuer: %v", err)
	}
	if d.Issuer != f.cliLoginIssuer {
		t.Fatalf("Issuer = %q, want %q", d.Issuer, f.cliLoginIssuer)
	}
}

func TestDiscoveryKeepsRefreshCredentialsOnIssuerOrigin(t *testing.T) {
	for _, key := range []string{"token_endpoint", "revocation_endpoint"} {
		t.Run(key, func(t *testing.T) {
			backend, issuer, alternate := newFakeIdP(t), newFakeIdP(t), newFakeIdP(t)
			backend.cliLoginIssuer = issuer.issuer()
			ctx := context.Background()
			d := discover(t, backend)
			if d.Issuer != issuer.issuer() || issuer.discoveryCalls != 1 {
				t.Fatal("separate backend and issuer were not honored")
			}
			if err := Revoke(ctx, backend.srv.Client(), d, "refresh-1"); err != nil || len(issuer.revokeForms) != 1 {
				t.Fatalf("approved revocation failed: %v", err)
			}
			issuer.endpoints = map[string]string{key: alternate.srv.URL + "/other"}
			if _, err := Discover(ctx, backend.srv.Client(), backend.srv.URL); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("alternate %s accepted or misreported: %v", key, err)
			}
			if alternate.requests != 0 {
				t.Fatalf("alternate receiver got %d requests", alternate.requests)
			}
		})
	}
}

func TestDiscoveryRejectsAmbiguousIssuer(t *testing.T) {
	for _, suffix := range []string{"?tenant=other", "#fragment", "?"} {
		f := newFakeIdP(t)
		f.cliLoginIssuer = f.issuer() + suffix
		if _, err := Discover(context.Background(), f.srv.Client(), f.srv.URL); err == nil || f.requests != 1 {
			t.Fatalf("invalid issuer suffix %q, err=%v, requests=%d", suffix, err, f.requests)
		}
	}
}

func TestDiscoveryRefusesAlternateLoopbackHostnameForToken(t *testing.T) {
	f := newFakeIdP(t)
	f.endpoints = map[string]string{"token_endpoint": strings.Replace(f.issuer(), "127.0.0.1", "localhost", 1) + "/token"}
	if _, err := Discover(context.Background(), f.srv.Client(), f.srv.URL); err == nil {
		t.Fatal("accepted an alternate token hostname")
	}
}
