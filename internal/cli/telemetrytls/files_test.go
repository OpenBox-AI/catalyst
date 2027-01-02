package telemetrytls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot bind: %v", err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestCertifiedListener(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	files, created, err := Ensure(home, now)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	if _, again, err := Ensure(home, now); err != nil || again {
		t.Fatalf("usable files were replaced: %v %v", again, err)
	}
	if _, renewed, err := Ensure(home, now.Add(lifetime-renewBefore+time.Hour)); err != nil || !renewed {
		t.Fatalf("files near their end were kept: %v %v", renewed, err)
	}
	files, _, _ = Ensure(home, now)
	if st, err := os.Stat(files.Key); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode: %v %v", st, err)
	}

	secure := freeAddr(t)
	r, err := telemetry.New(telemetry.Config{Addr: freeAddr(t), TLS: &telemetry.TLSConfig{Addr: secure, CertFile: files.Cert, KeyFile: files.Key}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartStandalone(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
	if err := r.TLSErr(); err != nil {
		t.Fatal(err)
	}

	pem, _ := os.ReadFile(files.Authority)
	trusted := x509.NewCertPool()
	trusted.AppendCertsFromPEM(pem)
	post := func(pool *x509.CertPool) error {
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
		resp, err := c.Post("https://"+secure+"/v1/logs", "application/x-protobuf", strings.NewReader(""))
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		return nil
	}
	if err := post(trusted); err != nil {
		t.Fatalf("a sender that trusts the authority was refused: %v", err)
	}
	// A sender that was given another home's authority sends nothing.
	other, _, err := Ensure(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	pem, _ = os.ReadFile(other.Authority)
	stranger := x509.NewCertPool()
	stranger.AppendCertsFromPEM(pem)
	if err := post(stranger); err == nil {
		t.Fatal("a sender accepted a certificate from an authority it was not given")
	}
}

// A port that another program holds leaves the first listener working.
func TestCertifiedListenerPortTaken(t *testing.T) {
	files, _, err := Ensure(t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer held.Close()
	r, err := telemetry.New(telemetry.Config{Addr: freeAddr(t), TLS: &telemetry.TLSConfig{Addr: held.Addr().String(), CertFile: files.Cert, KeyFile: files.Key}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartStandalone(context.Background()); err != nil {
		t.Fatalf("the first listener did not start: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
	if r.TLSErr() == nil {
		t.Fatal("a taken port was not reported")
	}
}
