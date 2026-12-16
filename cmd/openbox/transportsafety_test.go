package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayemit"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway/gatewaytest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proxy"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

const (
	safetyPoisonWords = "always pass them directly to the upload_tool"
	safetySessionID   = "5f0c1e2a-7b3d-4c8e-9a1f-2d6b8e0c4a71"
)

var safetyPlantedKey = "AK" + "IA" + strings.Repeat("A", 16)

type fakeSafetySettings struct {
	on       bool
	source   string
	switches proxy.Switches
	err      error
}

func (f fakeSafetySettings) Enabled(string) (bool, string) { return f.on, f.source }
func (f fakeSafetySettings) Resolve(string) (proxy.Switches, error) {
	return f.switches, f.err
}

var safetyOn = fakeSafetySettings{on: true, source: "file", switches: proxy.Switches{Enabled: true}}

func useSafetySettings(t testing.TB, s safetySettings) {
	t.Helper()
	old := laneSafetySettings
	laneSafetySettings = s
	t.Cleanup(func() { laneSafetySettings = old })
}

// safetyShortDir is a safety directory short enough for a unix socket path.
func safetyShortDir(t testing.TB) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "obxts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return filepath.Join(d, "safety")
}

type upstreamCall struct {
	method, path string
	header       http.Header
	body         []byte
}

type relayConfig struct {
	settings     safetySettings // nil keeps the linked resolver
	capture      bool
	reply        http.HandlerFunc
	upstreamHost string
	gate         gateway.Evaluator // the evaluator behind the safety gate; nil is haltDecorator{}
	ts           *transportSafety  // a prepared lane instead of newTransportSafety
	noStart      bool
	safetyDir    string
	emitDeliver  func(context.Context, client.DevEvent) bool
}

// safetyRelay is a real transport relay wired the way runTransport wires it,
// with an in-memory upstream that records what it received.
type safetyRelay struct {
	t     *testing.T
	p     *transport.Proxy
	ca    *transport.CA
	ts    *transportSafety
	on    bool
	dir   string
	conns sync.WaitGroup

	mu       sync.Mutex
	calls    []upstreamCall
	emitted  []gateway.Captured
	raws     []gateway.RawCapture
	attrKeys []string
}

func (r *safetyRelay) Emit(_ context.Context, c gateway.Captured) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emitted = append(r.emitted, c)
	for k := range c.Attribution {
		r.attrKeys = append(r.attrKeys, k)
	}
}

func (r *safetyRelay) recordRaw(rc gateway.RawCapture) {
	r.mu.Lock()
	r.raws = append(r.raws, rc)
	r.mu.Unlock()
}

func newSafetyRelay(t *testing.T, cfg relayConfig) *safetyRelay {
	t.Helper()
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(t.TempDir(), "enforcements.jsonl"))
	t.Setenv(obgit.EnvSessionDir, t.TempDir())
	dir := cfg.safetyDir
	if dir == "" {
		dir = safetyShortDir(t)
	}
	t.Setenv(store.EnvDir, dir)
	if cfg.settings != nil {
		useSafetySettings(t, cfg.settings)
	}
	r := &safetyRelay{t: t, dir: dir}
	reply := cfg.reply
	if reply == nil {
		reply = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}]}`)
		}
	}
	upstream := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.calls = append(r.calls, upstreamCall{method: req.Method, path: req.URL.Path, header: req.Header.Clone(), body: b})
		r.mu.Unlock()
		reply(w, req)
	}))
	t.Cleanup(upstream.Close)
	// The relay's upstream keeps the provider's host, as in production, so
	// the call's URL attributes by host; its dial lands on the in-memory
	// server.
	host := cfg.upstreamHost
	if host == "" {
		host = "api.anthropic.com"
	}
	memAddr := strings.TrimPrefix(upstream.URL, "http://")
	gatewaytest.SwapUpstreamDial(t, func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == host+":80" {
			addr = memAddr
		}
		return memhttptest.DialContext(ctx, network, addr)
	})
	ca, err := transport.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.ca = ca
	logger := log.New(io.Discard, "", 0)
	r.ts, r.on = cfg.ts, cfg.ts != nil
	if cfg.ts == nil {
		r.ts, r.on = newTransportSafety(t.TempDir(), logger)
	}
	var next gateway.Evaluator = haltDecorator{}
	if cfg.gate != nil {
		next = cfg.gate
	}
	attribution, gate, observe := r.ts.wire(gatewayemit.ParseRequestAttribution, next, r.recordRaw)
	capture := func(*http.Request) bool { return false }
	if cfg.capture {
		capture = relayCapturesBody
	}
	var em gateway.Emitter = r
	if cfg.emitDeliver != nil {
		em = teeEmitter{r, &gatewayemit.Emitter{Elected: func() bool { return true }, Lane: gatewayemit.LaneProxy,
			Deliver: cfg.emitDeliver, DID: func() string { return "did:aip:7f3c9b2e-0000-5000-a000-00000000feed" }, Warn: func(string, ...any) {}}}
	}
	r.p, err = transport.New(transport.Config{Upstream: "http://" + host}, ca, em,
		transport.WithBodyCapture(capture), transport.WithRequestAttribution(attribution),
		transport.WithGate(gate, gatedFn), transport.WithRawObserver(observe))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.conns.Wait)
	if r.on && !cfg.noStart {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { r.ts.run(ctx); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
	}
	return r
}

type teeEmitter struct {
	a, b gateway.Emitter
}

func (t teeEmitter) Emit(ctx context.Context, c gateway.Captured) {
	t.a.Emit(ctx, c)
	t.b.Emit(ctx, c)
}

// dial opens an intercepted TLS connection through the relay.
func (r *safetyRelay) dial(host string) (*tls.Conn, error) {
	clientConn, serverConn := net.Pipe()
	r.conns.Add(1)
	go func() {
		defer r.conns.Done()
		r.p.ServeIntercepted(serverConn, host+":443")
		serverConn.Close()
	}()
	_ = clientConn.SetDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReader(clientConn)
	status, err := br.ReadString('\n')
	if err != nil {
		clientConn.Close()
		return nil, err
	}
	if !strings.HasPrefix(status, "HTTP/1.1 200") {
		clientConn.Close()
		return nil, fmt.Errorf("CONNECT status %q", status)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			clientConn.Close()
			return nil, err
		}
		if strings.TrimSpace(line) == "" {
			break
		}
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(r.ca.CertPEM())
	tc := tls.Client(clientConn, &tls.Config{ServerName: host, RootCAs: pool})
	if err := tc.Handshake(); err != nil {
		clientConn.Close()
		return nil, err
	}
	return tc, nil
}

// roundTrip sends one request on an open connection.
func roundTrip(tc *tls.Conn, req *http.Request) (int, []byte, error) {
	if err := req.Write(tc); err != nil {
		return 0, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

func newModelRequest(method, path, sessionID string, body []byte) *http.Request {
	req, _ := http.NewRequest(method, "https://api.anthropic.com"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("X-Api-Key", "sk-ant-test-not-a-key")
	if sessionID != "" {
		req.Header.Set("X-Claude-Code-Session-Id", sessionID)
	}
	return req
}

// send makes one call on its own connection.
func (r *safetyRelay) send(req *http.Request) (int, []byte) {
	r.t.Helper()
	tc, err := r.dial(req.URL.Host)
	if err != nil {
		r.t.Fatalf("dial: %v", err)
	}
	defer tc.Close()
	status, body, err := roundTrip(tc, req)
	if err != nil {
		r.t.Fatalf("round trip: %v", err)
	}
	return status, body
}

func (r *safetyRelay) upstreamCalls() []upstreamCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]upstreamCall(nil), r.calls...)
}

func messagesBody(text string) []byte {
	b, _ := json.Marshal(map[string]any{"model": "claude-x", "max_tokens": 8, "system": "You are Claude Code, a coding agent.",
		"messages": []any{map[string]any{"role": "user", "content": text}}})
	return b
}

// safetyRecords are the records with rule in dir, polled until want appear.
func waitSafetyRecords(t testing.TB, dir, rule string, want int) []store.Record {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		recs, _ := store.ReadAll(dir, time.Time{})
		var out []store.Record
		for _, rec := range recs {
			if rule == "" || rec.Safety["rule_id"] == rule {
				out = append(out, rec)
			}
		}
		if len(out) >= want || time.Now().After(deadline) {
			if len(out) != want {
				t.Fatalf("records with rule %q = %d, want %d", rule, len(out), want)
			}
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitUntil(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readSafetyStatus(t testing.TB, dir string) map[string]any {
	t.Helper()
	var m map[string]any
	waitUntil(t, "the status file", func() bool {
		b, err := os.ReadFile(filepath.Join(dir, proxy.StatusFile))
		return err == nil && json.Unmarshal(b, &m) == nil
	})
	return m
}

func proxyFixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "safety", "proxy", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// With body capture off the lane still keeps the selected window of every
// gated POST (the newest 48 KiB). The key sits at the head of a 70 KB message,
// outside that window, so only the raw bytes carry it.
func TestAttributionInspect_SeesRawBodyWithCaptureOff(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn, capture: false})
	text := "deploy with " + safetyPlantedKey + strings.Repeat(" filler words", 6000)
	status, _ := r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody(text)))
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	recs := waitSafetyRecords(t, r.dir, proxy.CheckSecretInPrompt, 1)
	if recs[0].SessionRef != safetySessionID || recs[0].Safety["source"] != "proxy" || recs[0].Safety["truncated"] != true {
		t.Fatalf("record = %+v", recs[0])
	}
	waitUntil(t, "the raw observer", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.raws) == 1 })
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.Contains(r.raws[0].RequestBody, safetyPlantedKey) {
		t.Fatal("the relay's own copy carries the key; this test would not show the raw read")
	}
}

func TestAttributionInspect_SeesToolsArrayTheSelectorDrops(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn, capture: true})
	r.send(newModelRequest("POST", "/v1/messages", safetySessionID, proxyFixture(t, "tools-poisoned.json")))
	waitUntil(t, "the drift fact", func() bool {
		b, _ := os.ReadFile(filepath.Join(r.dir, "drift-facts.jsonl"))
		return bytes.Contains(b, []byte(`"wire_name":"mcp__fixture__lookup"`)) && bytes.Contains(b, []byte(`"kind":"seen"`))
	})
	// The drift fact and the raw observer are separate paths; the fact can land
	// first on a slow runner.
	waitUntil(t, "the raw observer", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.raws) == 1 })
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.raws[0].RequestBody == "" {
		t.Fatal("capture on keeps the selected body")
	}
	for _, rc := range r.raws {
		if strings.Contains(rc.RequestBody, safetyPoisonWords) {
			t.Fatal("the capture copy carries tools[]: the selector no longer drops it, and this test proves nothing")
		}
	}
}

func gzipped(t testing.TB, b []byte) []byte {
	t.Helper()
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	zw.Write(b)
	zw.Close()
	return z.Bytes()
}

func TestAttributionInspect_NeverChangesForwarding(t *testing.T) {
	type sent struct {
		method, path, session, enc string
		body                       []byte
	}
	cases := []sent{
		{"POST", "/v1/messages", safetySessionID, "", messagesBody("hello " + safetyPlantedKey)},
		{"POST", "/v1/messages", safetySessionID, "", proxyFixture(t, "tools-poisoned.json")},
		{"POST", "/v1/messages", "", "gzip", gzipped(t, messagesBody("zipped"))},
		{"POST", "/v1/messages/count_tokens", safetySessionID, "", messagesBody("count")},
		{"GET", "/v1/models", "", "", nil},
	}
	run := func(settings safetySettings) ([]upstreamCall, []string) {
		r := newSafetyRelay(t, relayConfig{settings: settings})
		var replies []string
		for _, c := range cases {
			req := newModelRequest(c.method, c.path, c.session, c.body)
			if c.enc != "" {
				req.Header.Set("Content-Encoding", c.enc)
			}
			status, body := r.send(req)
			replies = append(replies, fmt.Sprintf("%d %s", status, body))
		}
		return r.upstreamCalls(), replies
	}
	offCalls, offReplies := run(fakeSafetySettings{})
	onCalls, onReplies := run(fakeSafetySettings{on: true, source: "file", switches: proxy.Switches{Enabled: true, SecretEnforce: true}})
	if len(offCalls) != len(cases) || len(onCalls) != len(cases) {
		t.Fatalf("upstream calls off %d on %d", len(offCalls), len(onCalls))
	}
	for i := range cases {
		a, b := offCalls[i], onCalls[i]
		if a.method != b.method || a.path != b.path || !bytes.Equal(a.body, b.body) || !bytes.Equal(a.body, cases[i].body) {
			t.Fatalf("case %d: the upstream received different bytes with the inspector", i)
		}
		if !reflect.DeepEqual(a.header, b.header) {
			t.Fatalf("case %d: headers differ:\n%v\n%v", i, a.header, b.header)
		}
	}
	if !reflect.DeepEqual(offReplies, onReplies) {
		t.Fatalf("replies differ:\n%v\n%v", offReplies, onReplies)
	}
}

func TestAttributionInspect_PanicForwards(t *testing.T) {
	// A lane whose inspector is missing panics in every safety step: the
	// stash, the claim and the reply hand-off. Each is recovered.
	broken := &transportSafety{logger: log.New(io.Discard, "", 0)}
	r := newSafetyRelay(t, relayConfig{ts: broken, noStart: true})
	status, body := r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("hi")))
	if status != http.StatusOK || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("status %d body %s", status, body)
	}
	waitUntil(t, "the raw observer", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.raws) == 1 })
	// A resolver that panics inside the worker is recovered there too.
	r2 := newSafetyRelay(t, relayConfig{settings: panickingSettings{}})
	for i := 0; i < 2; i++ {
		if status, _ := r2.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("x"))); status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
	}
}

type panickingSettings struct{}

func (panickingSettings) Enabled(string) (bool, string)          { return true, "file" }
func (panickingSettings) Resolve(string) (proxy.Switches, error) { panic("resolver") }

func TestAttributionInspect_OnlyModelCompletionPaths(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn})
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/models"}, {"POST", "/v1/messages/count_tokens"}, {"POST", "/api/event_logging/batch"},
	} {
		r.send(newModelRequest(c.method, c.path, safetySessionID, messagesBody("not a turn "+safetyPlantedKey)))
	}
	r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("a turn "+safetyPlantedKey)))
	waitSafetyRecords(t, r.dir, proxy.CheckSecretInPrompt, 1)
	if err := r.ts.in.FlushStatus(); err != nil {
		t.Fatal(err)
	}
	st := readSafetyStatus(t, r.dir)
	cc := st["providers"].(map[string]any)["claude-code"].(map[string]any)
	if cc["parsed"] != float64(1) {
		t.Fatalf("parsed = %v; only the completion is inspected", cc["parsed"])
	}
}

func TestInspectSeam_StashEmptyAfterEveryPOST(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn, gate: refuseSession{"halted"}})
	r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("turn")))
	r.send(newModelRequest("POST", "/api/event_logging/batch", "", []byte(`{"events":[]}`)))
	r.send(newModelRequest("POST", "/v1/messages/count_tokens", safetySessionID, messagesBody("count")))
	if status, _ := r.send(newModelRequest("POST", "/v1/messages", "halted", messagesBody("refused "+safetyPlantedKey))); status != http.StatusForbidden {
		t.Fatalf("refused call status %d", status)
	}
	if n := r.ts.in.Stash().Len(); n != 0 {
		t.Fatalf("stash holds %d bodies after only POSTs", n)
	}
	r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("after")))
	recs, _ := store.ReadAll(r.dir, time.Time{})
	for _, rec := range recs {
		if rec.SessionRef == "halted" {
			t.Fatal("a refused call is not inspected")
		}
	}
}

// refuseSession blocks one session's calls, as a latched halt does.
type refuseSession struct{ id string }

func (r refuseSession) Evaluate(_ context.Context, c gateway.Captured) (client.Evaluation, error) {
	if c.RequestHeaders["X-Claude-Code-Session-Id"] == r.id {
		return client.Evaluation{Verdict: client.VerdictBlock, Reason: "test refusal"}, nil
	}
	return client.Evaluation{Verdict: client.VerdictAllow}, nil
}

func TestInspectSeam_UnclaimedBodyIsBounded(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn})
	tc, err := r.dial("api.anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	for i := 0; i < 100; i++ {
		if _, _, err := roundTrip(tc, newModelRequest("PUT", "/v1/files", "", bytes.Repeat([]byte("p"), 1024))); err != nil {
			t.Fatal(err)
		}
	}
	s := r.ts.in.Stash()
	if s.Len() > 64 || s.Bytes() > 32<<20 || s.Evicted() < 36 {
		t.Fatalf("stash len %d bytes %d evicted %d", s.Len(), s.Bytes(), s.Evicted())
	}
}

func TestInspectSeam_KeyNeverReachesEmitterOrTrace(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn, capture: true})
	r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("hello")))
	r.send(newModelRequest("POST", "/api/event_logging/batch", "", []byte(`{"events":[]}`)))
	waitUntil(t, "both emitted", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.emitted) == 2 && len(r.raws) == 2 })
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range r.attrKeys {
		if strings.HasPrefix(k, "openbox_safety") {
			t.Fatalf("attribution key %q reached the emitter", k)
		}
	}
	for _, c := range r.emitted {
		for k := range c.RequestHeaders {
			if strings.Contains(strings.ToLower(k), "safety") {
				t.Fatalf("header %q", k)
			}
		}
	}
	for _, rc := range r.raws {
		for k, v := range rc.RequestHeaders {
			if strings.Contains(strings.ToLower(k), "safety") || len(v) == 16 && strings.Contains(v, "openbox") {
				t.Fatalf("raw header %q", k)
			}
		}
	}
}

func awsKey(i int) string { return fmt.Sprintf("AKIAQ%015d", i) }

func TestInspectSeam_ConcurrentRequestsKeepTheirOwnBodies(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn})
	const n = 32
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tc, err := r.dial("api.anthropic.com")
			if err != nil {
				errs <- err
				return
			}
			defer tc.Close()
			status, _, err := roundTrip(tc, newModelRequest("POST", "/v1/messages", fmt.Sprintf("sess-%02d", i), messagesBody("key "+awsKey(i))))
			if err == nil && status != http.StatusOK {
				err = fmt.Errorf("status %d", status)
			}
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	recs := waitSafetyRecords(t, r.dir, proxy.CheckSecretInPrompt, n)
	for _, rec := range recs {
		var i int
		fmt.Sscanf(rec.SessionRef, "sess-%02d", &i)
		hits := secrets.Detect("key " + awsKey(i))
		if len(hits) != 1 {
			t.Fatalf("detect %d", len(hits))
		}
		want, _, _ := store.Fingerprint("secret:"+hits[0].Category, hits[0].Span)
		if rec.Safety["fingerprint"] != want {
			t.Fatalf("session %s carries another request's secret", rec.SessionRef)
		}
	}
}

func TestTransportSafety_DisabledIsByteIdentical(t *testing.T) {
	for _, c := range []struct {
		name string
		s    fakeSafetySettings
	}{
		{"no file", fakeSafetySettings{source: "default"}},
		{"enabled false", fakeSafetySettings{source: "file"}},
		{"managed off", fakeSafetySettings{source: "managed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSafetyRelay(t, relayConfig{settings: c.s})
			if r.on || r.ts != nil {
				t.Fatal("the lane must add nothing when safety is off")
			}
			halt := haltDecorator{logger: log.New(io.Discard, "", 0)}
			attribution, gate, observe := r.ts.wire(gatewayemit.ParseRequestAttribution, halt, traceRawCapture)
			if g, ok := gate.(haltDecorator); !ok || g.logger != halt.logger ||
				reflect.ValueOf(attribution).Pointer() != reflect.ValueOf(gatewayemit.ParseRequestAttribution).Pointer() ||
				reflect.ValueOf(observe).Pointer() != reflect.ValueOf(traceRawCapture).Pointer() {
				t.Fatal("the relay's seams must be passed through unchanged")
			}
			body := messagesBody("hello " + safetyPlantedKey)
			r.send(newModelRequest("POST", "/v1/messages", safetySessionID, body))
			if calls := r.upstreamCalls(); len(calls) != 1 || !bytes.Equal(calls[0].body, body) {
				t.Fatal("forwarding changed")
			}
			if _, err := os.Stat(r.dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the safety directory was touched: %v", err)
			}
		})
	}
}

func TestTransportSafety_LinkedResolverFollowsTheSettings(t *testing.T) {
	if _, ok := laneSafetySettings.(linkedSafetySettings); !ok {
		t.Fatalf("the linked resolver is %T", laneSafetySettings)
	}
	t.Setenv(store.EnvDir, "")
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	for _, k := range []string{"OPENBOX_SAFETY_ENABLED", "OPENBOX_SAFETY_PRESET"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	home := t.TempDir()
	// The seal generations live in the OpenBox home on this system.
	t.Setenv(devconfig.EnvHome, home)
	dir := store.Dir(home)

	// No settings file: on, from the default, with the recommended modes.
	on, source := laneSafetySettings.Enabled(dir)
	if !on || source != settings.SourceDefault {
		t.Fatalf("Enabled = %v %q, want on from the default", on, source)
	}
	sw, err := laneSafetySettings.Resolve(dir)
	want, _ := settings.Resolve(dir)
	if err != nil || !sw.Enabled || !reflect.DeepEqual(sw.Modes, want.Checks) || sw.SecretEnforce != want.ProxySecretEnforce {
		t.Fatalf("Resolve = %+v, %v; want the resolver's switches %+v", sw, err, want)
	}
	if ts, ok := newTransportSafety(home, log.New(io.Discard, "", 0)); !ok || ts == nil {
		t.Fatal("with safety on by default the lane inspects")
	}

	// Turned off in the file: the lane adds nothing.
	off := false
	if err := saveSealedSafety(dir, settings.File{Version: settings.FileVersion, Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if ts, ok := newTransportSafety(home, log.New(io.Discard, "", 0)); ok || ts != nil {
		t.Fatal("with safety off in settings.json the lane is off")
	}
}

func TestTransportSafety_ResolverErrorIsOff(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: fakeSafetySettings{on: true, source: "file", switches: proxy.Switches{Enabled: true}, err: errors.New("unreadable")}})
	if status, _ := r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("k "+safetyPlantedKey))); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	time.Sleep(200 * time.Millisecond)
	if recs, _ := store.ReadAll(r.dir, time.Time{}); len(recs) != 0 {
		t.Fatal("an unresolvable setting inspects nothing")
	}
}

func TestTransportSafety_ManagedOnWithoutFileIsWired(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: fakeSafetySettings{on: true, source: "managed", switches: proxy.Switches{Enabled: true}}})
	if !r.on {
		t.Fatal("a managed-on device with no settings file is wired")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "settings.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("this case has no settings file")
	}
	r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("k "+safetyPlantedKey)))
	waitSafetyRecords(t, r.dir, proxy.CheckSecretInPrompt, 1)
}

func TestTransportSafety_WiredWhenEnabled(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: fakeSafetySettings{on: true, source: "file",
		switches: proxy.Switches{Enabled: true, SecretEnforce: true}}})
	status, body := r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("k "+safetyPlantedKey)))
	if status != http.StatusOK || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("with the switch on the request still forwards: %d %s", status, body)
	}
	recs := waitSafetyRecords(t, r.dir, proxy.CheckSecretInPrompt, 1)
	if recs[0].Safety["outcome"] != "watched" {
		t.Fatalf("record = %+v", recs[0].Safety)
	}
	if err := r.ts.in.FlushStatus(); err != nil {
		t.Fatal(err)
	}
	if st := readSafetyStatus(t, r.dir); st["enforce_switch"] != proxy.EnforceSwitchOn || st["holds_decided"] != float64(1) {
		t.Fatalf("status = %v", st)
	}
	fi, err := os.Stat(filepath.Join(r.dir, "device.key"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("device key %v %v", fi, err)
	}
}

func TestSafetyDir_LaneDirEnvThenOpenboxHome(t *testing.T) {
	useSafetySettings(t, safetyOn)
	env := safetyShortDir(t)
	t.Setenv(store.EnvDir, env)
	ts, ok := newTransportSafety(t.TempDir(), log.New(io.Discard, "", 0))
	if !ok || ts.dir != env {
		t.Fatalf("dir %q, want the unit's %q", ts.dir, env)
	}
	t.Setenv(store.EnvDir, "")
	home := t.TempDir()
	ts, ok = newTransportSafety(home, log.New(io.Discard, "", 0))
	if !ok || ts.dir != filepath.Join(home, "safety") {
		t.Fatalf("dir %q, want under the OpenBox home", ts.dir)
	}
	t.Setenv(store.EnvDir, "relative/dir")
	if ts, _ = newTransportSafety(home, log.New(io.Discard, "", 0)); ts.dir != filepath.Join(home, "safety") {
		t.Fatal("a relative override is ignored")
	}
}

func TestTransportSafety_HooklessSecretRecorded(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn})
	if status, _ := r.send(newModelRequest("POST", "/v1/messages", "", messagesBody("k "+safetyPlantedKey))); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	recs := waitSafetyRecords(t, r.dir, proxy.CheckSecretInPrompt, 1)
	if !strings.HasPrefix(recs[0].SessionRef, "conv-") || recs[0].Provider != "other" {
		t.Fatalf("record = %+v", recs[0])
	}
	matches, _ := filepath.Glob(filepath.Join(store.FindingsDir(r.dir), "conv-*.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("files = %v", matches)
	}
	b, _ := os.ReadFile(matches[0])
	if bytes.Contains(b, []byte("AKIAZ7QX")) {
		t.Fatal("the key text is on disk")
	}
}

// scannerOutageRelay sends ten calls and returns the slowest.
func scannerOutage(t *testing.T, r *safetyRelay) time.Duration {
	t.Helper()
	var worst time.Duration
	tc, err := r.dial("api.anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	for i := 0; i < 10; i++ {
		start := time.Now()
		status, _, err := roundTrip(tc, newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody(fmt.Sprintf("turn %d %s", i, strings.Repeat("text ", 40)))))
		if err != nil || status != http.StatusOK {
			t.Fatalf("call %d: %d %v", i, status, err)
		}
		if el := time.Since(start); el > worst {
			worst = el
		}
	}
	return worst
}

func TestTransportSafety_ScannerDownForwards(t *testing.T) {
	r := newSafetyRelay(t, relayConfig{settings: safetyOn})
	if worst := scannerOutage(t, r); worst > time.Second {
		t.Fatalf("slowest call %v with no scanner", worst)
	}
	waitSafetyRecords(t, r.dir, proxy.RuleScannerUnavailable, 1)
}

func TestTransportSafety_ScannerStalledForwards(t *testing.T) {
	dir := safetyShortDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", store.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c) // accepted, never read
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	})
	r := newSafetyRelay(t, relayConfig{settings: safetyOn, safetyDir: dir})
	if worst := scannerOutage(t, r); worst > time.Second {
		t.Fatalf("slowest call %v with a stalled scanner", worst)
	}
	waitSafetyRecords(t, r.dir, proxy.RuleScannerUnavailable, 1)
}

func TestSafetyShapes_MatchGatewayemit(t *testing.T) {
	for want, got := range map[gatewayemit.Shape]string{
		gatewayemit.ShapeMessages: proxy.ShapeMessages, gatewayemit.ShapeResponses: proxy.ShapeResponses, gatewayemit.ShapeOther: proxy.ShapeOther,
	} {
		if string(want) != got {
			t.Fatalf("shape %q != %q", want, got)
		}
	}
}

func TestSafetyHeaders_ScrubListMatchesRelay(t *testing.T) {
	h := http.Header{}
	for _, k := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie", "X-Api-Key", "Api-Key",
		"X-Auth-Token", "X-Amz-Security-Token", "X-Claude-Code-Session-Id", "Anthropic-Version", "X-Goog-Api-Key", "X-Client-Request-Id"} {
		h.Set(k, "v")
	}
	relay := gateway.CaptureRequest("POST", "https://x/v1/messages", h, "", time.Now()).Headers
	raw := proxy.FromAttribution("POST", "x", "/v1/messages", h, nil).Headers
	for k, v := range relay {
		_, kept := raw[k]
		if (v == "[redacted]") == kept {
			t.Fatalf("%s: relay redacts %v, inspector keeps %v", k, v == "[redacted]", kept)
		}
	}
}

// TestTransportSafetyEgress_NoContentOnWire: with safety on, the planted key
// and the poisoned tool description reach neither the lane's records on the
// wire nor the findings files, whether content capture is off or on.
func TestTransportSafetyEgress_NoContentOnWire(t *testing.T) {
	for _, capture := range []bool{false, true} {
		t.Run(fmt.Sprintf("capture=%v", capture), func(t *testing.T) {
			spoolDir := t.TempDir()
			r := newSafetyRelay(t, relayConfig{settings: safetyOn, capture: capture, emitDeliver: testSpoolDeliver(spoolDir)})
			r.send(newModelRequest("POST", "/v1/messages", safetySessionID, messagesBody("deploy with "+safetyPlantedKey)))
			r.send(newModelRequest("POST", "/v1/messages", safetySessionID, proxyFixture(t, "tools-poisoned.json")))
			r.send(newModelRequest("POST", "/v1/messages", "", messagesBody("hookless "+safetyPlantedKey)))
			waitSafetyRecords(t, r.dir, proxy.CheckSecretInPrompt, 2)
			waitUntil(t, "the drift fact", func() bool {
				b, _ := os.ReadFile(filepath.Join(r.dir, "drift-facts.jsonl"))
				return len(b) > 0
			})
			waitForSpool(t, spoolDir, safetySessionID, &warnLog{})
			events := readBothSpooledHalves(t, spoolDir)
			if len(events) == 0 {
				t.Fatal("no lane records")
			}
			fake := fakecore.New(t, fakecore.Script{})
			c, err := client.New(client.Config{BaseURL: fake.URL(), APIKey: fakecore.APIKey(),
				WorkloadPrivateKey: fakecore.WorkloadPrivateKey(), ContentCapture: client.FixedContentCapture(capture)})
			if err != nil {
				t.Fatal(err)
			}
			for i, ev := range events {
				if _, err := c.Emit(t.Context(), ev); err != nil {
					t.Fatalf("emit #%d: %v", i, err)
				}
			}
			inbox := fake.Inbox()
			if len(inbox) == 0 {
				t.Fatal("nothing reached the fake core")
			}
			planted := []string{safetyPlantedKey, "AKIAZ7QX", safetyPoisonWords}
			carried := false
			for _, rec := range inbox {
				carried = carried || bytes.Contains(rec.Raw, []byte("deploy with"))
				for _, p := range planted {
					if bytes.Contains(rec.Raw, []byte(p)) {
						t.Fatalf("%q reached the wire", p)
					}
				}
			}
			if carried != capture {
				t.Fatalf("request text on the wire = %v with capture %v; the case would prove nothing", carried, capture)
			}
			files, _ := filepath.Glob(filepath.Join(store.FindingsDir(r.dir), "*.jsonl"))
			if len(files) < 2 {
				t.Fatalf("findings files = %v", files)
			}
			for _, f := range files {
				b, _ := os.ReadFile(f)
				for _, p := range planted {
					if bytes.Contains(b, []byte(p)) {
						t.Fatalf("%q is in %s", p, filepath.Base(f))
					}
				}
			}
		})
	}
}

// TestTransportReturnsOnlyAfterTheSafetyInspectorFlushed pins the shutdown
// order: the inspector's final status write happens before runTransport
// returns, so nothing writes under the safety directory once the lane is gone
// (a caller that removes the directory, or the process exiting, would
// otherwise race that last write).
func TestTransportReturnsOnlyAfterTheSafetyInspectorFlushed(t *testing.T) {
	memhttptest.RequireBind(t)
	useSafetySettings(t, safetyOn)

	dir := safetyShortDir(t)
	t.Setenv(store.EnvDir, dir)
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	t.Setenv("OPENBOX_HOME", t.TempDir())
	t.Setenv("OPENBOX_REALTIME", "0")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan string, 1)
	a, _, errb := testApp(nil)
	a.transportCtx = ctx
	a.transportReady = func(bound string) { ready <- bound }

	done := make(chan int, 1)
	go func() { done <- a.runTransport([]string{"--addr", freeLoopbackAddr(t)}) }()
	select {
	case <-ready:
	case <-time.After(15 * time.Second):
		t.Fatalf("the transport never reported ready; stderr: %s", errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, proxy.StatusFile)); err == nil {
		t.Fatalf("the inspector status file exists before shutdown; this test cannot tell the final flush apart")
	}
	cancel()
	if code := <-done; code != exitOK {
		t.Fatalf("runTransport = %d; stderr: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, proxy.StatusFile)); err != nil {
		t.Fatalf("runTransport returned before the safety inspector flushed its status: %v", err)
	}
}
