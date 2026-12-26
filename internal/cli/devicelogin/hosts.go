package devicelogin

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// SameDeployment reports whether two hosts plausibly belong to one OpenBox
// deployment: they share a registrable domain under the public suffix list,
// private suffixes included, so api.openbox.ai and identity.openbox.ai match
// while x.co.uk and evil.co.uk, or two tenants of one hosting platform, do not.
// Case and a trailing dot are normalized. For local development every
// loopback name -- localhost, 127.0.0.1, ::1 -- is this machine and so one
// deployment; any other IP literal matches only the same IP. Anything the list
// cannot place matches nothing: this is a containment check, so it fails
// closed.
func SameDeployment(a, b string) bool {
	a, b = normalizeHost(a), normalizeHost(b)
	if a == "" || b == "" {
		return false
	}
	if IsLoopback(a) || IsLoopback(b) {
		return IsLoopback(a) && IsLoopback(b)
	}
	ipA, ipB := net.ParseIP(a), net.ParseIP(b)
	if ipA != nil || ipB != nil {
		return ipA != nil && ipB != nil && ipA.Equal(ipB)
	}
	da, errA := publicsuffix.EffectiveTLDPlusOne(a)
	db, errB := publicsuffix.EffectiveTLDPlusOne(b)
	return errA == nil && errB == nil && da == db
}

// noRedirects returns a copy of hc that refuses every redirect. A 307 or 308
// re-POSTs the form it answered, refresh token included, to wherever it
// points, and a redirected discovery fetch swaps in another document; nothing
// this package talks to has a reason to redirect. nil means a default client.
func noRedirects(hc *http.Client) *http.Client {
	c := &http.Client{}
	if hc != nil {
		cp := *hc
		c = &cp
	}
	c.CheckRedirect = func(req *http.Request, _ []*http.Request) error {
		return fmt.Errorf("refusing to follow a redirect to %s", req.URL.Redacted())
	}
	return c
}

func normalizeHost(h string) string {
	h = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(h), "["), "]")
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// IsLoopback reports whether host names this machine: localhost or a loopback
// address. Only a loopback host may be reached over plain HTTP, which is what
// keeps a local fake or a port-forwarded backend usable without letting a
// remote one downgrade the login.
func IsLoopback(host string) bool {
	h := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// requireSecure refuses a URL that is not https, unless its host is loopback.
// The URLs it guards come from a file and an environment variable the governed
// agent can write, so plain HTTP would let a rewrite move the login off TLS.
func requireSecure(what, raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") || strings.ContainsAny(raw, "#\\") {
		return nil, fmt.Errorf("the %s is not a valid URL; refusing to log in", what)
	}
	switch {
	case strings.EqualFold(u.Scheme, "https"):
		return u, nil
	case strings.EqualFold(u.Scheme, "http") && IsLoopback(u.Hostname()):
		return u, nil
	default:
		return nil, fmt.Errorf("the %s %q does not use https; refusing to log in over an unencrypted connection", what, raw)
	}
}

// sameOrigin includes the port. Two services on loopback can belong to the
// same deployment without both being authorized to receive a refresh token.
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}
