package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"testing"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/aivss"
)

func TestCreateParsesResponseAndSendsContract(t *testing.T) {
	var gotBody map[string]any
	var gotAuth, gotClient, gotContentType string
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/agent/create" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotAuth = r.Header.Get("X-API-Key")
		gotClient = r.Header.Get("x-openbox-client")
		gotContentType = r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"agent":{"id":"a-1","agent_name":"dev","tier":"Tier 2","trust_score":0.81},"token":"obx_test_`+repeat("a", 48)+`","identity":{"kid":"kid-x"}}}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "obx_key_"+repeat("f", 48), "openbox-cli")
	reg, err := c.Create(context.Background(), CreateAgentRequest{
		AgentName:   "dev",
		AgentType:   "developer",
		Icon:        "🧑‍💻",
		AivssConfig: aivss.DefaultDeveloperProfile(),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if gotAuth == "" {
		t.Error("expected X-API-Key header to be set")
	}
	if gotClient != "" {
		t.Errorf("x-openbox-client should be empty on the API-key path, got %q", gotClient)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q", gotContentType)
	}
	if gotBody["agent_type"] != "developer" {
		t.Errorf("agent_type = %v, want developer", gotBody["agent_type"])
	}
	if gotBody["icon"] == "" || gotBody["icon"] == nil {
		t.Error("icon must be non-empty (backend DTO @IsNotEmpty)")
	}
	if _, ok := gotBody["aivss_config"]; !ok {
		t.Error("aivss_config must be present")
	}
	if reg.APIKey == "" || reg.Identity.Kid != "kid-x" {
		t.Errorf("bad registration parse: %+v", reg)
	}
	if reg.AgentID != "a-1" || reg.Tier != "Tier 2" {
		t.Errorf("bad agent fields: %+v", reg)
	}
}

func TestCreateBearerPathSetsClientHeader(t *testing.T) {
	var gotAuth, gotClient string
	bootstrapped := false
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotClient = r.Header.Get("x-openbox-client")
		if r.URL.Path == "/auth/csrf" {
			bootstrapped = true
			w.Header().Set("x-csrf-token", "csrf-value")
			http.SetCookie(w, &http.Cookie{Name: "__Host-openbox.x-csrf-token", Value: "csrf-cookie", Path: "/", Secure: true, HttpOnly: true})
			_, _ = io.WriteString(w, `{"data":{"token":"csrf-value"}}`)
			return
		}
		cookie, err := r.Cookie("__Host-openbox.x-csrf-token")
		if !bootstrapped || r.Header.Get("x-csrf-token") != "csrf-value" || err != nil || cookie.Value != "csrf-cookie" {
			t.Error("JWT mutation must carry the authenticated bootstrap token and cookie")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"agent":{"id":"a"},"token":"t","identity":{"kid":"k"}}}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "eyJ.jwt.token", "my-client")
	if _, err := c.Create(context.Background(), CreateAgentRequest{}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if gotAuth != "Bearer eyJ.jwt.token" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotClient != "my-client" {
		t.Errorf("x-openbox-client = %q, want my-client", gotClient)
	}
}

func TestJWTMutationStopsWhenCSRFBootstrapFails(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusOK} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/auth/csrf" {
					t.Error("mutation sent without a valid CSRF bootstrap")
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{}`)
			}))
			defer srv.Close()
			if err := New(srv.URL, "user-jwt", "openbox-cli").Post(context.Background(), "/constraints/proposals", map[string]string{}); err == nil {
				t.Fatal("missing CSRF token and cookie must fail closed")
			}
		})
	}
}

func TestCreateAPIError(t *testing.T) {
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"AIVSS config is required"}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "obx_key_x", "cli")
	_, err := c.Create(context.Background(), CreateAgentRequest{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %v", err)
	}
	if apiErr.StatusCode != 400 {
		t.Errorf("status = %d, want 400", apiErr.StatusCode)
	}
}

// TestCreateSendsIdentityVerificationVerbatim the
// identity_verification block reaches the wire with exactly the requested
// keys, and only the public JWK -- never a private RSA parameter.
func TestCreateSendsIdentityVerificationVerbatim(t *testing.T) {
	var gotBody map[string]any
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"agent":{"id":"a"},"token":"t","identity":{}}}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "obx_key_x", "cli")
	_, err := c.Create(context.Background(), CreateAgentRequest{
		AgentName:   "dev",
		AgentType:   "developer",
		Icon:        "🧑‍💻",
		AivssConfig: aivss.DefaultDeveloperProfile(),
		IdentityVerification: &IdentityVerification{
			Method:     "keycloak_workload",
			Mode:       "generate",
			SourceType: "openbox",
			PublicJWK: map[string]string{
				"kty": "RSA",
				"n":   "modulus-b64url",
				"e":   "AQAB",
				"kid": "kid-1",
				"alg": "RS256",
				"use": "sig",
			},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	iv, ok := gotBody["identity_verification"].(map[string]any)
	if !ok {
		t.Fatalf("identity_verification missing or wrong shape in %+v", gotBody)
	}
	if iv["method"] != "keycloak_workload" || iv["mode"] != "generate" || iv["source_type"] != "openbox" {
		t.Errorf("identity_verification top-level fields = %+v", iv)
	}
	jwk, ok := iv["public_jwk"].(map[string]any)
	if !ok {
		t.Fatalf("public_jwk missing or wrong shape in %+v", iv)
	}
	for _, want := range []string{"kty", "n", "e", "kid", "alg", "use"} {
		if _, present := jwk[want]; !present {
			t.Errorf("public_jwk missing %q: %+v", want, jwk)
		}
	}
	for _, forbidden := range []string{"d", "p", "q", "dp", "dq", "qi"} {
		if _, present := jwk[forbidden]; present {
			t.Errorf("public_jwk must never carry the private parameter %q", forbidden)
		}
	}
}

// TestCreateParsesWorkloadIdentity a response shaped
// like agent-registration-identity.service.ts:471-484 parses into
// Registration.Identity, non-secret fields only.
func TestCreateParsesWorkloadIdentity(t *testing.T) {
	workloadID := uuid.NewString()
	credentialID := uuid.NewString()
	serviceAccountID := uuid.NewString()
	clientID := "openbox-agent-" + uuid.NewString()
	kid := uuid.NewString()

	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"agent":{"id":"a-1","agent_name":"dev"},"token":"obx_test_`+repeat("a", 48)+`",`+
			`"identity":{"method":"keycloak_workload","source_type":"openbox",`+
			`"workload_identity_id":"`+workloadID+`","credential_id":"`+credentialID+`",`+
			`"service_account_id":"`+serviceAccountID+`","client_id":"`+clientID+`","kid":"`+kid+`",`+
			`"token_endpoint":"https://identity.example.com/realms/openbox/protocol/openid-connect/token",`+
			`"audience":"example-core","private_key_available_from_openbox":false}}}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "obx_key_x", "cli")
	reg, err := c.Create(context.Background(), CreateAgentRequest{AgentName: "dev"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	want := WorkloadIdentityInfo{
		Method:                         "keycloak_workload",
		SourceType:                     "openbox",
		WorkloadIdentityID:             workloadID,
		CredentialID:                   credentialID,
		ServiceAccountID:               serviceAccountID,
		ClientID:                       clientID,
		Kid:                            kid,
		TokenEndpoint:                  "https://identity.example.com/realms/openbox/protocol/openid-connect/token",
		Audience:                       "example-core",
		PrivateKeyAvailableFromOpenBox: false,
	}
	if reg.Identity != want {
		t.Errorf("Registration.Identity = %+v, want %+v", reg.Identity, want)
	}
}

// TestCreateOmitsIdentityVerificationWhenNil pins the v1 request byte-
// identical while a caller leaves IdentityVerification unset.
func TestCreateOmitsIdentityVerificationWhenNil(t *testing.T) {
	var raw []byte
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"data":{"agent":{"id":"a"},"token":"t","identity":{}}}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "obx_key_x", "cli")
	if _, err := c.Create(context.Background(), CreateAgentRequest{AgentName: "dev", AgentType: "developer"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if strings.Contains(string(raw), "identity_verification") {
		t.Errorf("request body must omit identity_verification when nil, got %s", raw)
	}
}

// TestClassifyCreateConflict the create 409s carry no reason_code, so the
// classifier reads the message string. The ExternalIdP primary match is the
// source-mismatch string (agent-registration-identity.service.ts:198) a
// non-OpenBox org actually returns for source_type=openbox;
// "New identities must be created…" is the secondary match.
func TestClassifyCreateConflict(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want CreateConflict
	}{
		{
			name: "idp not initialized",
			err:  &APIError{StatusCode: 409, Body: `{"message":"The organization identity provider must be initialized before creating a workload-authenticated agent"}`},
			want: IdPNotInitialized,
		},
		{
			name: "external idp primary: source mismatch (:198)",
			err:  &APIError{StatusCode: 409, Body: `{"message":"The selected identity does not belong to the active identity provider"}`},
			want: ExternalIdP,
		},
		{
			name: "external idp secondary: generate on external provider",
			err:  &APIError{StatusCode: 409, Body: `{"message":"New identities must be created in the active external provider"}`},
			want: ExternalIdP,
		},
		{
			name: "idp changed mid-registration, retryable",
			err:  &APIError{StatusCode: 409, Body: `{"message":"The active identity provider changed during agent registration"}`},
			want: IdPChangedRetry,
		},
		{
			name: "unknown 409 falls through",
			err:  &APIError{StatusCode: 409, Body: `{"message":"The selected workload identity is not active, verified, and eligible"}`},
			want: Other409,
		},
		{
			name: "400 is not a create conflict",
			err:  &APIError{StatusCode: 400, Body: `{"message":"Agent with name \"dev\" already exists in this organization"}`},
			want: None,
		},
		{
			name: "non-APIError is not a create conflict",
			err:  errors.New("boom"),
			want: None,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ClassifyCreateConflict(tt.err); got != tt.want {
				t.Errorf("ClassifyCreateConflict(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestIsDuplicateNameConflict this race carries no code and no 409: the
// backend answers HTTP 400 for it (agent.service.ts:978-981), so it needs its
// own classifier rather than folding into ClassifyCreateConflict.
func TestIsDuplicateNameConflict(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "400 duplicate name, exact backend wording",
			err:  &APIError{StatusCode: 400, Body: `{"message":"Agent with name \"dev-x-a1b2c3\" already exists in this organization"}`},
			want: true,
		},
		{
			name: "400 duplicate name, case-insensitive match",
			err:  &APIError{StatusCode: 400, Body: `{"MESSAGE":"AGENT WITH NAME already EXISTS IN THIS ORGANIZATION"}`},
			want: true,
		},
		{
			name: "400 for an unrelated reason",
			err:  &APIError{StatusCode: 400, Body: `{"message":"AIVSS config is required"}`},
			want: false,
		},
		{
			name: "409 conflict is not this classifier's concern",
			err:  &APIError{StatusCode: 409, Body: `{"message":"Agent with name \"dev-x\" already exists in this organization"}`},
			want: false,
		},
		{
			name: "non-APIError",
			err:  errors.New("boom"),
			want: false,
		},
		{
			name: "nil",
			err:  nil,
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsDuplicateNameConflict(tt.err); got != tt.want {
				t.Errorf("IsDuplicateNameConflict(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestFindByName(t *testing.T) {
	cases := map[string]string{
		"bare array": `{"data":[{"id":"1","agent_name":"alpha"},{"id":"2","agent_name":"Beta"}]}`,
		"paged":      `{"data":{"items":[{"id":"1","agent_name":"alpha"},{"id":"2","agent_name":"Beta"}]}}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/agent/list" {
					t.Errorf("path = %s", r.URL.Path)
				}
				if r.URL.Query().Get("all") != "true" {
					t.Errorf("query = %q, want all=true", r.URL.RawQuery)
				}
				_, _ = io.WriteString(w, payload)
			}))
			defer srv.Close()
			c := New(srv.URL, "obx_key_x", "cli")

			got, err := c.FindByName(context.Background(), "beta")
			if err != nil {
				t.Fatalf("FindByName: %v", err)
			}
			if got == nil || got.ID != "2" {
				t.Fatalf("expected agent id 2, got %+v", got)
			}
			got, err = c.FindByName(context.Background(), "gamma")
			if err != nil || got != nil {
				t.Fatalf("expected (nil,nil), got (%+v,%v)", got, err)
			}
		})
	}
}

func repeat(s string, n int) string {
	out := make([]byte, 0, n*len(s))
	for i := 0; i < n; i++ {
		out = append(out, s...)
	}
	return string(out)
}

// TestFindByName_UnrecognizedShapeErrors an unreadable list shape must be an
// error, not an empty list.
func TestFindByName_UnrecognizedShapeErrors(t *testing.T) {
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"agents":[{"id":"1","agent_name":"alpha"}]}}`)
	}))
	defer srv.Close()

	got, err := New(srv.URL, "obx_key_x", "cli").FindByName(context.Background(), "alpha")
	if err == nil {
		t.Fatalf("expected an error on an unrecognized list shape, got (%+v, nil)", got)
	}
	if got != nil {
		t.Errorf("no agent should be returned alongside the error, got %+v", got)
	}
}

// TestFindByName_EmptyDataIsNotAnError an empty data field is a legitimate "no
// agents", not a parse failure.
func TestFindByName_EmptyDataIsNotAnError(t *testing.T) {
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	defer srv.Close()

	got, err := New(srv.URL, "obx_key_x", "cli").FindByName(context.Background(), "alpha")
	if err != nil || got != nil {
		t.Fatalf("expected (nil, nil) for an empty list, got (%+v, %v)", got, err)
	}
}

// issueCSRF answers the backend's CSRF bootstrap: the token in the
// x-csrf-token header and its pair in the __Host- cookie.
func issueCSRF(w http.ResponseWriter, token, cookie string) {
	w.Header().Set("x-csrf-token", token)
	http.SetCookie(w, &http.Cookie{Name: "__Host-openbox.x-csrf-token", Value: cookie, Path: "/", Secure: true, HttpOnly: true})
	w.Header().Set("Content-Type", "application/json")
	// The backend's envelope, as its TransformInterceptor writes it.
	_, _ = io.WriteString(w, `{"status":200,"data":{"token":"`+token+`"}}`)
}

// csrfBackend enforces what the backend's csrf-csrf middleware does: a bearer
// mutation without the bootstrapped token-and-cookie pair is a 403
// EBADCSRFTOKEN. rotate makes every bootstrap issue a new pair, and
// staleOnce invalidates the first pair after it was issued, the way a
// backend restart with a new secret would.
type csrfBackend struct {
	t          *testing.T
	bootstraps int
	creates    int
	listCSRF   bool
	staleOnce  bool
	issued     string
	sawAPIKey  bool
}

func (b *csrfBackend) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "" {
			b.sawAPIKey = true
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/auth/csrf":
			if r.Header.Get("Authorization") == "" || r.Header.Get("x-openbox-client") == "" {
				b.t.Errorf("CSRF bootstrap without the bearer and client headers: %v", r.Header)
			}
			b.bootstraps++
			b.issued = "t" + string(rune('0'+b.bootstraps))
			issueCSRF(w, b.issued, "c"+string(rune('0'+b.bootstraps)))
		case r.Method == http.MethodGet && r.URL.Path == "/agent/list":
			if r.Header.Get("x-csrf-token") != "" || r.Header.Get("Cookie") != "" {
				b.listCSRF = true
			}
			_, _ = io.WriteString(w, `{"data":[]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/agent/create":
			want := b.issued
			if b.staleOnce && b.bootstraps == 1 {
				want = "a pair the backend no longer accepts"
			}
			cookie, _ := r.Cookie("__Host-openbox.x-csrf-token")
			if r.Header.Get("Authorization") != "" && (r.Header.Get("x-csrf-token") != want || cookie == nil ||
				cookie.Value != "c"+strings.TrimPrefix(want, "t")) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"statusCode":403,"message":"invalid csrf token","code":"EBADCSRFTOKEN"}`)
				return
			}
			b.creates++
			_, _ = io.WriteString(w, `{"data":{"agent":{"id":"a"},"token":"t","identity":{"kid":"k"}}}`)
		default:
			b.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestBearerMutationsCarryTheCSRFPair(t *testing.T) {
	t.Run("one bootstrap, then the pair on every mutation", func(t *testing.T) {
		b := &csrfBackend{t: t}
		srv := memhttptest.NewServer(t, b.handler())
		c := New(srv.URL, "bearer-for-test", "openbox-cli")
		if _, err := c.FindByName(context.Background(), "x"); err != nil {
			t.Fatalf("FindByName: %v", err)
		}
		for i := 0; i < 2; i++ {
			if _, err := c.Create(context.Background(), CreateAgentRequest{}); err != nil {
				t.Fatalf("Create %d: %v", i, err)
			}
		}
		if b.bootstraps != 1 || b.creates != 2 {
			t.Fatalf("bootstraps=%d creates=%d, want one bootstrap for two creates", b.bootstraps, b.creates)
		}
		if b.listCSRF {
			t.Fatal("GET /agent/list carried the CSRF pair; only mutations need it")
		}
	})
	t.Run("a stale pair re-bootstraps once and retries once", func(t *testing.T) {
		b := &csrfBackend{t: t, staleOnce: true}
		srv := memhttptest.NewServer(t, b.handler())
		c := New(srv.URL, "bearer-for-test", "openbox-cli")
		if _, err := c.Create(context.Background(), CreateAgentRequest{}); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if b.bootstraps != 2 || b.creates != 1 {
			t.Fatalf("bootstraps=%d creates=%d, want a second bootstrap and one create", b.bootstraps, b.creates)
		}
	})
	t.Run("the organization key path never bootstraps", func(t *testing.T) {
		b := &csrfBackend{t: t}
		srv := memhttptest.NewServer(t, b.handler())
		c := New(srv.URL, "obx_key_"+repeat("f", 48), "openbox-cli")
		if _, err := c.Create(context.Background(), CreateAgentRequest{}); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if b.bootstraps != 0 || !b.sawAPIKey {
			t.Fatalf("bootstraps=%d sawAPIKey=%v, want the X-API-Key path untouched", b.bootstraps, b.sawAPIKey)
		}
	})
	t.Run("a backend that issues no pair is a sentence", func(t *testing.T) {
		srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{}`)
		}))
		_, err := New(srv.URL, "bearer-for-test", "openbox-cli").Create(context.Background(), CreateAgentRequest{})
		if err == nil || !strings.Contains(err.Error(), "did not issue a CSRF token") {
			t.Fatalf("err = %v, want the no-CSRF sentence", err)
		}
	})
}

func TestIsEnrolmentRefusal(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"403 on create", &APIError{StatusCode: 403, Body: "Access denied", URL: "https://api.example.test/agent/create"}, true},
		{"403 on list", &APIError{StatusCode: 403, Body: "Access denied", URL: "https://api.example.test/agent/list?all=true"}, true},
		{"wrapped 403", fmt.Errorf("register: %w", &APIError{StatusCode: 403, URL: "https://api.example.test/agent/create"}), true},
		{"401 on create", &APIError{StatusCode: 401, URL: "https://api.example.test/agent/create"}, false},
		{"403 elsewhere", &APIError{StatusCode: 403, URL: "https://api.example.test/agent/a-1/policies/current"}, false},
		{"403 asking for MFA", &APIError{StatusCode: 403, Body: assuranceBody, URL: "https://api.example.test/agent/list?all=true"}, false},
		{"not an APIError", errors.New("boom"), false},
		{"nil", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsEnrolmentRefusal(tt.err); got != tt.want {
				t.Fatalf("IsEnrolmentRefusal(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// assuranceBody is the backend's refusal when the login lacks the
// multi-factor level the organization's MFA policy requires.
const assuranceBody = `{"status":403,"message":"Additional authentication is required for this action","code":"authentication_assurance_required","requiredAssurance":"mfa","requiredAcr":"openbox-mfa","reason":"authentication_context_insufficient","policyVersion":1}`

// passkeyBody is the refusal of a policy that also guards sensitive actions:
// creating an agent needs a phishing-resistant factor, which only a passkey or
// security key gives.
const passkeyBody = `{"status":403,"code":"authentication_assurance_required","requiredAssurance":"phishing_resistant","requiredAcr":"openbox-phishing-resistant","requiredMethod":"webauthn","reason":"authentication_method_insufficient","policyVersion":1}`

// An MFA refusal is not a role refusal: the developer holds the role and
// needs a login with a second factor, at the level the backend names.
func TestAssuranceRequired(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want Assurance
		ok   bool
	}{
		{"names the level", &APIError{StatusCode: 403, Body: assuranceBody, URL: "https://api.example.test/agent/list"}, Assurance{ACR: "openbox-mfa"}, true},
		{"needs a passkey", &APIError{StatusCode: 403, Body: passkeyBody, URL: "https://api.example.test/agent/create"}, Assurance{ACR: "openbox-phishing-resistant", Passkey: true}, true},
		{"wrapped", fmt.Errorf("list: %w", &APIError{StatusCode: 403, Body: assuranceBody}), Assurance{ACR: "openbox-mfa"}, true},
		{"role refusal", &APIError{StatusCode: 403, Body: `{"status":403,"message":"Access denied"}`}, Assurance{}, false},
		{"not JSON", &APIError{StatusCode: 403, Body: "Access denied"}, Assurance{}, false},
		{"same code on a 401", &APIError{StatusCode: 401, Body: assuranceBody}, Assurance{}, false},
		{"not an APIError", errors.New("boom"), Assurance{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := AssuranceRequired(tt.err)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("AssuranceRequired = (%+v, %v), want (%+v, %v)", got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestTheBackendClientRefusesRedirects a redirected bearer request would carry
// the login's access token, and a 307 its body, to wherever it points.
func TestTheBackendClientRefusesRedirects(t *testing.T) {
	elsewhere := 0
	var srv *memhttptest.Server
	srv = memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/elsewhere":
			elsewhere++
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			http.Redirect(w, r, srv.URL+"/elsewhere", http.StatusTemporaryRedirect)
		}
	}))
	c := New(srv.URL, "bearer-for-test", "openbox-cli")
	if _, err := c.FindByName(context.Background(), "x"); err == nil {
		t.Fatal("FindByName followed a redirect")
	}
	if elsewhere != 0 {
		t.Fatalf("the redirect target was requested %d times", elsewhere)
	}
}

// TestTheCSRFTokenIsReadFromTheBodyWhenNoHeaderCarriesIt the backend sets the
// token as a response header and returns it as data.token in its envelope; a
// proxy that strips the header must not break the bootstrap.
func TestTheCSRFTokenIsReadFromTheBodyWhenNoHeaderCarriesIt(t *testing.T) {
	creates := 0
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/csrf":
			http.SetCookie(w, &http.Cookie{Name: "__Host-openbox.x-csrf-token", Value: "c1", Path: "/", Secure: true})
			_, _ = io.WriteString(w, `{"status":200,"data":{"token":"t-body"}}`)
		case "/agent/create":
			if r.Header.Get("x-csrf-token") != "t-body" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"code":"EBADCSRFTOKEN"}`)
				return
			}
			creates++
			_, _ = io.WriteString(w, `{"data":{"agent":{"id":"a"},"token":"t","identity":{"kid":"k"}}}`)
		}
	}))
	if _, err := New(srv.URL, "bearer-for-test", "openbox-cli").Create(context.Background(), CreateAgentRequest{}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if creates != 1 {
		t.Fatalf("creates = %d, want 1", creates)
	}
}

func TestRegistrationRefusesRedirectsWithCustomHTTPClient(t *testing.T) {
	for _, tc := range []struct{ path, credential string }{
		{"/auth/csrf", "test-bearer"},
		{"/agent/create", "obx_key_" + repeat("f", 48)},
	} {
		t.Run(tc.path, func(t *testing.T) {
			received := 0
			other := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received++
				w.WriteHeader(http.StatusForbidden)
			}))
			calls := 0
			srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != tc.path {
					t.Errorf("unexpected registration request %s %s", r.Method, r.URL.Path)
				}
				http.Redirect(w, r, other.URL+"/other", http.StatusPermanentRedirect)
			}))
			c := New(srv.URL, tc.credential, "openbox-cli")
			c.HTTP = srv.Client()
			if _, err := c.Create(context.Background(), CreateAgentRequest{AgentName: "dev"}); err == nil || calls != 1 || received != 0 {
				t.Fatalf("registration err=%v approved=%d alternate=%d", err, calls, received)
			}
		})
	}
}
