package devicelogin

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"golang.org/x/oauth2"
)

// recordedEvents is what a program driving the login receives instead of text.
type recordedEvents struct {
	mu     sync.Mutex
	names  []string
	fields []map[string]any
	seen   chan string
}

func newRecordedEvents() *recordedEvents { return &recordedEvents{seen: make(chan string, 16)} }

func (r *recordedEvents) sink(name string, fields map[string]any) {
	r.mu.Lock()
	r.names = append(r.names, name)
	r.fields = append(r.fields, fields)
	r.mu.Unlock()
	r.seen <- name
}

func (r *recordedEvents) field(name, key string) any {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, n := range r.names {
		if n == name {
			return r.fields[i][key]
		}
	}
	return nil
}

func pipeStdin(t *testing.T) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return r
}

// With an events sink the device login runs from a pipe: the code and the
// verification URL leave as events, and nothing is written as text.
func TestLoginWithEventsNeedsNoTerminal(t *testing.T) {
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{errorCode: "authorization_pending"}, {accessToken: fakeJWT(t, goodClaims()), refreshToken: "refresh-1"}}
	d := discover(t, f)
	ev := newRecordedEvents()
	var out bytes.Buffer
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, f.srv.Client())
	res, err := Login(ctx, Config{Discovery: d, Organization: "acme", HTTP: f.srv.Client(), Out: &out, Stdin: pipeStdin(t), Events: ev.sink})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if res.RefreshToken != "refresh-1" {
		t.Fatalf("result = %+v", res)
	}
	if len(ev.names) != 2 || ev.names[0] != "device_code" || ev.names[1] != "waiting" {
		t.Fatalf("events = %v, want [device_code waiting]", ev.names)
	}
	if ev.field("device_code", "user_code") != fakeUserCode || ev.field("device_code", "verification_uri") == "" {
		t.Errorf("device_code fields = %v", ev.fields[0])
	}
	if _, ok := ev.fields[0]["expires_in"]; !ok {
		t.Errorf("device_code lacks expires_in: %v", ev.fields[0])
	}
	// The complete URI embeds the code and skips the comparison that guards
	// against a phished link; a program must show the URI and the code apart.
	if _, ok := ev.fields[0]["verification_uri_complete"]; ok {
		t.Errorf("device_code carries verification_uri_complete: %v", ev.fields[0])
	}
	if out.Len() != 0 {
		t.Errorf("text written with an events sink: %q", out.String())
	}
}

// The browser step-up hands the authorize URL to the program and keeps its
// loopback callback.
func TestBrowserLoginWithEventsNeedsNoTerminal(t *testing.T) {
	memhttptest.RequireBind(t)
	f := newFakeIdP(t)
	f.tokenScript = []tokenAnswer{{accessToken: fakeJWT(t, goodClaims()), refreshToken: "refresh-mfa"}}
	d := discover(t, f)
	ev := newRecordedEvents()
	var out bytes.Buffer
	done := make(chan loginOutcome, 1)
	go func() {
		res, err := LoginInBrowser(context.Background(), Config{Discovery: d, Organization: "acme", HTTP: f.srv.Client(),
			Out: &out, Stdin: pipeStdin(t), Events: ev.sink}, StepUp{ACR: "openbox-mfa"})
		done <- loginOutcome{res, err}
	}()
	if name := <-ev.seen; name != "open_url" {
		t.Fatalf("first event = %q, want open_url", name)
	}
	raw, _ := ev.field("open_url", "url").(string)
	u, err := url.Parse(raw)
	if err != nil || u.Query().Get("state") == "" {
		t.Fatalf("open_url url = %q", raw)
	}
	q := u.Query()
	if status := returnFromBrowser(t, q.Get("redirect_uri"), url.Values{"code": {"code-1"}, "state": {q.Get("state")}}); status != http.StatusOK {
		t.Fatalf("callback = HTTP %d", status)
	}
	o := await(t, done)
	if o.err != nil || o.res.RefreshToken != "refresh-mfa" {
		t.Fatalf("outcome = %+v, %v", o.res, o.err)
	}
	if out.Len() != 0 {
		t.Errorf("text written with an events sink: %q", out.String())
	}
}
