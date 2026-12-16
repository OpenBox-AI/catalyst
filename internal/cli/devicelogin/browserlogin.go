package devicelogin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"golang.org/x/oauth2"
)

// defaultStepUpTimeout bounds the wait for the person to finish in the
// browser, like the device code's own 300 s.
const defaultStepUpTimeout = 300 * time.Second

// StepUp is what a browser login is for.
type StepUp struct {
	// ACR is the authentication level the backend named.
	ACR string
	// LoginHint pre-fills the account the stored login belongs to, so the
	// person is not invited to log in as someone else.
	LoginHint string
	// Timeout bounds the wait; zero means defaultStepUpTimeout.
	Timeout time.Duration
}

// LoginInBrowser is the login a multi-factor step-up needs, at the
// authentication level s.ACR names: the authorization code grant with PKCE
// (RFC 7636) and a loopback redirect (RFC 8252 §7.3). The device grant cannot
// carry a level -- the identity provider runs its device verification at the
// lowest one whatever acr_values or client default asks for -- so a policy
// that demands a second factor is unreachable through it.
//
// The browser must run on this machine, because it is sent back to
// 127.0.0.1. Like Login, it prints the URL and never opens a browser, and it
// refuses without a terminal, because a person has to open the URL.
func LoginInBrowser(ctx context.Context, c Config, s StepUp) (res *Result, err error) {
	if err := c.needsTerminal(); err != nil {
		return nil, err
	}
	if c.Discovery == nil {
		return nil, errors.New("devicelogin: no identity provider discovered")
	}
	if c.Discovery.AuthURL == "" {
		return nil, fmt.Errorf("the identity provider at %s advertises no browser login (authorization_endpoint), which a multi-factor login needs", c.Discovery.Issuer)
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
	defer func() { traceLogin("browser_login", err, reason, claims) }()

	// The browser is sent back here: 127.0.0.1 only, on a port the system
	// picks, for this one login.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		reason = "listen"
		return nil, fmt.Errorf("could not start the login: listen on 127.0.0.1: %w", err)
	}
	cfg := oauthConfig(c.Discovery, c.Organization)
	cfg.Endpoint.AuthURL = c.Discovery.AuthURL
	cfg.RedirectURL = fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)
	state, err := randomState()
	if err != nil {
		ln.Close()
		reason = "state"
		return nil, err
	}
	verifier := oauth2.GenerateVerifier()

	codes := make(chan callbackResult, 1)
	srv := &http.Server{Handler: callbackHandler(state, codes), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	// Shutdown, not Close: the browser's tab is still waiting for the
	// sentence the handler writes, and Close would cut it off.
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	timeout := s.Timeout
	if timeout <= 0 {
		timeout = defaultStepUpTimeout
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}
	if s.ACR != "" {
		opts = append(opts, oauth2.SetAuthURLParam("acr_values", s.ACR))
	}
	if s.LoginHint != "" {
		opts = append(opts, oauth2.SetAuthURLParam("login_hint", s.LoginHint))
	}
	if c.Events != nil {
		c.Events("open_url", map[string]any{"url": cfg.AuthCodeURL(state, opts...), "expires_in": int(timeout.Seconds())})
	} else {
		fmt.Fprintf(out, "Log in to OpenBox in a browser on this machine, and complete the second factor.\n")
		fmt.Fprintf(out, "  Open: %s\n", cfg.AuthCodeURL(state, opts...))
		fmt.Fprintf(out, "Waiting for the login to complete (expires in %d minutes)…\n", minutesUntil(now().Add(timeout), now()))
		// The provider shows its own error page, and never comes back here, when
		// it refuses the login outright; without this the person waits it out.
		fmt.Fprintf(out, "If the browser shows an error instead of sending you back here, press Ctrl-C.\n")
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var got callbackResult
	select {
	case got = <-codes:
	case <-waitCtx.Done():
		reason = "timeout"
		return nil, errLoginTimedOut
	}
	switch {
	case got.errorCode == "access_denied":
		reason = "declined"
		return nil, errLoginDeclined
	case got.errorCode != "":
		reason = "authorize_error"
		return nil, fmt.Errorf("the login failed: the identity provider answered %s", got.errorCode)
	}

	tok, err := cfg.Exchange(withHTTPClient(ctx, noRedirects(c.HTTP)), got.code, oauth2.VerifierOption(verifier))
	if err != nil {
		reason = "token"
		return nil, fmt.Errorf("the login failed: %w", err)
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

// callbackResult is what the browser brought back: a code, or the
// provider's error.
type callbackResult struct {
	code, errorCode string
}

// callbackHandler takes the first redirect that carries this login's state
// and refuses every other request, so a page that guesses the port cannot
// end the login or plant a code of its own. The page it answers with names
// no code and no token.
func callbackHandler(state string, codes chan<- callbackResult) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/callback" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "not an OpenBox login", http.StatusBadRequest)
			return
		}
		res := callbackResult{code: q.Get("code"), errorCode: q.Get("error")}
		if res.code == "" && res.errorCode == "" {
			http.Error(w, "the login returned no code", http.StatusBadRequest)
			return
		}
		select {
		case codes <- res:
		default:
			http.Error(w, "this login has already finished", http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if res.errorCode != "" {
			fmt.Fprintln(w, "OpenBox: the login did not complete. You can close this tab.")
			return
		}
		fmt.Fprintln(w, "OpenBox: you are logged in. You can close this tab and return to the terminal.")
	})
}

func randomState() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("could not start the login: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
