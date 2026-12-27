package transport

import (
	"bufio"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
)

// Expose only the operations available from the managed key handle.
type opaqueSigner struct{ crypto.Signer }

func protectedFixture(t *testing.T, providers ...string) *CA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer := opaqueSigner{key}
	root, err := NewProtectedRoot(signer)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := NewProtectedCA(root, signer, ApprovedRules(providers), providers)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func TestProtectedCARejectsMismatchedSignerAndAmbiguousRoots(t *testing.T) {
	ca := protectedFixture(t, "codex")
	other := protectedFixture(t, "codex")
	if _, err := NewProtectedCA(ca.pem, other.key, nil, nil); err == nil {
		t.Fatal("accepted unrelated signer")
	}
	for _, cert := range [][]byte{nil, append([]byte("garbage"), ca.pem...), append(ca.CertPEM(), other.pem...)} {
		if _, err := NewProtectedCA(cert, ca.key, nil, nil); err == nil {
			t.Fatal("accepted ambiguous root")
		}
	}
}

func TestProtectedCAHostScope(t *testing.T) {
	ca := protectedFixture(t, "codex", "claude-code", "muse")
	for _, host := range []string{"api.openai.com", "api.anthropic.com", "claude.ai", "s.a.claude.ai", "chatgpt.com", "a.chatgpt.com", "api.meta.ai"} {
		cfg, err := ca.ServerConfigFor(strings.ToUpper(host) + ":443")
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.SessionTicketsDisabled || len(cfg.Certificates) != 0 {
			t.Fatal("issued before SNI or enabled tickets")
		}
		matched, err := cfg.GetConfigForClient(&tls.ClientHelloInfo{ServerName: host})
		if err != nil {
			t.Fatal(err)
		}
		leaf := matched.Certificates[0].Leaf
		if !matched.SessionTicketsDisabled || leaf.IsCA || !leaf.BasicConstraintsValid || leaf.KeyUsage != x509.KeyUsageDigitalSignature || len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != host || leaf.NotAfter.After(ca.cert.NotAfter) || leaf.NotBefore.Before(ca.cert.NotBefore) || leaf.NotAfter.Sub(leaf.NotBefore) > 16*time.Minute {
			t.Fatalf("invalid profile for %s", host)
		}
		pool := x509.NewCertPool()
		pool.AddCert(ca.cert)
		for _, options := range []x509.VerifyOptions{{Roots: pool, DNSName: "different.invalid"}, {Roots: pool, DNSName: host, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}} {
			if _, err := leaf.Verify(options); err == nil {
				t.Fatal("accepted invalid use of leaf")
			}
		}
	}
	for _, host := range []string{"", "api.openai.com.", "api.openai.com:8443", "api.openai.com:443:443", "[api.openai.com]", "*.chatgpt.com", "foo..claude.ai", "-foo.claude.ai", "foo-.claude.ai", "evilclaude.ai", "claude.ai.example", "api.openai.com%00", "evil@foo.claude.ai", "127.0.0.1", "::1", "x.api.anthropic.com", "auth.openai.com", "K.claude.ai", "xn--name.claude.ai", strings.Repeat("a", 64) + ".claude.ai", strings.Repeat("abc.", 63) + "claude.ai"} {
		if _, err := ca.ServerConfigFor(host); err == nil {
			t.Errorf("accepted %q", host)
		}
		if _, err := ca.mintLeaf(host); err == nil {
			t.Errorf("signed %q", host)
		}
	}
}

func TestProtectedCAHandshakeChecksSNIBeforeCache(t *testing.T) {
	ca := protectedFixture(t, "codex")
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	cfg, err := ca.ServerConfigFor("api.openai.com:443")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"chatgpt.com", "127.0.0.1", "api.openai.com", "chatgpt.com", "api.openai.com"} {
		a, b := net.Pipe()
		deadline := time.Now().Add(5 * time.Second)
		a.SetDeadline(deadline)
		b.SetDeadline(deadline)
		done := make(chan error, 1)
		go func() { defer b.Close(); done <- tls.Server(b, cfg).Handshake() }()
		client := tls.Client(a, &tls.Config{RootCAs: roots, ServerName: name})
		cerr := client.Handshake()
		a.Close()
		serr := <-done
		want := name == "api.openai.com"
		if (cerr == nil) != want || (serr == nil) != want || client.ConnectionState().DidResume {
			t.Fatalf("%s: server %v client %v", name, serr, cerr)
		}
		if !want && serr != errSigningHost {
			t.Fatalf("unexpected server rejection: %v", serr)
		}
		if !want && len(ca.leaves) > 0 && name == "127.0.0.1" {
			t.Fatal("issued before valid SNI")
		}
	}
}

func TestProtectedApprovalIntersectionAndCacheReplay(t *testing.T) {
	providers := []string{"codex", "muse"}
	ca := protectedFixture(t, providers...)
	shared, err := ca.cachedConfig("api.meta.ai")
	if err != nil {
		t.Fatal(err)
	}
	approved := map[string][]HostRule{"codex": {{Host: "chatgpt.com"}, {Host: "unrelated.invalid", IncludeSubdomains: true}, {Host: "api.meta.ai"}}}
	limited, err := NewProtectedCA(ca.pem, ca.key, approved, []string{"codex"})
	if err != nil {
		t.Fatal(err)
	}
	approved["codex"][0].IncludeSubdomains = true
	p, err := New(Config{Providers: providers}, limited, &stubEmitter{})
	if err != nil {
		t.Fatal(err)
	}
	if !p.intercepts("chatgpt.com:443") || !p.intercepts("api.meta.ai:443") {
		t.Fatal("lost approved apex or remaining shared row")
	}
	for _, name := range []string{"api.openai.com", "a.chatgpt.com", "unrelated.invalid"} {
		if p.intercepts(name) || limited.CanIssueFor(name) {
			t.Errorf("unapproved %s", name)
		}
	}
	w := httptest.NewRecorder()
	p.engine.NonproxyHandler.ServeHTTP(w, httptest.NewRequest("GET", "http://"+DefaultAddr+"/proxy.pac", nil))
	body := w.Body.String()
	if !strings.Contains(body, "api.meta.ai") || !strings.Contains(body, "chatgpt.com") || strings.Contains(body, "dnsDomainIs") || strings.Contains(body, "api.openai.com") {
		t.Fatal(body)
	}
	removed, err := NewProtectedCA(ca.pem, ca.key, ApprovedRules(providers), []string{})
	if err != nil {
		t.Fatal(err)
	}
	removed.leaves["api.meta.ai"] = shared
	if _, err := removed.cachedConfig("api.meta.ai"); err == nil {
		t.Fatal("replayed stale leaf after last provider removed")
	}
	if _, err := removed.ServerConfigFor("api.meta.ai"); err == nil {
		t.Fatal("issued after last provider removed")
	}
}

func TestProtectedConcurrentRenewalAndBoundedCache(t *testing.T) {
	ca := protectedFixture(t, "codex")
	const name = "a.chatgpt.com"
	old, err := ca.cachedConfig(name)
	if err != nil {
		t.Fatal(err)
	}
	old.Certificates[0].Leaf.NotAfter = time.Now().Add(time.Second)
	var wg sync.WaitGroup
	results := make(chan *tls.Config, 16)
	for range cap(results) {
		wg.Go(func() {
			renewed, err := ca.cachedConfig(name)
			if err != nil {
				t.Error(err)
			}
			results <- renewed
		})
	}
	wg.Wait()
	close(results)
	for cfg := range results {
		if cfg == old || cfg != ca.leaves[name] {
			t.Fatal("renewal race")
		}
	}
	for i := range maxProtectedHosts {
		if _, err := ca.cachedConfig(fmt.Sprintf("%d.chatgpt.com", i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(ca.leaves) > maxProtectedHosts {
		t.Fatal("unbounded cache")
	}
}

func TestProtectedConnectUsesRawAuthority(t *testing.T) {
	ca := protectedFixture(t, "codex")
	p, err := New(Config{Providers: []string{"codex"}}, ca, &stubEmitter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		target string
		want   goproxy.ConnectActionLiteral
	}{
		{"api.openai.com:443", goproxy.ConnectHijack},
		{"user@api.openai.com:443", goproxy.ConnectReject},
		{"api.openai.com:443/path", goproxy.ConnectReject},
		{"unrelated.invalid:443", goproxy.ConnectAccept},
	} {
		req, err := http.ReadRequest(bufio.NewReader(strings.NewReader("CONNECT " + tc.target + " HTTP/1.1\r\nHost: " + tc.target + "\r\n\r\n")))
		if err != nil {
			t.Fatal(err)
		}
		act, _ := p.onConnect(req.URL.Host, &goproxy.ProxyCtx{Req: req})
		if act.Action != tc.want {
			t.Errorf("%s: got %v, want %v", tc.target, act.Action, tc.want)
		}
	}
}
