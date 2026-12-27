//go:build windows

package providerruntime

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
)

// Edge carries an embedded Microsoft signature on every supported Windows.
func TestWindowsReturnsTheCertificateItVerified(t *testing.T) {
	path := filepath.Join(os.Getenv("ProgramFiles(x86)"), `Microsoft\Edge\Application\msedge.exe`)
	if _, err := os.Stat(path); err != nil {
		t.Skip("Edge is not installed here")
	}
	der, err := verifyTrust(path)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil || cert.Subject.CommonName != "Microsoft Corporation" {
		t.Fatalf("signer = %v, %v", cert, err)
	}
	unsigned := filepath.Join(t.TempDir(), "unsigned.exe")
	if err := os.WriteFile(unsigned, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	if der, err := verifyTrust(unsigned); err == nil || der != nil {
		t.Fatalf("an unsigned file: signer %d bytes, err %v", len(der), err)
	}
}
