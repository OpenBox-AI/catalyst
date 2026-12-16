package devicelogin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
)

// lockedBuffer is the terminal the login writes to while the test, standing
// in for the person, reads the URL off it.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// openedURL waits for the login to print the URL the person opens.
func openedURL(t *testing.T, out *lockedBuffer) *url.URL {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range strings.Split(out.String(), "\n") {
			if raw, ok := strings.CutPrefix(strings.TrimSpace(line), "Open: "); ok {
				u, err := url.Parse(raw)
				if err != nil {
					t.Fatalf("printed URL: %v", err)
				}
				return u
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no URL printed:\n%s", out.String())
	return nil
}

// returnFromBrowser is the identity provider sending the browser back to the
// redirect URI after the person logged in.
func returnFromBrowser(t *testing.T, redirect string, q url.Values) int {
	t.Helper()
	resp, err := http.Get(redirect + "?" + q.Encode())
	if err != nil {
		t.Fatalf("redirect: %v", err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

type loginOutcome struct {
	res *Result
	err error
}

func startBrowserLogin(t *testing.T, f *fakeIdP, s StepUp) (*lockedBuffer, <-chan loginOutcome) {
	t.Helper()
	memhttptest.RequireBind(t)
	asTerminal(t)
	d := discover(t, f)
	out := &lockedBuffer{}
	done := make(chan loginOutcome, 1)
	go func() {
		res, err := LoginInBrowser(context.Background(), Config{Discovery: d, Organization: "acme", HTTP: f.srv.Client(), Out: out}, s)
		done <- loginOutcome{res, err}
	}()
	return out, done
}

func await(t *testing.T, done <-chan loginOutcome) loginOutcome {
	t.Helper()
	select {
	case o := <-done:
		return o
	case <-time.After(10 * time.Second):
		t.Fatal("the login did not finish")
		return loginOutcome{}
	}
}

// The step-up asks for the level the backend named, sends the browser back to
// this machine's loopback, and redeems the code with the PKCE verifier whose
// S256 challenge it sent: a code intercepted on the way back is useless
// without it.
func TestBrowserLoginAsksForTheLevelWithPKCE(t *testing.T) {
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{accessToken: fakeJWT(t, goodClaims()), refreshToken: "refresh-mfa"}}
	out, done := startBrowserLogin(t, f, StepUp{ACR: "openbox-mfa", LoginHint: "dev@example.test"})

	u := openedURL(t, out)
	q := u.Query()
	if got := u.Scheme + "://" + u.Host + u.Path; got != f.srv.URL+"/realms/openbox/protocol/openid-connect/auth" {
		t.Fatalf("login URL = %s, want the provider's authorization endpoint", got)
	}
	for key, want := range map[string]string{
		"response_type":         "code",
		"client_id":             "openbox-cli",
		"scope":                 "openid offline_access organization:acme",
		"acr_values":            "openbox-mfa",
		"code_challenge_method": "S256",
		"login_hint":            "dev@example.test",
	} {
		if got := q.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.Port() == "" || redirect.Path != "/callback" {
		t.Fatalf("redirect_uri = %q, want http://127.0.0.1:<port>/callback", q.Get("redirect_uri"))
	}
	if q.Get("state") == "" {
		t.Fatal("no state sent")
	}

	if status := returnFromBrowser(t, q.Get("redirect_uri"), url.Values{"code": {"code-1"}, "state": {q.Get("state")}}); status != http.StatusOK {
		t.Fatalf("callback = HTTP %d, want 200", status)
	}
	o := await(t, done)
	if o.err != nil {
		t.Fatalf("LoginInBrowser: %v", o.err)
	}
	if o.res.RefreshToken != "refresh-mfa" || o.res.Email != "dev@example.test" {
		t.Fatalf("result = %+v", o.res)
	}
	form := f.tokenForms[0]
	if form.Get("grant_type") != "authorization_code" || form.Get("code") != "code-1" || form.Get("redirect_uri") != q.Get("redirect_uri") {
		t.Fatalf("token form = %v", form)
	}
	sum := sha256.Sum256([]byte(form.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") {
		t.Fatal("the code was redeemed without the verifier behind the challenge")
	}
}

// Only the redirect carrying this login's state is taken: anything else that
// finds the port is refused and the login keeps waiting.
func TestBrowserLoginRefusesAForeignCallback(t *testing.T) {
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{accessToken: fakeJWT(t, goodClaims()), refreshToken: "refresh-mfa"}}
	out, done := startBrowserLogin(t, f, StepUp{ACR: "openbox-mfa"})
	q := openedURL(t, out).Query()

	if status := returnFromBrowser(t, q.Get("redirect_uri"), url.Values{"code": {"planted"}, "state": {"guessed"}}); status != http.StatusBadRequest {
		t.Fatalf("foreign callback = HTTP %d, want 400", status)
	}
	if status := returnFromBrowser(t, q.Get("redirect_uri"), url.Values{"code": {"code-1"}, "state": {q.Get("state")}}); status != http.StatusOK {
		t.Fatalf("real callback = HTTP %d, want 200", status)
	}
	if o := await(t, done); o.err != nil {
		t.Fatalf("LoginInBrowser: %v", o.err)
	}
	if len(f.tokenForms) != 1 || f.tokenForms[0].Get("code") != "code-1" {
		t.Fatalf("token requests = %v, want only the real code redeemed", f.tokenForms)
	}
}

func TestBrowserLoginDeclinedIsAClearError(t *testing.T) {
	f := newFakeIdP(t)
	out, done := startBrowserLogin(t, f, StepUp{ACR: "openbox-mfa"})
	q := openedURL(t, out).Query()
	returnFromBrowser(t, q.Get("redirect_uri"), url.Values{"error": {"access_denied"}, "state": {q.Get("state")}})
	if o := await(t, done); !errors.Is(o.err, errLoginDeclined) {
		t.Fatalf("err = %v, want the declined sentence", o.err)
	}
	if len(f.tokenForms) != 0 {
		t.Fatal("a declined login reached the token endpoint")
	}
}

func TestBrowserLoginTimesOut(t *testing.T) {
	f := newFakeIdP(t)
	out, done := startBrowserLogin(t, f, StepUp{ACR: "openbox-mfa", Timeout: 50 * time.Millisecond})
	if o := await(t, done); !errors.Is(o.err, errLoginTimedOut) {
		t.Fatalf("err = %v, want the timed-out sentence", o.err)
	}
	if !strings.Contains(out.String(), "press Ctrl-C") {
		t.Errorf("the wait does not say how to give up on a browser error page:\n%s", out.String())
	}
}

func TestBrowserLoginRefusesWithoutATerminalOrAnAuthorizationEndpoint(t *testing.T) {
	f := newFakeIdP(t)
	d := discover(t, f)
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if _, err := LoginInBrowser(context.Background(), Config{Discovery: d, Organization: "acme", HTTP: f.srv.Client(), Stdin: stdin}, StepUp{ACR: "openbox-mfa"}); !errors.Is(err, prompt.ErrNotATerminal) {
		t.Fatalf("err = %v, want the terminal refusal", err)
	}

	asTerminal(t)
	noAuth := *d
	noAuth.AuthURL = ""
	if _, err := LoginInBrowser(context.Background(), Config{Discovery: &noAuth, Organization: "acme", HTTP: f.srv.Client()}, StepUp{ACR: "openbox-mfa"}); err == nil || !strings.Contains(err.Error(), "authorization_endpoint") {
		t.Fatalf("err = %v, want one naming the missing authorization_endpoint", err)
	}
}
