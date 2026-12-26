package transport

import (
	"crypto/ecdsa"
	"crypto/x509"
	"errors"
	"testing"
)

// This fixture models the legacy file pair in a disposable directory. Only the
// test's private trust pools change. No system trust or network access is needed.
func TestLegacyCAOwnerCanReloadSignerAndRootReplacementRejectsOldLeaf(t *testing.T) {
	dir := t.TempDir()
	original, err := LoadOrCreateCA(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Load only from disk, without access to the original in-memory signer.
	reloaded, err := loadCA(CAPaths(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !original.Certificate().PublicKey.(*ecdsa.PublicKey).Equal(reloaded.key.Public()) {
		t.Fatal("owner-readable PEM key does not match the original root")
	}

	const host = "relay-fixture.invalid"
	cfg, err := reloaded.ServerConfigFor(host)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	verify := func(root *CA) error {
		pool := x509.NewCertPool()
		pool.AddCert(root.Certificate())
		_, err := leaf.Verify(x509.VerifyOptions{
			DNSName:   host,
			Roots:     pool,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		return err
	}
	if err := verify(original); err != nil {
		t.Fatalf("original root rejected the legacy leaf: %v", err)
	}

	replacement, err := LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var unknown x509.UnknownAuthorityError
	if err := verify(replacement); !errors.As(err, &unknown) {
		t.Fatalf("expected unknown authority for the retained leaf after root replacement, got %v", err)
	}
}
