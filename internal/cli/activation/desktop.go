package activation

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// DesktopCoverage is what can be said without knowing how to route it: DETECTION
// only, and COVERAGE rather than "bypass", because an unconfigured machine looks
// identical to an evaded one. docs/coverage.md §1b.
type DesktopCoverage struct {
	Supported bool
	Running   bool
	// PresenceUnknown: no connections AND presence undetermined, not a finding.
	PresenceUnknown bool
	// DirectToProvider: a connection to an address one of the provider's
	// host rows resolves to. Any other :443 host says nothing either way.
	DirectToProvider bool
	ThroughRelay     bool
	// PACRoutes: the system-PAC record is active and lists this provider, so
	// a direct connection means the app was opened before the proxy was set.
	PACRoutes bool
	Note      string
	// App is the desktop app checked; Describe names it and its provider.
	App DesktopApp
}

// Routed is a relay connection. A provider connection beside it is the PAC's
// DIRECT fallback, which doctor reports as a stopped relay, not here again.
func (d DesktopCoverage) Routed() bool {
	return d.Running && d.ThroughRelay
}

// Gap reports whether the coverage is not confirmed: the app is running
// outside the relay, or whether it is governed cannot be established here.
func (d DesktopCoverage) Gap() bool {
	return !d.Supported || d.PresenceUnknown || (d.Running && d.DirectToProvider && !d.ThroughRelay)
}

// Describe is one line for `openbox doctor`.
func (d DesktopCoverage) Describe(relayAddr string) string {
	switch {
	case !d.Supported:
		return fmt.Sprintf("cannot be inspected on %s; whether the desktop app is governed here is "+
			"unknown, not confirmed", runtime.GOOS)
	case d.PresenceUnknown:
		return "holds no provider connections, and whether it is open could not be " +
			"established here, so this says nothing about its coverage either way"
	case !d.Running:
		return "not running, so there is nothing to say about its coverage"
	case d.Routed():
		return fmt.Sprintf("running and reaching the provider through %s", relayAddr)
	case d.DirectToProvider && d.PACRoutes:
		return fmt.Sprintf("running and NOT routed through the relay although the system proxy lists it: "+
			"either the relay is not running (the proxy then falls back to direct; see the "+
			"transport rows above), or %[1]s was opened before the system proxy was set, "+
			"so quit and reopen %[1]s. %[2]s", d.App.Name, gapNotAccusation)
	case d.DirectToProvider:
		return fmt.Sprintf("running and NOT routed through the relay: not covered, because no system proxy "+
			"routes it to the relay. Turn the relay on with `openbox relay enable`, or in the OpenBox app "+
			"under Settings, Relay. %s", gapNotAccusation)
	}
	return "running, and holding no provider connections right now, so its routing cannot be " +
		"determined from here"
}

const gapNotAccusation = "This is a coverage gap, not evidence of an attempt to avoid governance"

type connLister func(ctx context.Context, process string) ([]string, error)

type presenceCheck func(ctx context.Context, process string) (running, known bool)

type hostResolver func(ctx context.Context, host string) ([]netip.Addr, error)

// DesktopApp is one provider's desktop app: the name doctor shows, the
// process to inspect, and the provider whose host rows it reaches. A new
// desktop app is a new value, not a change to the check.
type DesktopApp struct {
	Name     string
	Process  string
	Provider string
}

var (
	ClaudeDesktop = DesktopApp{Name: "Claude", Process: "Claude", Provider: "claude-code"}
	// ChatGPTDesktop: chatgpt.com sits on a shared CDN edge, so its addresses
	// also serve other sites. Only the ChatGPT app's own connections are
	// checked, which keeps an invented gap unlikely, not impossible.
	ChatGPTDesktop = DesktopApp{Name: "ChatGPT", Process: "ChatGPT", Provider: "codex"}
	// DesktopApps is every desktop app doctor reports on, in row order.
	DesktopApps = []DesktopApp{ClaudeDesktop, ChatGPTDesktop}
)

// desktopProbe is everything the check reads, so the app and the host rows
// stay inputs rather than being hard-coded inside it.
type desktopProbe struct {
	app       DesktopApp
	hosts     []string
	relayPort string
	pacRoutes bool
	list      connLister
	present   presenceCheck
	resolve   hostResolver
}

// InspectDesktop checks one desktop app. pacRoutes is whether the system-PAC
// record is active and lists the app's provider; it picks the fix text.
func InspectDesktop(ctx context.Context, app DesktopApp, relayPort string, pacRoutes bool) DesktopCoverage {
	return inspectDesktopWith(ctx, desktopProbe{
		app:       app,
		hosts:     providerHostNames(app.Provider),
		relayPort: relayPort,
		pacRoutes: pacRoutes,
		list:      lsofConns,
		present:   pgrepPresent,
		resolve:   lookupHost,
	})
}

// providerHostNames is the hostname of each of provider's host-table rows that
// no other provider shares. A shared host (api.meta.ai) cannot say whose
// connection it is, and sits on an edge that serves unrelated sites, so
// probing it could invent a gap. A subdomain row resolves by its own name;
// its subdomains are not enumerable.
func providerHostNames(provider string) []string {
	var out []string
	for _, r := range transport.RowsFor(provider) {
		if len(transport.CandidatesForHost(r.Host)) == 1 {
			out = append(out, r.Host)
		}
	}
	return out
}

func inspectDesktopWith(ctx context.Context, p desktopProbe) DesktopCoverage {
	if runtime.GOOS != "darwin" || p.list == nil {
		return DesktopCoverage{App: p.app}
	}
	conns, err := p.list(ctx, p.app.Process)
	if err != nil {
		// A check that cannot run says so; never that the surface is fine.
		return DesktopCoverage{Supported: true, Note: err.Error(), App: p.app}
	}
	d := DesktopCoverage{Supported: true, PACRoutes: p.pacRoutes, App: p.app}
	if len(conns) > 0 {
		d.Running = true
	} else if running, known := askPresence(ctx, p.present, p.app.Process); known {
		d.Running = running
	} else {
		d.PresenceUnknown = true
	}
	var external []netip.Addr
	for _, remote := range conns {
		switch {
		case isLoopbackEndpoint(remote):
			if strings.HasSuffix(remote, ":"+p.relayPort) {
				d.ThroughRelay = true
			}
		case strings.HasSuffix(remote, ":443"):
			if ap, err := netip.ParseAddrPort(remote); err == nil {
				external = append(external, ap.Addr().Unmap())
			}
		}
	}
	// A relay connection settles it; only an unrouted app needs the lookup.
	if d.ThroughRelay || len(external) == 0 {
		return d
	}
	providerAddrs, err := resolveHosts(ctx, p.resolve, p.hosts)
	if err != nil {
		// Unresolvable provider hosts may miss a gap but never invent one.
		d.Note = err.Error()
		return d
	}
	for _, a := range external {
		if providerAddrs[a] {
			d.DirectToProvider = true
			break
		}
	}
	return d
}

// resolveHosts is the set of addresses the hosts resolve to now. Any host
// that fails makes the whole set unusable: a partial set could call a
// provider connection "some other host".
func resolveHosts(ctx context.Context, resolve hostResolver, hosts []string) (map[netip.Addr]bool, error) {
	if resolve == nil || len(hosts) == 0 {
		return nil, fmt.Errorf("the provider's host addresses are not known here")
	}
	set := make(map[netip.Addr]bool)
	for _, h := range hosts {
		addrs, err := resolve(ctx, h)
		if err != nil {
			return nil, fmt.Errorf("resolving %s to tell provider connections apart: %w", h, err)
		}
		for _, a := range addrs {
			set[a.Unmap()] = true
		}
	}
	return set, nil
}

func lookupHost(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// isLoopbackEndpoint reduces a host:port through netip like isLoopbackURL: all of
// 127.0.0.0/8 is loopback, so a prefix test would misread 127.0.0.2.
func isLoopbackEndpoint(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return false
	}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return ip.IsLoopback()
	}
	return strings.EqualFold(host, "localhost")
}

func lsofConns(ctx context.Context, process string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "lsof", "-nP", "-a",
		"-c", process, "-iTCP", "-sTCP:ESTABLISHED")
	out, err := cmd.Output()
	if err != nil {
		// lsof exits 1 with no output when nothing MATCHES: "not running", not a
		// fault. Everything else IS a fault -- a missing binary, a denied permission
		// and this deadline all produce empty output, and calling those "not running"
		// is the false negative this check exists to remove.
		var exit *exec.ExitError
		if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1 && len(out) == 0 {
			return nil, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("listing the desktop app's connections timed out")
		}
		return nil, fmt.Errorf("listing the desktop app's connections: %w", err)
	}
	return parseLsofRemotes(string(out)), nil
}

func parseLsofRemotes(out string) []string {
	var remotes []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		name := fields[len(fields)-1]
		if strings.HasPrefix(name, "(") && len(fields) > 1 {
			name = fields[len(fields)-2]
		}
		local, remote, ok := strings.Cut(name, "->")
		if !ok || local == "" || remote == "" {
			continue
		}
		remotes = append(remotes, remote)
	}
	return remotes
}

func askPresence(ctx context.Context, present presenceCheck, process string) (running, known bool) {
	if present == nil {
		return false, false
	}
	return present(ctx, process)
}

// pgrepPresent asks only whether the process exists; exit 1 IS the answer here.
func pgrepPresent(ctx context.Context, process string) (running, known bool) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "pgrep", "-x", process).Output()
	if err == nil {
		return len(strings.TrimSpace(string(out))) > 0, true
	}
	var exit *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, true
	}
	return false, false
}
