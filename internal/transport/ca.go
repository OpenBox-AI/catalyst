package transport

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	caCertFile = "transport-ca.pem"
	caKeyFile  = "transport-ca.key"
)

// caLifetime is for a CA that only a foreground `openbox transport` uses. It
// is not shortened and has no name constraint, on purpose: no setup trusts it,
// and either would replace a certificate a developer may have trusted by hand.
// The macOS relay's own CA has both limits (NewProtectedRoot).
const caLifetime = 2 * 365 * 24 * time.Hour

// ErrCAPermissions is returned when the CA key is readable beyond its owner.
var ErrCAPermissions = errors.New("transport: CA key permissions are too open")

// CA is the project certificate authority plus its minted leaves.
type CA struct {
	cert   *x509.Certificate
	key    crypto.Signer
	policy *protectedPolicy
	pem    []byte

	mu     sync.Mutex
	leaves map[string]*tls.Config
}

// CAPaths returns where the CA certificate and key live under dir.
func CAPaths(dir string) (certPath, keyPath string) {
	return filepath.Join(dir, caCertFile), filepath.Join(dir, caKeyFile)
}

// LoadOrCreateCA returns the CA in dir, generating one if absent. A file pair
// that exists but cannot be read is an error, never a reason to regenerate:
// overwriting would destroy the key the client already trusts and report
// success.
func LoadOrCreateCA(dir string) (*CA, error) {
	certPath, keyPath := CAPaths(dir)

	_, certErr := os.Stat(certPath)
	_, keyErr := os.Stat(keyPath)
	switch {
	case certErr == nil && keyErr == nil:
		return loadCA(certPath, keyPath)
	case os.IsNotExist(certErr) && os.IsNotExist(keyErr):
		return createCA(dir, certPath, keyPath)
	default:
		// Regenerating would silently replace whichever half survived; say what is
		// wrong instead.
		return nil, fmt.Errorf("transport: the CA is half-present in %s (cert: %v, key: %v); "+
			"remove both files and reinstall", dir, certErr, keyErr)
	}
}

func loadCA(certPath, keyPath string) (*CA, error) {
	if err := requireOwnerOnly(keyPath); err != nil {
		return nil, err
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("transport: read CA certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("transport: read CA key: %w", err)
	}

	certBlock, _ := pem.Decode(certPEM)
	if certBlock == nil || certBlock.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("transport: %s is not a PEM certificate", certPath)
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("transport: parse CA certificate: %w", err)
	}
	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return nil, fmt.Errorf("transport: %s is not a PEM key", keyPath)
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("transport: parse CA key: %w", err)
	}
	return &CA{cert: cert, key: key, pem: certPEM, leaves: map[string]*tls.Config{}}, nil
}

func createCA(dir, certPath, keyPath string) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("transport: generate CA key: %w", err)
	}
	cert, err := newRoot(key, caLifetime, nil)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("transport: marshal CA key: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("transport: create %s: %w", dir, err)
	}
	if err := writeKeyFile(keyPath, keyPEM); err != nil {
		return nil, fmt.Errorf("transport: write CA key: %w", err)
	}
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return nil, fmt.Errorf("transport: write CA certificate: %w", err)
	}
	return &CA{cert: cert, key: key, pem: certPEM, leaves: map[string]*tls.Config{}}, nil
}

// CANeedsReissue reports whether ca is a legacy CA minted with a name
// constraint, before CAs became unconstrained: a machine holding one of those
// still carries PermittedDNSDomains, and every host outside it stays
// blind-tunnelled rather than intercepted (Proxy.intercepts guards on
// CanIssueFor for exactly this reason) until the CA is reissued.
// LoadOrCreateCA does not auto-reissue -- swapping a running relay's CA
// mid-flight breaks in-flight handshakes and silently invalidates the
// client's trusted copy -- so the caller (doctor, and a later `init` run)
// decides when to act on this.
func CANeedsReissue(ca *CA) bool {
	return ca != nil && ca.cert != nil && len(ca.cert.PermittedDNSDomains) > 0
}

// CanIssueFor checks protected provider consent or legacy name constraints.
func (c *CA) CanIssueFor(host string) bool {
	if c != nil && c.policy != nil {
		return c.policy.allows(host) && c.named(host) && c.validAt(time.Now())
	}
	if c == nil || c.cert == nil || len(c.cert.PermittedDNSDomains) == 0 {
		return true
	}
	return c.named(host)
}

// named reports whether the CA's name constraint covers host.
func (c *CA) named(host string) bool {
	n := normalizeHost(host)
	if n == "" {
		return false
	}
	for _, d := range c.cert.PermittedDNSDomains {
		if onLabelBoundary(n, asciiLower(d)) {
			return true
		}
	}
	return false
}

// Certificate returns the CA certificate.
func (c *CA) Certificate() *x509.Certificate { return c.cert }

// CertPEM returns the PEM the client is pointed at to trust this CA.
func (c *CA) CertPEM() []byte { return c.pem }

// ServerConfigFor returns the TLS server configuration for one intercepted
// host.
func (c *CA) ServerConfigFor(host string) (*tls.Config, error) {
	if c.policy != nil {
		if !c.CanIssueFor(host) {
			return nil, errSigningHost
		}
		name := normalizeHost(host)
		return &tls.Config{MinVersion: tls.VersionTLS12, SessionTicketsDisabled: true, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if asciiLower(hello.ServerName) != name {
				return nil, errSigningHost
			}
			return c.cachedConfig(name)
		}}, nil
	}
	return c.cachedConfig(normalizeHost(host))
}

func (c *CA) cachedConfig(host string) (*tls.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.policy != nil && !c.CanIssueFor(host) {
		return nil, errSigningHost
	}
	if cfg, ok := c.leaves[host]; ok && (c.policy == nil || time.Until(cfg.Certificates[0].Leaf.NotAfter) > time.Minute) {
		return cfg, nil
	}

	leaf, err := c.mintLeaf(host)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"http/1.1"},
	}
	if c.policy != nil {
		cfg.SessionTicketsDisabled = true
		if len(c.leaves) >= maxProtectedHosts {
			clear(c.leaves)
		}
	}
	c.leaves[host] = cfg
	return cfg, nil
}

func (c *CA) mintLeaf(host string) (*tls.Certificate, error) {
	if c.policy != nil && (!c.CanIssueFor(host) || host != normalizeHost(host)) {
		return nil, errSigningHost
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("transport: generate leaf key for %s: %w", host, err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("transport: generate leaf serial: %w", err)
	}

	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: host},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(caLifetime - time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if c.policy != nil {
		tmpl.Subject = pkix.Name{}
		tmpl.NotBefore = now.Add(-time.Minute)
		if tmpl.NotBefore.Before(c.cert.NotBefore) {
			tmpl.NotBefore = c.cert.NotBefore
		}
		tmpl.NotAfter = now.Add(15 * time.Minute)
		if tmpl.NotAfter.After(c.cert.NotAfter) {
			tmpl.NotAfter = c.cert.NotAfter
		}
		tmpl.KeyUsage = x509.KeyUsageDigitalSignature
		tmpl.DNSNames = []string{host}
	} else if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, &key.PublicKey, c.key)
	if err != nil {
		return nil, fmt.Errorf("transport: sign leaf for %s: %w", host, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("transport: parse leaf for %s: %w", host, err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(c.cert)
	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName:   host,
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return nil, fmt.Errorf("transport: the CA cannot issue a usable certificate for %s: %w", host, err)
	}

	return &tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
		Leaf:        leaf,
	}, nil
}

// newRoot signs a CA certificate for key. With hosts it is valid for those
// names, and names under them, and for no IP address.
func newRoot(key crypto.Signer, lifetime time.Duration, hosts []string) (*x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("transport: generate CA serial: %w", err)
	}

	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"OpenBox"},
			CommonName:   "OpenBox Transport CA (local)",
		},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(lifetime - time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	if len(hosts) > 0 {
		tmpl.PermittedDNSDomainsCritical = true
		tmpl.PermittedDNSDomains = hosts
		tmpl.ExcludedIPRanges = []*net.IPNet{
			{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)},
			{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)},
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("transport: create CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("transport: parse generated CA certificate: %w", err)
	}

	return cert, nil
}
