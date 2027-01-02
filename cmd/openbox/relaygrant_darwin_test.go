package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"github.com/openbox-ai/openbox-shift-left/internal/relaykey"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestRelayGrantRejectsIncompleteOrAmbiguousState(t *testing.T) {
	providers := []string{"codex"}
	g := relayGrant{UID: 501, Providers: providers, Rules: transport.ApprovedRules(providers), Certificate: []byte("fixture"), Wrapped: []byte("test"), Engine: [32]byte{1}}
	check := func(g relayGrant, want bool) {
		raw, _ := json.Marshal(g)
		if _, err := decodeRelayGrant(bytes.NewReader(raw)); (err == nil) != want {
			t.Fatalf("grant accepted=%t", err == nil)
		}
	}
	check(g, true)
	for _, bad := range [][]string{nil, {"codex", "codex"}, {"unknown"}} {
		copy := g
		copy.Providers = bad
		check(copy, false)
	}
	copy := g
	copy.UID = 0
	check(copy, false)
	copy = g
	copy.Wrapped = nil
	check(copy, false)
	copy = g
	copy.Engine = [32]byte{}
	check(copy, false)
	if _, err := decodeRelayGrant(strings.NewReader(strings.Repeat(" ", maxRelayGrant+1))); err == nil {
		t.Fatal("oversized input")
	}
}

func TestEnclaveRelayHandshake(t *testing.T) {
	path := os.Getenv("OPENBOX_TEST_RELAYKEY")
	if path == "" {
		t.Skip("requires isolated native relay library")
	}
	key, ref, err := relaykey.Generate(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := transport.NewProtectedRoot(key, []string{"claude-code", "codex", "muse"})
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := relaykey.Open(path, ref)
	clear(ref)
	if err != nil {
		t.Fatal(err)
	}
	ps := []string{"claude-code", "codex", "muse"}
	ca, err := transport.NewProtectedCA(root, reopened, transport.ApprovedRules(ps), ps)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg, err := ca.ServerConfigFor(r.Host)
		if err != nil {
			w.WriteHeader(403)
			return
		}
		raw, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer raw.Close()
		raw.Write([]byte("HTTP/1.1 200 OK\r\n\r\n"))
		_ = tls.Server(raw, cfg).Handshake()
	})}
	go srv.Serve(ln)
	defer srv.Close()
	if err := verifyRelayTLS(t.Context(), ln.Addr().String(), root, ps, false); err != nil {
		t.Fatal(err)
	}
	other, _, err := relaykey.Generate(path)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := transport.NewProtectedRoot(other, []string{"claude-code", "codex", "muse"})
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyRelayTLS(t.Context(), ln.Addr().String(), wrong, ps, false); err == nil {
		t.Fatal("unrelated trust passed")
	}
}
