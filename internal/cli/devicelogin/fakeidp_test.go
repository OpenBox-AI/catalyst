package devicelogin

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
)

// fakeIdP is the backend's discovery route and a Keycloak realm in one
// handler: GET /auth/cli-login, the realm's OIDC discovery document, the device
// authorization endpoint, the token endpoint and the revocation endpoint. Every
// token-endpoint answer comes from a scripted list, so a test states exactly
// what the identity provider says on each poll.
type fakeIdP struct {
	t   *testing.T
	srv *memhttptest.Server

	mu sync.Mutex
	// Scripted behaviour.
	cliLoginIssuer  string // "" means <srv>/realms/openbox
	discoveryIssuer string // "" means the same as the backend's issuer
	revocation      bool
	revokeStatus    int
	verifyComplete  string
	interval        int64
	expiresIn       int64
	tokenScript     []tokenAnswer
	// endpoints overrides a discovery document entry by key.
	endpoints map[string]string
	// redirect answers the named path with a 307 to /elsewhere, which counts
	// the requests that follow it.
	redirect      string
	elsewhereHits int

	// Observations.
	cliLoginCalls  int
	discoveryCalls int
	deviceForms    []url.Values
	tokenForms     []url.Values
	tokenTimes     []time.Time
	tokenBasicAuth bool
	revokeForms    []url.Values
	requests       int
}

// tokenAnswer is one scripted token-endpoint reply: an OAuth error code, or a
// token pair.
type tokenAnswer struct {
	status       int
	errorCode    string
	accessToken  string
	refreshToken string
}

const (
	fakeDeviceCode = "fake-device-code-0001"
	fakeUserCode   = "WXYZ-ABCD"
)

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	f := &fakeIdP{t: t, interval: 1, expiresIn: 300, revocation: true, revokeStatus: http.StatusOK}
	f.srv = memhttptest.NewServer(t, http.HandlerFunc(f.serve))
	return f
}

func (f *fakeIdP) issuer() string {
	if f.cliLoginIssuer != "" {
		return f.cliLoginIssuer
	}
	return f.srv.URL + "/realms/openbox"
}

func (f *fakeIdP) verificationURI() string { return f.srv.URL + "/realms/openbox/device" }

func (f *fakeIdP) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	realm := "/realms/openbox"
	if f.redirect != "" && r.URL.Path == f.redirect {
		http.Redirect(w, r, f.srv.URL+"/elsewhere", http.StatusTemporaryRedirect)
		return
	}
	switch {
	case r.URL.Path == "/elsewhere":
		f.elsewhereHits++
		writeJSON(w, http.StatusOK, backendEnvelope(map[string]string{"issuer": f.issuer(), "client_id": "openbox-cli"}))
	case r.Method == http.MethodGet && r.URL.Path == "/auth/cli-login":
		f.cliLoginCalls++
		writeJSON(w, http.StatusOK, backendEnvelope(map[string]string{"issuer": f.issuer(), "client_id": "openbox-cli"}))
	case r.Method == http.MethodGet && r.URL.Path == realm+"/.well-known/openid-configuration":
		f.discoveryCalls++
		iss := f.discoveryIssuer
		if iss == "" {
			iss = f.issuer()
		}
		doc := map[string]string{
			"issuer":                        iss,
			"device_authorization_endpoint": f.srv.URL + realm + "/protocol/openid-connect/auth/device",
			"token_endpoint":                f.srv.URL + realm + "/protocol/openid-connect/token",
			"authorization_endpoint":        f.srv.URL + realm + "/protocol/openid-connect/auth",
		}
		if f.revocation {
			doc["revocation_endpoint"] = f.srv.URL + realm + "/protocol/openid-connect/revoke"
		}
		for k, v := range f.endpoints {
			doc[k] = v
		}
		writeJSON(w, http.StatusOK, doc)
	case r.Method == http.MethodPost && r.URL.Path == realm+"/protocol/openid-connect/auth/device":
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("device form: %v", err)
		}
		f.deviceForms = append(f.deviceForms, r.PostForm)
		body := map[string]any{
			"device_code":      fakeDeviceCode,
			"user_code":        fakeUserCode,
			"verification_uri": f.verificationURI(),
			"expires_in":       f.expiresIn,
			"interval":         f.interval,
		}
		if f.verifyComplete != "" {
			body["verification_uri_complete"] = f.verifyComplete
		}
		writeJSON(w, http.StatusOK, body)
	case r.Method == http.MethodPost && r.URL.Path == realm+"/protocol/openid-connect/token":
		if _, _, ok := r.BasicAuth(); ok {
			f.tokenBasicAuth = true
		}
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("token form: %v", err)
		}
		f.tokenForms = append(f.tokenForms, r.PostForm)
		f.tokenTimes = append(f.tokenTimes, time.Now())
		if len(f.tokenScript) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		a := f.tokenScript[0]
		f.tokenScript = f.tokenScript[1:]
		if a.errorCode != "" {
			status := a.status
			if status == 0 {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]string{"error": a.errorCode})
			return
		}
		body := map[string]any{"access_token": a.accessToken, "token_type": "Bearer", "expires_in": 300}
		if a.refreshToken != "" {
			body["refresh_token"] = a.refreshToken
		}
		writeJSON(w, http.StatusOK, body)
	case r.Method == http.MethodPost && r.URL.Path == realm+"/protocol/openid-connect/revoke":
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("revoke form: %v", err)
		}
		f.revokeForms = append(f.revokeForms, r.PostForm)
		w.WriteHeader(f.revokeStatus)
	default:
		http.NotFound(w, r)
	}
}

// backendEnvelope is the shape the backend's global TransformInterceptor gives
// every response: {"status":200,"data":<payload>}. The identity provider's
// own documents are not wrapped.
func backendEnvelope(v any) map[string]any {
	return map[string]any{"status": 200, "data": v}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// fakeJWT builds an unsigned-looking JWT around claims. It is assembled in
// code, never written as a literal, so nothing in the source looks like a
// token to a secret scanner; the signature segment is filler, which is all a
// shape check can see.
func fakeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	enc := base64.RawURLEncoding
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join([]string{enc.EncodeToString(header), enc.EncodeToString(payload), enc.EncodeToString([]byte("filler"))}, ".")
}

// goodClaims is a token the backend would accept for organization acme, in
// the shape a bootstrapped realm issues it (scope order, the email and
// profile scopes, groups in the organization entry, amr and sid).
func goodClaims() map[string]any {
	return map[string]any{
		"sub":          "user-sub-1",
		"azp":          "openbox-cli",
		"aud":          "example-backend",
		"email":        "dev@example.test",
		"exp":          time.Now().Add(5 * time.Minute).Unix(),
		"scope":        "openid offline_access email organization:acme profile",
		"organization": map[string]any{"acme": map[string]any{"id": "org-uuid-1", "groups": []any{}}},
		"amr":          []any{"pwd"},
		"sid":          "session-1",
	}
}
