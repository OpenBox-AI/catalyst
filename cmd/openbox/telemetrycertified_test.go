package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/telemetrytls"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
)

func TestCertifiedReceiverForClaudeCode(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	settings := filepath.Join(t.TempDir(), "settings.json")
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv}

	if got := a.certifiedReceiver(telemetry.DefaultAddr, settings); got != nil {
		t.Fatalf("named a receiver that has no certificate: %+v", got)
	}
	if got := certifiedListener("127.0.0.1:1", t.Logf); got != nil {
		t.Fatalf("a second receiver took the fixed certified port: %+v", got)
	}
	listener := certifiedListener(telemetry.DefaultAddr, t.Logf)
	files := telemetrytls.FilesIn(home)
	if listener == nil || listener.Addr != telemetry.DefaultTLSAddr || !files.Usable(time.Now()) {
		t.Fatalf("no certified listener: %+v", listener)
	}

	got := a.certifiedReceiver(telemetry.DefaultAddr, settings)
	if got == nil || got.Addr != telemetry.DefaultTLSAddr || got.Authority != files.Authority {
		t.Fatalf("certified receiver: %+v", got)
	}
	if a.certifiedReceiver("127.0.0.1:1", settings) != nil {
		t.Fatal("a receiver on another address was called certified")
	}

	// Our own authority from an earlier setup is not somebody else's.
	keys := activation.TelemetryKeys(telemetry.DefaultAddr, true, got)
	if _, err := activation.Activate(home, settings, activation.LaneTelemetry, keys); err != nil {
		t.Fatal(err)
	}
	if a.certifiedReceiver(telemetry.DefaultAddr, settings) == nil {
		t.Fatal("the second setup dropped the certificate check")
	}

	// Authorities the developer named are kept, and the plain connection with them.
	theirs := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(theirs, []byte(`{"env":{"NODE_EXTRA_CA_CERTS":"/etc/corp/ca.pem"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a.certifiedReceiver(telemetry.DefaultAddr, theirs) != nil {
		t.Fatal("the developer's authorities would be replaced")
	}
}
