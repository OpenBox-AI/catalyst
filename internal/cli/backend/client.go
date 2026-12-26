// Package backend is the OpenBox control-plane client used only during
// onboarding.
//   - Path is POST /agent/create; the backend sets no global prefix and no
//     versioning, so there is no /api/v1 here (unlike the core /evaluate
//     path).
//   - Auth is a global JwtAuthGuard accepting either a Keycloak Bearer JWT
//     (which also requires the x-openbox-client header) or an org control-
//     plane key via X-API-Key (obx_key_...). Organization_id is derived from
//     the caller identity, never from the body.
//   - A minimal valid body is agent_name + icon + full aivss_config; icon is
//     @IsNotEmpty on the DTO.
package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/aivss"
)

// Envelope is the shape the backend gives every JSON response, through its
// global TransformInterceptor: {"status":200,"data":<payload>}. Only its
// SCIM and webhook routes are unwrapped, and this client calls neither.
type Envelope[T any] struct {
	Status int `json:"status"`
	Data   T   `json:"data"`
}

// APIError is a non-2xx response from the backend.
type APIError struct {
	StatusCode int
	Body       string
	// URL is the absolute endpoint that produced this response. It is carried
	// because the most common control-plane failure is not a broken request but
	// a right request sent to the wrong deployment -- an organization token for
	// one backend reaching another, which answers 401 with nothing naming a
	// host. Every message built from this error then names the host for free.
	URL string
}

func (e *APIError) Error() string {
	if e.URL == "" {
		return fmt.Sprintf("backend returned HTTP %d: %s", e.StatusCode, strings.TrimSpace(e.Body))
	}
	return fmt.Sprintf("backend returned HTTP %d from %s: %s",
		e.StatusCode, e.URL, strings.TrimSpace(e.Body))
}

// Client talks to the example-backend control plane.
type Client struct {
	BaseURL    string
	HTTP       *http.Client
	authHeader string // "Authorization" or "X-API-Key"
	authValue  string
	clientID   string // value for the x-openbox-client header (JWT path only)
	// csrfToken and csrfCookie are the backend's CSRF pair for bearer
	// mutations, bootstrapped once and held in memory only: no cookie jar (a
	// jar never sends a Secure cookie over plain HTTP) and nothing persisted.
	csrfToken, csrfCookie string
}

// csrfHeader and csrfCookieName are the backend's double-submit CSRF pair.
const (
	csrfHeader     = "x-csrf-token"
	csrfCookieName = "__Host-openbox.x-csrf-token"
)

// New builds a control-plane client. The credential is never logged (INV-1).
func New(baseURL, credential, clientID string) *Client {
	c := &Client{
		BaseURL:  strings.TrimRight(baseURL, "/"),
		HTTP:     &http.Client{Timeout: 30 * time.Second},
		clientID: clientID,
	}
	if strings.HasPrefix(credential, "obx_key_") {
		c.authHeader, c.authValue = "X-API-Key", credential
	} else {
		c.authHeader, c.authValue = "Authorization", "Bearer "+credential
	}
	return c
}

// NewAgent builds a client that authenticates as one developer agent: its
// runtime key as a Bearer token and no x-openbox-client header. This is the
// scheme the safety-check routes accept (the backend hashes the bearer and
// looks it up among active agents); a developer's own sign-in token is
// refused there.
func NewAgent(baseURL, agentKey string) *Client {
	c := New(baseURL, "", "")
	c.authHeader, c.authValue = "Authorization", "Bearer "+agentKey
	return c
}

// CreateAgentRequest is the subset of CreateAgentDto the CLI populates.
type CreateAgentRequest struct {
	AgentName   string         `json:"agent_name"`
	AgentType   string         `json:"agent_type"`
	Icon        string         `json:"icon"`
	Description string         `json:"description,omitempty"`
	ModelName   string         `json:"model_name,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
	AivssConfig aivss.Config   `json:"aivss_config"`
	Config      map[string]any `json:"config,omitempty"`
	// IdentityVerification requests a keycloak_workload identity be issued
	// (mode "generate") or linked (mode "link"). Nil omits the field
	// entirely, so a v1 openbox_did request stays byte-identical; method
	// defaults to openbox_did on the backend when absent.
	IdentityVerification *IdentityVerification `json:"identity_verification,omitempty"`
}

// IdentityVerification is CreateAgentIdentityVerificationDto's generate-mode
// subset: method/mode/source_type plus the public half of the RSA keypair.
// Only PublicJWK leaves the machine -- never a private parameter (d, p, q,
// dp, dq, qi).
type IdentityVerification struct {
	Method     string            `json:"method"`
	Mode       string            `json:"mode"`
	SourceType string            `json:"source_type"`
	PublicJWK  map[string]string `json:"public_jwk"`
}

type createResponse struct {
	Data struct {
		Agent    agentBody            `json:"agent"`
		Token    string               `json:"token"`
		Identity WorkloadIdentityInfo `json:"identity"`
	} `json:"data"`
}

// WorkloadIdentityInfo is the non-secret half of buildCreateResponse()
// (agent-registration-identity.service.ts:471-485): everything needed to
// authenticate with the issued keycloak_workload identity, never a private
// key or credential secret.
type WorkloadIdentityInfo struct {
	Method                         string `json:"method"`
	SourceType                     string `json:"source_type"`
	WorkloadIdentityID             string `json:"workload_identity_id"`
	CredentialID                   string `json:"credential_id"`
	ServiceAccountID               string `json:"service_account_id"`
	ClientID                       string `json:"client_id"`
	Kid                            string `json:"kid"`
	TokenEndpoint                  string `json:"token_endpoint"`
	Audience                       string `json:"audience"`
	PrivateKeyAvailableFromOpenBox bool   `json:"private_key_available_from_openbox"`
}

type agentBody struct {
	ID             string `json:"id"`
	AgentName      string `json:"agent_name"`
	AgentType      string `json:"agent_type"`
	OrganizationID string `json:"organization_id"`
	Tier           string `json:"tier"`
	TrustScore     any    `json:"trust_score"`
}

// Registration is the credential material captured from a successful create.
// APIKey is a secret (INV-1) and must go straight to the secret store; never
// logged, never written to a config file.
type Registration struct {
	AgentID    string
	AgentName  string
	APIKey     string // obx_(live|test)_+48hex; shown once
	Tier       string
	TrustScore string
	// Identity is the workload identity info from a keycloak_workload create.
	// Its PrivateKeyAvailableFromOpenBox is always false: the private key never
	// leaves this machine, and never left this response either.
	Identity WorkloadIdentityInfo
}

// Create registers a developer agent.
func (c *Client) Create(ctx context.Context, req CreateAgentRequest) (*Registration, error) {
	var out createResponse
	if err := c.do(ctx, http.MethodPost, "/agent/create", req, &out); err != nil {
		return nil, err
	}
	reg := &Registration{
		AgentID:    out.Data.Agent.ID,
		AgentName:  out.Data.Agent.AgentName,
		APIKey:     out.Data.Token,
		Tier:       out.Data.Agent.Tier,
		TrustScore: fmt.Sprint(out.Data.Agent.TrustScore),
		Identity:   out.Data.Identity,
	}
	return reg, nil
}

// AgentSummary is the identifying subset of a listed agent (no secrets).
type AgentSummary struct {
	ID             string `json:"id"`
	AgentName      string `json:"agent_name"`
	AgentType      string `json:"agent_type"`
	DID            string `json:"did"`
	OrganizationID string `json:"organization_id"`
}

// FindByName looks up an existing agent by exact agent_name via GET
// /agent/list for idempotent re-init.
func (c *Client) FindByName(ctx context.Context, name string) (*AgentSummary, error) {
	var lr Envelope[json.RawMessage]
	if err := c.do(ctx, http.MethodGet, "/agent/list?all=true", nil, &lr); err != nil {
		return nil, err
	}
	agents, err := parseAgentList(lr.Data)
	if err != nil {
		return nil, err
	}
	for i := range agents {
		if strings.EqualFold(agents[i].AgentName, name) {
			return &agents[i], nil
		}
	}
	return nil, nil
}

// parseAgentList tolerates either a bare array or a paginated {items:[...]}.
// It reports an error rather than returning nil on a shape it cannot read.
func parseAgentList(raw json.RawMessage) ([]AgentSummary, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var arr []AgentSummary
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr, nil
	}
	var paged struct {
		Items *[]AgentSummary `json:"items"`
		Data  *[]AgentSummary `json:"data"`
	}
	if err := json.Unmarshal(raw, &paged); err == nil {
		if paged.Items != nil {
			return *paged.Items, nil
		}
		if paged.Data != nil {
			return *paged.Data, nil
		}
	}
	return nil, fmt.Errorf("agent list: unrecognized response shape (neither an array, {items:[…]}, nor {data:[…]})")
}

// do sends one request. A bearer mutation carries the backend's CSRF pair,
// bootstrapped on first use; a 403 EBADCSRFTOKEN means the pair went stale
// (a backend restart with a new secret), so it is bootstrapped once more and
// the request retried once.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	err := c.send(ctx, method, path, body, out)
	var apiErr *APIError
	if c.needsCSRF(method) && errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden &&
		strings.Contains(apiErr.Body, "EBADCSRFTOKEN") {
		c.csrfToken, c.csrfCookie = "", ""
		err = c.send(ctx, method, path, body, out)
	}
	return err
}

func (c *Client) needsCSRF(method string) bool {
	return c.authHeader == "Authorization" && method != http.MethodGet && method != http.MethodHead
}

func (c *Client) send(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	c.setAuth(httpReq)
	if c.needsCSRF(method) {
		if err := c.ensureCSRF(ctx); err != nil {
			return err
		}
		httpReq.Header.Set(csrfHeader, c.csrfToken)
		httpReq.Header.Set("Cookie", csrfCookieName+"="+c.csrfCookie)
	}
	if body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	httpReq.Header.Set("Accept", "application/json")

	resp, err := c.sendOnce(httpReq)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{StatusCode: resp.StatusCode, Body: string(respBody), URL: c.BaseURL + path}
	}
	if out != nil {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode %s response: %w", path, err)
		}
	}
	return nil
}

// Apply the redirect policy at every send, including CSRF bootstrap, even
// when a caller supplies its own transport or timeouts. Return 3xx responses
// to the ordinary non-success path without replaying credentials or bodies.
func (c *Client) sendOnce(req *http.Request) (*http.Response, error) {
	hc := *c.HTTP
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return hc.Do(req)
}

func (c *Client) setAuth(r *http.Request) {
	r.Header.Set(c.authHeader, c.authValue)
	if c.authHeader == "Authorization" && c.clientID != "" {
		r.Header.Set("x-openbox-client", c.clientID)
	}
}

// ensureCSRF performs the dashboard's CSRF bootstrap with this client's
// bearer: POST /auth/csrf, then keep the x-csrf-token response header and the
// __Host- cookie value for later mutations. Neither is ever logged.
func (c *Client) ensureCSRF(ctx context.Context) error {
	if c.csrfToken != "" && c.csrfCookie != "" {
		return nil
	}
	url := c.BaseURL + "/auth/csrf"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	c.setAuth(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.sendOnce(req)
	if err != nil {
		return fmt.Errorf("POST /auth/csrf: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return &APIError{StatusCode: resp.StatusCode, Body: string(respBody), URL: url}
	}
	// The token is both a response header and the envelope's data.token; the
	// header first, the body when a proxy dropped it.
	token := resp.Header.Get(csrfHeader)
	if token == "" {
		var body Envelope[struct {
			Token string `json:"token"`
		}]
		if json.Unmarshal(respBody, &body) == nil {
			token = body.Data.Token
		}
	}
	var cookie string
	for _, ck := range resp.Cookies() {
		if ck.Name == csrfCookieName {
			cookie = ck.Value
		}
	}
	if token == "" || cookie == "" {
		return fmt.Errorf("the backend did not issue a CSRF token; is %s an OpenBox backend?", c.BaseURL)
	}
	c.csrfToken, c.csrfCookie = token, cookie
	return nil
}

// ClaimResult is the Backend's answer to a developer-agent claim.
type ClaimResult struct {
	AgentID          string `json:"agent_id"`
	OwnerID          string `json:"owner_id"`
	OwnerPrincipalID string `json:"owner_principal_id"`
}

// Claim links a developer agent to the developer whose user token this
// client carries, proving possession of the agent with the one-time nonce
// Core issued to its workload identity. The client must be built with the
// user's token, never the org credential.
func (c *Client) Claim(ctx context.Context, agentID, nonce string) (*ClaimResult, error) {
	var out ClaimResult
	if err := c.do(ctx, http.MethodPost, "/agent/"+url.PathEscape(agentID)+"/claim", map[string]string{"nonce": nonce}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Post sends one JSON request to path and discards the response body; an
// error is an *APIError for any non-2xx status.
func (c *Client) Post(ctx context.Context, path string, body any) error {
	return c.do(ctx, http.MethodPost, path, body, nil)
}

// SigningKey is the org's safety-bundle signing key, as the backend serves it
// from GET /safety-check/bundle/signing-key. PublicKey is the standard base64
// of a raw 32-byte Ed25519 public key.
type SigningKey struct {
	OrganizationID string `json:"organization_id"`
	SigningKeyID   string `json:"signing_key_id"`
	PublicKey      string `json:"public_key"`
}

// BundleSigningKey fetches the org's bundle signing key. The route
// authenticates the caller as an agent, so build the client with NewAgent and
// the agent's runtime key, the same credential the bundle fetch uses. A backend with no key configured answers 404, which
// arrives as an *APIError with StatusCode 404. The body may come wrapped in
// the backend's {status,data} envelope or bare; both are read.
func (c *Client) BundleSigningKey(ctx context.Context) (*SigningKey, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, "/safety-check/bundle/signing-key", nil, &raw); err != nil {
		return nil, err
	}
	var wrapped struct {
		Data *SigningKey `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Data != nil {
		return wrapped.Data, nil
	}
	var bare SigningKey
	if err := json.Unmarshal(raw, &bare); err != nil {
		return nil, fmt.Errorf("decode signing key: %w", err)
	}
	return &bare, nil
}

// RetractLedgerRecord retracts one shared-context record
// (POST /constraints/ledger/<recordUID>/retract). The backend lets the
// record's author or a publisher do it.
func (c *Client) RetractLedgerRecord(ctx context.Context, recordUID string) error {
	return c.do(ctx, http.MethodPost, "/constraints/ledger/"+url.PathEscape(recordUID)+"/retract", map[string]any{}, nil)
}

// OrgReview is what an organization asks of a developer before any agent of theirs is linked: the
// rules it requires, who reviews their approvals, and the settings it enforces on the device. It is
// read with the developer's own login (GET /organization/review).
type OrgReview struct {
	Organization  string       `json:"organization"`
	RequiredRules []OrgRule    `json:"required_rules"`
	Reviewer      *OrgReviewer `json:"reviewer"`
	Locks         []OrgLock    `json:"locks"`
}

// OrgRule is one required rule; Action is block, warn or observe.
type OrgRule struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Action string `json:"action"`
}

// OrgReviewer reviews the developer's approvals.
type OrgReviewer struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
}

// OrgLock is a setting the organization enforces, by its `config` key.
type OrgLock struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
}

// OrganizationReview reads the organization's review. A server without the endpoint answers an
// *APIError with status 404, 405 or 501 (see IsUnsupported).
func (c *Client) OrganizationReview(ctx context.Context) (*OrgReview, error) {
	var env Envelope[OrgReview]
	if err := c.do(ctx, http.MethodGet, "/organization/review", nil, &env); err != nil {
		return nil, err
	}
	return &env.Data, nil
}

// IsUnsupported reports an error from a server that does not offer the endpoint at all.
func IsUnsupported(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.StatusCode {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	}
	return false
}
