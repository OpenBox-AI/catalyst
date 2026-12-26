package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// Exercise the actual local TLS worker without sending an HTTP request upstream.
// The root from the protected receipt must terminate the verified chain.
func verifyRelayTLS(ctx context.Context, addr string, rootPEM []byte, providers []string, system bool) error {
	block, rest := pem.Decode(rootPEM)
	if block == nil || len(rest) != 0 || block.Type != "CERTIFICATE" || len(providers) == 0 {
		return errors.New("invalid relay trust receipt")
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return err
	}
	var pool *x509.CertPool
	if !system {
		pool = x509.NewCertPool()
		pool.AddCert(root)
	}
	for _, p := range providers {
		rules := transport.RowsFor(p)
		if len(rules) == 0 {
			return errors.New("unknown relay provider")
		}
		if err := verifyRelayHost(ctx, addr, rules[0].Host, root, pool); err != nil {
			return fmt.Errorf("relay TLS for %s: %w", p, err)
		}
	}
	return nil
}

func verifyRelayHost(ctx context.Context, addr, host string, root *x509.Certificate, pool *x509.CertPool) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return err
	}
	if _, err = fmt.Fprintf(conn, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host); err != nil {
		return err
	}
	br := bufio.NewReader(io.LimitReader(conn, 8192))
	res, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return err
	}
	if res.StatusCode != 200 || br.Buffered() != 0 {
		return errors.New("relay rejected connection")
	}
	client := tls.Client(conn, &tls.Config{ServerName: host, RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err = client.HandshakeContext(ctx); err != nil {
		return err
	}
	for _, chain := range client.ConnectionState().VerifiedChains {
		if len(chain) == 2 && chain[1].Equal(root) {
			return nil
		}
	}
	return errors.New("unexpected relay issuer")
}
