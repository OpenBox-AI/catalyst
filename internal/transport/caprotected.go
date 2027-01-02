package transport

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"
)

const maxProtectedHosts = 256

var errSigningHost = errors.New("transport: host outside relay signing policy")

// protectedCALifetime is how long the relay's certificate is trusted. A new
// one needs an administrator, and an update of the engine asks for one anyway.
const protectedCALifetime = 365 * 24 * time.Hour

// NewProtectedRoot creates the public certificate during managed provisioning.
// The caller owns key generation and custody. The certificate itself is limited
// to the hosts approved for providers, so its key cannot impersonate any other
// site, whatever program uses it.
func NewProtectedRoot(signer crypto.Signer, providers []string) ([]byte, error) {
	if p256Public(signer) == nil {
		return nil, errors.New("transport: expected P-256 relay signer")
	}
	var hosts []string
	for _, rules := range ApprovedRules(providers) {
		for _, rule := range rules {
			hosts = append(hosts, asciiLower(rule.Host))
		}
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	if len(hosts) == 0 {
		return nil, errors.New("transport: no approved host for the relay certificate")
	}
	cert, err := newRoot(signer, protectedCALifetime, hosts)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), nil
}

func p256Public(signer crypto.Signer) *ecdsa.PublicKey {
	if signer == nil {
		return nil
	}
	pub, ok := signer.Public().(*ecdsa.PublicKey)
	if !ok || pub == nil || pub.Curve != elliptic.P256() {
		return nil
	}
	return pub
}

// ApprovedRules snapshots the host table at the time of explicit approval.
func ApprovedRules(providers []string) map[string][]HostRule {
	rows := make(map[string][]HostRule)
	for _, p := range providers {
		if rules := RowsFor(p); len(rules) > 0 {
			rows[p] = rules
		}
	}
	return rows
}

// Each managed process owns one immutable approval snapshot and CA generation.
// Policy changes require stopping that process, including all active TLS sessions.
type protectedPolicy struct {
	rows  map[string][]HostRule
	hosts Allowlist
}

// NewProtectedCA intersects stored approval with currently compiled rows for
// the active providers. A compiled exact-to-suffix upgrade retains only the apex.
func NewProtectedCA(certPEM []byte, signer crypto.Signer, approved map[string][]HostRule, providers []string) (*CA, error) {
	block, rest := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 || !bytes.Equal(certPEM, pem.EncodeToMemory(block)) || len(block.Headers) > 0 {
		return nil, errors.New("transport: expected one canonical CA certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	ca := &CA{cert: cert, key: signer, pem: bytes.Clone(certPEM), leaves: make(map[string]*tls.Config)}
	pub := p256Public(signer)
	if pub == nil || !pub.Equal(cert.PublicKey) || !ca.validAt(time.Now()) ||
		!cert.IsCA || !cert.MaxPathLenZero || cert.KeyUsage&x509.KeyUsageCertSign == 0 ||
		!bytes.Equal(cert.RawSubject, cert.RawIssuer) || cert.CheckSignatureFrom(cert) != nil ||
		len(cert.PermittedDNSDomains) == 0 || !cert.PermittedDNSDomainsCritical || cert.NotAfter.Sub(cert.NotBefore) > protectedCALifetime {
		return nil, errors.New("transport: invalid or mismatched protected CA")
	}
	policy := &protectedPolicy{rows: make(map[string][]HostRule)}
	for p, current := range ApprovedRules(providers) {
		for _, rule := range current {
			for _, prior := range approved[p] {
				if prior.Host == rule.Host {
					rule.IncludeSubdomains = rule.IncludeSubdomains && prior.IncludeSubdomains
					policy.rows[p] = append(policy.rows[p], rule)
					break
				}
			}
		}
	}
	policy.hosts = NewAllowlistFromRules(policy.union(providers)...)
	ca.policy = policy
	return ca, nil
}

func (c *CA) validAt(now time.Time) bool {
	return !now.Before(c.cert.NotBefore) && now.Before(c.cert.NotAfter)
}

func (p *protectedPolicy) union(providers []string) []HostRule {
	return unionRows(p.rows, providers)
}

func (p *protectedPolicy) allows(target string) bool {
	host := asciiLower(strings.TrimSuffix(target, ":443"))
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || strings.HasPrefix(label, "xn--") {
			return false
		}
		for i := 0; i < len(label); i++ {
			b := label[i]
			if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-') {
				return false
			}
		}
	}
	return p.hosts.Allows(host)
}
