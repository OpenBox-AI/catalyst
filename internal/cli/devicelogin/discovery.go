package devicelogin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
)

// maxDiscoveryBytes bounds every discovery read, like the workload bootstrap
// does: a document larger than this is cut and then fails to parse.
const maxDiscoveryBytes = 64 << 10

// maxErrorSnippet bounds how much of an error body reaches a message.
const maxErrorSnippet = 200

// Discovery is what a login needs to know about the deployment's identity
// provider. The backend names the issuer and the client; the issuer's own
// OIDC discovery document names the endpoints.
type Discovery struct {
	Issuer        string
	ClientID      string
	DeviceAuthURL string
	TokenURL      string
	// AuthURL is the discovery document's authorization_endpoint, for the
	// browser login a multi-factor step-up needs; empty when the provider
	// advertises none.
	AuthURL string
	// RevocationURL is the discovery document's revocation_endpoint; empty
	// when the provider advertises none.
	RevocationURL string
}

// Discover asks the backend at backendURL which identity provider and client a
// CLI login uses (GET /auth/cli-login), then reads that issuer's OIDC
// discovery document. It refuses a backend or issuer that is not https (a
// loopback host excepted), an issuer outside the backend's deployment, and a
// discovery document that names a different issuer, before any login starts.
func Discover(ctx context.Context, hc *http.Client, backendURL string) (*Discovery, error) {
	hc = noRedirects(hc)
	backendU, err := requireSecure("backend URL", backendURL)
	if err != nil {
		return nil, err
	}
	// The backend wraps every response in its {"status","data"} envelope.
	var env backend.Envelope[struct {
		Issuer   string `json:"issuer"`
		ClientID string `json:"client_id"`
	}]
	if err := getJSON(ctx, hc, strings.TrimRight(backendURL, "/")+"/auth/cli-login", &env); err != nil {
		return nil, err
	}
	login := env.Data
	if strings.TrimSpace(login.Issuer) == "" || strings.TrimSpace(login.ClientID) == "" {
		return nil, fmt.Errorf("the backend at %s did not name an identity provider for CLI logins; is it an OpenBox backend recent enough for `openbox auth`?", backendURL)
	}
	issuer, err := requireSecure("identity provider", login.Issuer)
	if err != nil {
		return nil, err
	}
	if issuer.RawQuery != "" || issuer.ForceQuery {
		return nil, fmt.Errorf("the identity provider issuer cannot contain a query")
	}
	if !SameDeployment(backendU.Hostname(), issuer.Hostname()) {
		return nil, fmt.Errorf("the backend at %s names an identity provider at %s, which is not part of the same deployment; refusing to log in",
			backendU.Host, issuer.Host)
	}

	var doc struct {
		Issuer             string `json:"issuer"`
		DeviceAuthEndpoint string `json:"device_authorization_endpoint"`
		TokenEndpoint      string `json:"token_endpoint"`
		RevocationEndpoint string `json:"revocation_endpoint"`
		AuthEndpoint       string `json:"authorization_endpoint"`
	}
	if err := getJSON(ctx, hc, strings.TrimRight(login.Issuer, "/")+"/.well-known/openid-configuration", &doc); err != nil {
		return nil, err
	}
	if doc.Issuer != login.Issuer {
		return nil, fmt.Errorf("identity provider mismatch: the backend names issuer %s but its discovery document says %s", login.Issuer, doc.Issuer)
	}
	if doc.DeviceAuthEndpoint == "" || doc.TokenEndpoint == "" {
		return nil, fmt.Errorf("the identity provider at %s advertises no device login (device_authorization_endpoint and token_endpoint are required)", login.Issuer)
	}
	// The backend and issuer may be separate services. Only the issuer's
	// origin may receive a refresh token, including during revocation.
	for _, ep := range []struct{ key, url string }{
		{"device_authorization_endpoint", doc.DeviceAuthEndpoint},
		{"token_endpoint", doc.TokenEndpoint},
		{"revocation_endpoint", doc.RevocationEndpoint},
		{"authorization_endpoint", doc.AuthEndpoint},
	} {
		if ep.url == "" {
			continue
		}
		u, err := requireSecure(ep.key, ep.url)
		if err != nil {
			return nil, err
		}
		if (ep.key == "token_endpoint" || ep.key == "revocation_endpoint") && !sameOrigin(issuer, u) {
			return nil, fmt.Errorf("the identity provider's %s must use the issuer origin", ep.key)
		}
		if !SameDeployment(issuer.Hostname(), u.Hostname()) {
			return nil, fmt.Errorf("the identity provider at %s names its %s at %s, which is not part of the same deployment; refusing to log in",
				issuer.Host, ep.key, u.Host)
		}
	}
	return &Discovery{
		Issuer:        login.Issuer,
		ClientID:      login.ClientID,
		DeviceAuthURL: doc.DeviceAuthEndpoint,
		TokenURL:      doc.TokenEndpoint,
		RevocationURL: doc.RevocationEndpoint,
		AuthURL:       doc.AuthEndpoint,
	}, nil
}

// getJSON GETs url and decodes a bounded JSON body into v. A non-2xx answer
// is an error naming the URL and status, with at most a short snippet of the
// body.
func getJSON(ctx context.Context, hc *http.Client, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBytes))
	if err != nil {
		return fmt.Errorf("GET %s: read body: %w", url, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("GET %s: HTTP %d: %s", url, resp.StatusCode, snippet(body))
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("GET %s: not a JSON document: %w", url, err)
	}
	return nil
}

func snippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > maxErrorSnippet {
		s = s[:maxErrorSnippet] + "…"
	}
	return s
}
