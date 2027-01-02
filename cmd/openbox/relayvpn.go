package main

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

const relayVPNProblem = "The relay won't work while a VPN is active. Disconnect the VPN to use the relay."

// Only called where system PAC activation is supported. A failed probe
// cannot establish that the VPN is off. Never expose network names or routes.
var relayVPNState = func() *bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return detectRelayVPN(ctx, activation.ExecRunner)
}

func detectRelayVPN(ctx context.Context, run activation.Runner) *bool {
	services, serviceErr := run(ctx, "/usr/sbin/scutil", "--nc", "list")
	if serviceErr == nil && connectedVPNService(string(services)) {
		return new(true)
	}
	routes, routeErr := run(ctx, "/usr/sbin/netstat", "-rn")
	if routeErr == nil && activeTunnelRoute(string(routes)) {
		return new(true)
	}
	if serviceErr != nil || routeErr != nil {
		return nil
	}
	return new(false)
}

func connectedVPNService(services string) bool {
	for line := range strings.SplitSeq(services, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != "*" || f[1] != "(Connected)" {
			continue
		}
		switch f[3] {
		case "VPN", "IPSec", "IKEv2":
			return true
		case "PPP":
			if len(f) > 4 && (f[4] == "L2TP" || f[4] == "PPTP") {
				return true
			}
		}
	}
	return false
}

// macOS keeps idle utun devices with interface-scoped IPv6 default
// routes. Require a usable, unscoped route, including split VPN routes.
func activeTunnelRoute(routes string) bool {
	for line := range strings.SplitSeq(routes, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || !strings.Contains(f[2], "U") || strings.ContainsAny(f[2], "IRB") {
			continue
		}
		prefix := strings.TrimRight(f[3], "0123456789")
		if prefix == f[3] {
			continue
		}
		switch prefix {
		case "utun", "tun", "tap", "ipsec", "ppp":
		default:
			continue
		}
		dest, _, _ := strings.Cut(f[0], "/")
		if dest == "default" {
			return true
		}
		if strings.Contains(dest, "%") {
			continue
		}
		// netstat abbreviates IPv4 network destinations, e.g. 10/8.
		if !strings.Contains(dest, ":") {
			for strings.Count(dest, ".") < 3 {
				dest += ".0"
			}
		}
		ip, err := netip.ParseAddr(dest)
		if err == nil && (ip.IsGlobalUnicast() || ip.IsUnspecified()) {
			return true
		}
	}
	return false
}

func relayEnableProblem() string {
	if sharedMacFn() {
		return sharedMacRelayProblem
	}
	vpn := relayVPNState()
	if vpn == nil {
		return "Cannot check VPN status. Try enabling the relay again."
	}
	if *vpn {
		return relayVPNProblem
	}
	return ""
}
