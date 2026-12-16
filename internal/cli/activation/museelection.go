package activation

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Muse has two model-call lanes: its own telemetry export, and the relay when
// Muse's model calls reach it through the system PAC. The relay arm is
// evidence-based, exactly as Codex's is (relayProxyStatus): it is routed only
// once the committed system-PAC record lists Muse AND the relay has attributed
// a Muse model call under that activation, because a Muse that ignores the PAC
// or rejects the relay's CA would otherwise silence its telemetry for calls
// the relay never sees. When it is routed the relay, which observes real
// bytes, outranks telemetry, which stands by.
//
// Unlike Codex, the relay arm reads nothing from Muse's settings: Muse's model
// host (api.meta.ai) is not something those settings move, so there is no
// host check, and an unreadable settings file cannot undo evidence the relay
// already holds. What the telemetry arm still decides is whether the export is
// pointed at this receiver at all, because a receiver that elected itself for
// an export that goes to Meta's own destinations would claim to record calls
// it never sees.

// museName is the provider name the activation record and the host table
// both use for Muse.
const museName = "muse"

// ResolveMuseProxy evaluates Muse's relay arm (see relayProxyStatus). An empty
// pacRecordPath is a unit that was never given one: not routed, quietly.
func ResolveMuseProxy(pacRecordPath, observedMarkerPath string) CodexProxyStatus {
	return relayProxyStatus(museName, "Muse", pacRecordPath, observedMarkerPath, nil)
}

// MarkMuseProxyObserved records, durably, that the relay has attributed a
// Muse model call under the CURRENT committed activation; see
// MarkCodexProxyObserved, whose rules it shares.
func MarkMuseProxyObserved(pacRecordPath, markerPath string) (bool, error) {
	return markProxyObserved(museName, pacRecordPath, markerPath)
}

// museTelemetryDoc binds only the one object this reader needs; every other
// key in settings.json is unread here, and the writer (internal/adapters/muse)
// owns touching it.
type museTelemetryDoc struct {
	Telemetry json.RawMessage `json:"telemetry"`
}

type museTelemetryObject struct {
	Enabled     *bool  `json:"enabled"`
	Destination string `json:"destination"`
	Endpoint    string `json:"endpoint"`
}

// museDestinationExternal is the value of telemetry.destination that sends
// Muse's export to telemetry.endpoint instead of Meta's own destinations.
const museDestinationExternal = "external"

// ResolveMuseElection decides Muse's producer, the same way ResolveElection
// and ResolveCodexElection do for their tools: the relay when its arm is
// routed (ResolveMuseProxy, from pacRecordPath and observedMarkerPath), else
// telemetry when Muse's settings.json exports to the receiver. Both daemons
// resolve it from the same record and marker, so exactly one of them records
// a given call.
//
// receiverAddr is the host:port of the receiver asking (its own --addr): the
// endpoint must point there, not merely at some loopback port. An empty
// receiverAddr checks loopback alone, which is what the relay, which does not
// know the receiver's address, asks.
//
// An absent settings file routes no telemetry, quietly; a file that cannot be
// read says so in SettingsProblem, which is not the same as no lane being
// routed. A routed relay arm is decided without the settings file.
func ResolveMuseElection(settingsPath, receiverAddr, pacRecordPath, observedMarkerPath string) Election {
	tel := resolveMuseTelemetry(settingsPath, receiverAddr)
	if !ResolveMuseProxy(pacRecordPath, observedMarkerPath).Routed {
		return tel
	}
	routed := []Lane{LaneTransport}
	if tel.Elected == LaneTelemetry {
		routed = append(routed, LaneTelemetry)
	}
	e := Election{Elected: LaneTransport, Routed: routed, Candidates: routed}
	if len(routed) == 1 {
		e.Reason = "the relay has seen Muse's model calls under the active system PAC; telemetry is not routed (" + tel.Reason + ")"
		return e
	}
	e.Reason = "the relay has seen Muse's model calls under the active system PAC and observes real bytes, so it outranks telemetry, which stands by"
	return e
}

// resolveMuseTelemetry is the telemetry arm: whether Muse's own export is
// pointed at the receiver at receiverAddr.
func resolveMuseTelemetry(settingsPath, receiverAddr string) Election {
	problem := func(msg string) Election {
		return Election{SettingsProblem: msg, Reason: msg + ", so no lane can be elected"}
	}
	notRouted := func(format string, args ...any) Election {
		return Election{Reason: fmt.Sprintf(format, args...)}
	}
	switch {
	case settingsPath == "":
		return problem("Muse's settings.json path could not be resolved at all")
	case !filepath.IsAbs(settingsPath):
		return problem(fmt.Sprintf("Muse's settings.json path %q is not absolute, so it resolves against "+
			"whatever working directory this process has; a daemon's is not the developer's home", settingsPath))
	}
	raw, err := os.ReadFile(settingsPath)
	switch {
	case os.IsNotExist(err):
		return notRouted("Muse's settings.json does not exist, so Muse exports nothing to this receiver")
	case err != nil:
		return problem(fmt.Sprintf("Muse's settings.json at %s could not be read: %v", settingsPath, err))
	}
	var doc museTelemetryDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return problem(fmt.Sprintf("Muse's settings.json at %s could not be read: %v", settingsPath, err))
	}
	var t museTelemetryObject
	if len(doc.Telemetry) == 0 || json.Unmarshal(doc.Telemetry, &t) != nil {
		return notRouted("Muse's settings.json has no telemetry block, so Muse exports to its own destinations")
	}
	switch {
	case t.Enabled == nil || !*t.Enabled:
		return notRouted("Muse's telemetry.enabled is not true, so Muse exports nothing")
	case t.Destination != museDestinationExternal:
		return notRouted("Muse's telemetry.destination is %q, not %q, so its export goes to its own "+
			"destinations and not to telemetry.endpoint", t.Destination, museDestinationExternal)
	case !isLoopbackURL(t.Endpoint):
		return notRouted("Muse's telemetry.endpoint %q is not a loopback URL, so the export does not reach "+
			"this machine's receiver", t.Endpoint)
	case !endpointIsReceiver(t.Endpoint, receiverAddr):
		return notRouted("Muse's telemetry.endpoint %q is not this receiver (%s)", t.Endpoint, receiverAddr)
	}
	return Election{
		Elected:    LaneTelemetry,
		Routed:     []Lane{LaneTelemetry},
		Candidates: []Lane{LaneTelemetry},
		Reason:     "Muse's own export is pointed at this receiver, and the relay has not taken over Muse's model calls",
	}
}

// endpointIsReceiver compares ports: the host is already known to be loopback
// on both sides, and localhost and 127.0.0.1 are the same machine.
func endpointIsReceiver(endpoint, receiverAddr string) bool {
	if receiverAddr == "" {
		return true
	}
	_, want, err := net.SplitHostPort(receiverAddr)
	if err != nil {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	got := u.Port()
	if got == "" {
		got = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return got == want
}
