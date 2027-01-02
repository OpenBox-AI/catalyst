package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// Probe only the fixed local endpoint. A stale or edited activation record
// must never make status follow a URL or redirect supplied by another process.
func relayServing(ctx context.Context, addr string, providers []string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, systemPACURL(addr), nil)
	if err != nil {
		return false
	}
	tr := &http.Transport{DisableKeepAlives: true, DisableCompression: true}
	res, err := tr.RoundTrip(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	want := transport.PACBody(addr, providers...)
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(len(want)+1)))
	return err == nil && res.StatusCode == http.StatusOK && string(data) == want
}

func relayProblem(entry *activation.SystemEntry) string {
	if entry == nil || entry.Failed || entry.Declined || entry.Pending || !entry.PACActivated || len(entry.Providers) == 0 || entry.PACURL != systemPACURL(transport.DefaultAddr) {
		return "Relay setup is incomplete."
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !relayServing(ctx, transport.DefaultAddr, entry.Providers) {
		return "The local relay is not serving the expected proxy script."
	}
	home, err := devconfig.Home()
	if err != nil {
		return "Cannot read the relay certificate."
	}
	path, _ := transport.CAPaths(home)
	if entry.ManagedRelay {
		path = managedRootPEM()
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return "Cannot read the relay certificate."
	}
	return verifyRelayRoute(ctx, entry, pem)
}

// Only status needs the effective proxy. Reapplying already-correct service
// settings cannot fix an override on the current network or VPN.
func verifyRelayRoute(ctx context.Context, entry *activation.SystemEntry, caPEM []byte) string {
	if problem := verifyRelayConfiguration(ctx, entry, caPEM); problem != "" || runtime.GOOS != "darwin" {
		return problem
	}
	out, err := systemPACRunner(ctx, "/usr/sbin/scutil", "--proxy")
	if err != nil {
		return "Cannot verify the active macOS proxy. Check your network connection and retry."
	}
	// Ignore nested dictionaries such as __SCOPED__. A matching interface
	// there does not establish that the default proxy uses the relay.
	var enabled, matches bool
	depth := 0
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasSuffix(line, "<dictionary> {"), strings.HasSuffix(line, "<array> {"):
			depth++
		case line == "}":
			depth--
		case depth == 1:
			key, value, _ := strings.Cut(line, " : ")
			switch key {
			case "ProxyAutoConfigEnable":
				enabled = value == "1"
			case "ProxyAutoConfigURLString":
				matches = value == entry.PACURL
			}
		}
	}
	if !enabled || !matches || depth != 0 {
		return "The active macOS proxy is not using OpenBox. Check your network or VPN proxy settings."
	}
	return ""
}

// relayRenewalNotice is how long before its end the relay's certificate is
// reported.
const relayRenewalNotice = 30 * 24 * time.Hour

// relayRenewal says when the relay's certificate must be renewed, or "" while
// that is far off. An unreadable certificate is reported elsewhere.
func relayRenewal(certPEM []byte, now time.Time) string {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || cert.NotAfter.Sub(now) > relayRenewalNotice {
		return ""
	}
	verb := "ends"
	if !now.Before(cert.NotAfter) {
		verb = "ended"
	}
	return "The relay certificate " + verb + " on " + cert.NotAfter.Local().Format("2 January 2006") +
		". Run `openbox relay disable`, then `openbox relay enable`, to renew it."
}

// managedRelayRenewal is relayRenewal for the certificate this Mac trusts.
func managedRelayRenewal() string {
	raw, err := os.ReadFile(managedRootPEM())
	if err != nil {
		return ""
	}
	return relayRenewal(raw, time.Now())
}
