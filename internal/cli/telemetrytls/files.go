// Package telemetrytls keeps the certificate of the telemetry receiver's
// certified listener.
package telemetrytls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// The certified listener's files, in the OpenBox home. The authority's key is
// never written: it signs one certificate and is dropped, so nothing on disk
// can sign another. The certificate's own key is readable by this account
// only, which is what keeps another account from answering as the receiver.
const (
	AuthorityFile = "telemetry-ca.pem"
	CertFile      = "telemetry-tls.pem"
	KeyFile       = "telemetry-tls.key"
)

const (
	lifetime = 2 * 365 * 24 * time.Hour
	// renewBefore leaves time for sessions to restart onto a new authority.
	renewBefore = 30 * 24 * time.Hour
)

// Files are the paths of one home's certified listener files.
type Files struct{ Authority, Cert, Key string }

// FilesIn names the files under home.
func FilesIn(home string) Files {
	return Files{filepath.Join(home, AuthorityFile), filepath.Join(home, CertFile), filepath.Join(home, KeyFile)}
}

// Usable reports whether the files hold a certificate for this computer's
// loopback address that the authority signed and that stays valid for a while.
func (f Files) Usable(now time.Time) bool {
	ca, err := readCertificate(f.Authority)
	if err != nil {
		return false
	}
	leaf, err := readCertificate(f.Cert)
	if err != nil {
		return false
	}
	key, err := os.ReadFile(f.Key)
	if err != nil {
		return false
	}
	block, _ := pem.Decode(key)
	if block == nil {
		return false
	}
	priv, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil || !priv.PublicKey.Equal(leaf.PublicKey) {
		return false
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now.Add(renewBefore), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err == nil && leaf.VerifyHostname("127.0.0.1") == nil
}

func readCertificate(path string) (*x509.Certificate, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("telemetrytls: " + path + " holds no certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

// Ensure creates the files under home when they are missing, damaged
// or close to their end, and reports whether it replaced them. A tool that
// started with the earlier authority sends nothing until it is restarted.
func Ensure(home string, now time.Time) (Files, bool, error) {
	f := FilesIn(home)
	if f.Usable(now) {
		return f, false, nil
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return f, false, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return f, false, err
	}
	serial := func() *big.Int {
		n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
		return n.Add(n, big.NewInt(1))
	}
	loopback := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	ca := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "OpenBox Catalyst local telemetry"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(lifetime),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign,
		// Even with its key, this authority could vouch for this computer only.
		PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{"localhost"},
		PermittedIPRanges: []*net.IPNet{
			{IP: net.IPv4(127, 0, 0, 1).To4(), Mask: net.CIDRMask(32, 32)},
			{IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)},
		},
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return f, false, err
	}
	leaf := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(lifetime),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: loopback, DNSNames: []string{"localhost"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		return f, false, err
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return f, false, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return f, false, err
	}
	// The authority goes last: a tool is pointed at it only once the rest is there.
	for _, w := range []struct {
		path, kind string
		der        []byte
		mode       os.FileMode
	}{{f.Key, "EC PRIVATE KEY", keyDER, 0o600}, {f.Cert, "CERTIFICATE", leafDER, 0o600}, {f.Authority, "CERTIFICATE", caDER, 0o600}} {
		if err := atomicfile.Write(w.path, pem.EncodeToMemory(&pem.Block{Type: w.kind, Bytes: w.der}), w.mode); err != nil {
			return f, false, err
		}
	}
	return f, true, nil
}
