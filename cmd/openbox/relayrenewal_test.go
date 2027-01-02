package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

func TestRelayRenewal(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := transport.NewProtectedRoot(key, []string{"codex"})
	if err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	for after, want := range map[time.Duration]string{0: "", 330 * day: "", 340 * day: "ends on", 366 * day: "ended on"} {
		if got := relayRenewal(cert, time.Now().Add(after)); (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("after %s: %q, want %q", after, got, want)
		}
	}
	if got := relayRenewal([]byte("not a certificate"), time.Now()); got != "" {
		t.Errorf("an unreadable certificate gave %q", got)
	}
}
