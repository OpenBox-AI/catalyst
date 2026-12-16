// Package devicelogin logs a developer in to OpenBox with the OAuth 2.0 device
// authorization grant (RFC 8628), as the public openbox-cli client of the
// deployment's identity provider, and later trades the resulting offline
// refresh token for short-lived access tokens.
//
// It writes nothing to disk and traces no token, code or URL that carries
// one: the caller decides where the refresh token is kept. It never opens a
// browser; it prints the code and the URL and waits.
package devicelogin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"golang.org/x/oauth2"
)

// ErrLoginExpired is a stored login the identity provider no longer accepts:
// its offline session idled out or was revoked.
var ErrLoginExpired = errors.New("the stored OpenBox login has expired or was ended (a role change or a sign-out in OpenBox ends it); run `openbox auth` to log in again")

// requireTerminal is the terminal check, a variable only so the package's own
// tests can stand in for a developer at a terminal.
var requireTerminal = prompt.RequireTerminal

// Config is one interactive login.
type Config struct {
	Discovery *Discovery
	// Organization is the organization alias; it becomes the scope
	// organization:<alias>.
	Organization string
	HTTP         *http.Client
	// Out is where the code and the URL are shown.
	Out io.Writer
	// Stdin is checked for a terminal only; nothing is read from it.
	Stdin *os.File
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Events, when set, receives the login's prompts as named events instead
	// of text on Out, for a program that shows them to the person itself. A
	// login with Events needs no terminal: the program is the one the person
	// reads. Fields never carry a token.
	Events func(name string, fields map[string]any)
}

// needsTerminal is the terminal check, skipped when a program shows the
// login to the person through Events.
func (c Config) needsTerminal() error {
	if c.Events != nil {
		return nil
	}
	return requireTerminal(c.Stdin)
}

// Result is a completed login or refresh.
type Result struct {
	// AccessToken lives in memory only; never persist or trace it.
	AccessToken string
	// RefreshToken is the offline token; the caller stores it, never traces it.
	RefreshToken string
	Expiry       time.Time
	// Subject is the token's sub.
	Subject string
	// Email is the email or preferred_username claim, for messages.
	Email string
}

// oauthConfig is the openbox-cli client as x/oauth2 sees it. AuthStyleInParams
// is load-bearing: the default auto-detection sends every pending poll twice
// (Basic auth, then form), and Keycloak answers the second inside one interval
// with slow_down, so the interval would climb toward the code's lifespan.
func oauthConfig(d *Discovery, organization string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: d.ClientID,
		Scopes:   []string{"openid", "offline_access", "organization:" + organization},
		Endpoint: oauth2.Endpoint{
			DeviceAuthURL: d.DeviceAuthURL,
			TokenURL:      d.TokenURL,
			AuthStyle:     oauth2.AuthStyleInParams,
		},
	}
}

// Login runs the device grant end to end: it shows the person a code and a
// URL, polls until they approve, sanity-checks the token's claims, and
// returns the tokens in memory. It refuses without a terminal, because a
// person has to read the code.
func Login(ctx context.Context, c Config) (res *Result, err error) {
	if err := c.needsTerminal(); err != nil {
		return nil, err
	}
	if c.Discovery == nil {
		return nil, errors.New("devicelogin: no identity provider discovered")
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	out := c.Out
	if out == nil {
		out = io.Discard
	}
	reason := "ok"
	var claims *tokenClaims
	defer func() { traceLogin("login", err, reason, claims) }()

	ctx = withHTTPClient(ctx, noRedirects(c.HTTP))
	cfg := oauthConfig(c.Discovery, c.Organization)
	// PKCE on the device grant too: the realm enforces it on openbox-cli for
	// the browser step-up, and Keycloak then refuses a device request
	// without a challenge.
	verifier := oauth2.GenerateVerifier()
	resp, err := cfg.DeviceAuth(ctx, oauth2.S256ChallengeOption(verifier))
	if err != nil {
		reason = "device_auth"
		return nil, fmt.Errorf("could not start the login: %w", err)
	}

	// Never verification_uri_complete, in either form: it embeds the code and
	// skips the step where the person compares the code they were shown with
	// the one asked for, which is the check against a phished link (RFC 8628
	// §5.4).
	if c.Events != nil {
		c.Events("device_code", map[string]any{
			"verification_uri": resp.VerificationURI,
			"user_code":        resp.UserCode,
			"expires_in":       secondsUntil(resp.Expiry, now()),
		})
		c.Events("waiting", map[string]any{})
	} else {
		fmt.Fprintf(out, "Log in to OpenBox as a developer.\n")
		fmt.Fprintf(out, "  Open: %s\n", resp.VerificationURI)
		fmt.Fprintf(out, "  Code: %s\n", resp.UserCode)
		fmt.Fprintf(out, "Waiting for the login to complete (expires in %d minutes)…\n", minutesUntil(resp.Expiry, now()))
	}

	tok, err := awaitToken(ctx, cfg, resp, verifier)
	if err != nil {
		reason = pollReason(err)
		return nil, err
	}
	if claims, err = checkClaims(tok.AccessToken, c.Organization, c.Discovery.ClientID, now()); err != nil {
		reason = "claims"
		return nil, err
	}
	if tok.RefreshToken == "" {
		reason = "no_refresh_token"
		return nil, errors.New("the identity provider issued no refresh token; ask an OpenBox admin to re-run the realm bootstrap")
	}
	return &Result{AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, Expiry: tok.Expiry, Subject: claims.sub, Email: claims.email}, nil
}

// defaultDeviceCodeLifetime bounds the wait when the provider names no
// expiry; the realm's own device-code lifespan is 300 s. A variable so a test
// can shorten it.
var defaultDeviceCodeLifetime = 300 * time.Second

var (
	errLoginTimedOut = errors.New("the login timed out; run the command again")
	errLoginDeclined = errors.New("the login was declined in the browser")
)

// awaitToken polls the token endpoint until the person approves, declines, or
// the code expires, and turns each ending into a sentence. Expiry usually
// surfaces as the context deadline rather than expired_token, so both read
// the same.
func awaitToken(ctx context.Context, cfg *oauth2.Config, resp *oauth2.DeviceAuthResponse, verifier string) (*oauth2.Token, error) {
	deadline := resp.Expiry
	if deadline.IsZero() {
		// expires_in is required by RFC 8628, but a provider that omits it
		// must not leave the poll running forever.
		deadline = time.Now().Add(defaultDeviceCodeLifetime)
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	tok, err := cfg.DeviceAccessToken(ctx, resp, oauth2.VerifierOption(verifier))
	if err == nil {
		return tok, nil
	}
	var re *oauth2.RetrieveError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return nil, errLoginTimedOut
	case errors.As(err, &re) && re.ErrorCode == "expired_token":
		return nil, errLoginTimedOut
	case errors.As(err, &re) && re.ErrorCode == "access_denied":
		return nil, errLoginDeclined
	default:
		return nil, fmt.Errorf("the login failed: %w", err)
	}
}

// Refresh trades a stored refresh token for a fresh access token, with no
// browser and no terminal. Keycloak rotates the refresh token and accepts no
// reuse, so once the exchange answers, the input is spent: the returned
// RefreshToken is the one to store (the input when none was issued), and it
// comes back even when the new access token then fails the claim check -- the
// Result is non-nil alongside that error, with no AccessToken. A refresh
// token the provider refuses is ErrLoginExpired.
func Refresh(ctx context.Context, hc *http.Client, d *Discovery, organization, refreshToken string) (res *Result, err error) {
	reason := "ok"
	var claims *tokenClaims
	defer func() { traceLogin("refresh", err, reason, claims) }()

	if d == nil {
		reason = "no_discovery"
		return nil, errors.New("devicelogin: no identity provider discovered")
	}
	ctx = withHTTPClient(ctx, noRedirects(hc))
	tok, err := oauthConfig(d, organization).TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
			reason = "invalid_grant"
			return nil, ErrLoginExpired
		}
		reason = "token"
		return nil, fmt.Errorf("could not refresh the stored OpenBox login: %w", err)
	}
	next := tok.RefreshToken
	if next == "" {
		next = refreshToken
	}
	if claims, err = checkClaims(tok.AccessToken, organization, d.ClientID, time.Now()); err != nil {
		reason = "claims"
		return &Result{RefreshToken: next}, err
	}
	return &Result{AccessToken: tok.AccessToken, RefreshToken: next, Expiry: tok.Expiry, Subject: claims.sub, Email: claims.email}, nil
}

// SessionID is a refresh token's sid: the identity-provider session it
// belongs to. Read without verification, for one decision only -- whether two
// logins share a session, since revoking one then ends the other too. "" for
// anything that is not a JWT carrying a string sid.
func SessionID(refreshToken string) string {
	mc := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(refreshToken, mc); err != nil {
		return ""
	}
	sid, _ := mc["sid"].(string)
	return sid
}

// Revoke ends a refresh token's session at the identity provider (RFC 7009).
// The caller may ignore its error: an unrevoked login still expires on its own.
func Revoke(ctx context.Context, hc *http.Client, d *Discovery, refreshToken string) error {
	if d == nil || d.RevocationURL == "" {
		return errors.New("the identity provider advertises no revocation endpoint")
	}
	hc = noRedirects(hc)
	form := url.Values{
		"token":           {refreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {d.ClientID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.RevocationURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("revoke the login: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("revoke the login: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorSnippet+1))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("revoke the login: POST %s: HTTP %d: %s", d.RevocationURL, resp.StatusCode, snippet(body))
	}
	trace.Emit(trace.Record{Stage: trace.StageAuth, Outcome: "revoke_ok"})
	return nil
}

func withHTTPClient(ctx context.Context, hc *http.Client) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, hc)
}

// secondsUntil is the wait a program shows: the provider's expiry, or the
// lifetime awaitToken falls back to when it named none.
func secondsUntil(expiry, now time.Time) int {
	if expiry.IsZero() {
		return int(defaultDeviceCodeLifetime.Seconds())
	}
	return int(math.Max(0, expiry.Sub(now).Seconds()))
}

func minutesUntil(expiry, now time.Time) int {
	if expiry.IsZero() {
		return 0
	}
	return int(math.Ceil(expiry.Sub(now).Minutes()))
}

func pollReason(err error) string {
	switch {
	case errors.Is(err, errLoginTimedOut):
		return "timed_out"
	case errors.Is(err, errLoginDeclined):
		return "declined"
	default:
		return "token"
	}
}

// traceLogin is the package's one trace point. It carries a fixed reason
// class and the token's azp and exp, never a token, the device code, the user
// code or a URL that embeds one.
func traceLogin(step string, err error, reason string, c *tokenClaims) {
	outcome := step + "_ok"
	if err != nil {
		outcome = step + "_failed"
	}
	detail := map[string]any{"reason": reason}
	if c != nil {
		detail["azp"] = c.azp
		if !c.exp.IsZero() {
			detail["exp"] = c.exp.Unix()
		}
	}
	trace.Emit(trace.Record{Stage: trace.StageAuth, Outcome: outcome, Detail: detail})
}
