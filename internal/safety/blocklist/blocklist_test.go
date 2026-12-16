package blocklist

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

// signed is a list in its canonical bytes and the base64 signature file.
func signed(t *testing.T, priv ed25519.PrivateKey, l List) (raw, sig []byte) {
	t.Helper()
	raw, err := Encode(l)
	if err != nil {
		t.Fatal(err)
	}
	return raw, []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw)) + "\n")
}

var at = time.Date(2026, 11, 9, 1, 0, 0, 0, time.UTC)

func TestLoadValidSignature(t *testing.T) {
	pub, priv := newKey(t)
	want := List{CorpusVersion: "v4.2.4", Rules: []string{"ATR-2026-00001", "ATR-2026-00042"}, SignedAt: at}
	raw, sig := signed(t, priv, want)
	got, err := Load(raw, sig, pub)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.CorpusVersion != want.CorpusVersion || !got.SignedAt.Equal(at) || strings.Join(got.Rules, ",") != strings.Join(want.Rules, ",") {
		t.Fatalf("Load = %+v, want %+v", got, want)
	}
}

func TestLoadEmptyList(t *testing.T) {
	pub, priv := newKey(t)
	raw, sig := signed(t, priv, List{CorpusVersion: "v4.2.4", SignedAt: at})
	got, err := Load(raw, sig, pub)
	if err != nil || len(got.Rules) != 0 || got.Rules == nil {
		t.Fatalf("Load = %+v, %v; want an empty, non-nil rule list", got, err)
	}
}

func TestLoadFlippedByteFails(t *testing.T) {
	pub, priv := newKey(t)
	raw, sig := signed(t, priv, List{CorpusVersion: "v4.2.4", Rules: []string{"ATR-2026-00001"}, SignedAt: at})
	for i := range raw {
		bad := append([]byte(nil), raw...)
		bad[i] ^= 0x01
		if _, err := Load(bad, sig, pub); err == nil {
			t.Fatalf("a flipped byte at %d (%q) still loaded", i, raw[i])
		}
	}
	rawSig, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	rawSig[0] ^= 0x01
	_, err := Load(raw, []byte(base64.StdEncoding.EncodeToString(rawSig)), pub)
	if err == nil || !strings.Contains(err.Error(), FileName) {
		t.Fatalf("a flipped signature byte = %v, want an error naming %s", err, FileName)
	}
}

func TestLoadRejectsAnotherKey(t *testing.T) {
	_, priv := newKey(t)
	other, _ := newKey(t)
	raw, sig := signed(t, priv, List{CorpusVersion: "v4.2.4", SignedAt: at})
	if _, err := Load(raw, sig, other); err == nil || !strings.Contains(err.Error(), FileName) {
		t.Fatalf("Load under another key = %v, want a signature error naming %s", err, FileName)
	}
}

func TestLoadRejectsMalformedSignedContent(t *testing.T) {
	pub, priv := newKey(t)
	sign := func(text string) ([]byte, []byte) {
		return []byte(text), []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(text))))
	}
	for name, text := range map[string]string{
		"not canonical":  `{"version":1, "corpus_version":"v4.2.4","signed_at":"2026-11-09T01:00:00Z","rules":[]}`,
		"unknown field":  `{"version":1,"corpus_version":"v4.2.4","signed_at":"2026-11-09T01:00:00Z","rules":[],"x":1}`,
		"wrong version":  `{"version":2,"corpus_version":"v4.2.4","signed_at":"2026-11-09T01:00:00Z","rules":[]}`,
		"bad rule id":    `{"version":1,"corpus_version":"v4.2.4","signed_at":"2026-11-09T01:00:00Z","rules":["rm -rf"]}`,
		"duplicate rule": `{"version":1,"corpus_version":"v4.2.4","signed_at":"2026-11-09T01:00:00Z","rules":["ATR-2026-00001","ATR-2026-00001"]}`,
		"null rules":     `{"version":1,"corpus_version":"v4.2.4","signed_at":"2026-11-09T01:00:00Z","rules":null}`,
		"no corpus":      `{"version":1,"corpus_version":"","signed_at":"2026-11-09T01:00:00Z","rules":[]}`,
		"no time":        `{"version":1,"corpus_version":"v4.2.4","signed_at":"0001-01-01T00:00:00Z","rules":[]}`,
	} {
		raw, sig := sign(text)
		if _, err := Load(raw, sig, pub); err == nil {
			t.Errorf("%s: a signed but malformed list loaded", name)
		}
	}
	if _, err := Load([]byte(`{}`), []byte("not base64!"), pub); err == nil {
		t.Error("an undecodable signature loaded")
	}
	if _, err := Load([]byte(`{}`), []byte(base64.StdEncoding.EncodeToString([]byte("short"))), nil); err == nil {
		t.Error("a missing public key loaded")
	}
}

func TestReleaseListLoadsOffline(t *testing.T) {
	l, err := Release()
	if err != nil {
		t.Fatalf("the embedded release list does not load: %v", err)
	}
	if l.CorpusVersion == "" || l.SignedAt.IsZero() || l.Rules == nil {
		t.Fatalf("Release = %+v", l)
	}
}
