package laneservice

import (
	"strconv"
	"strings"
)

var grace = strconv.Itoa(StopTimeout) + "s"

// Two spellings, because the platforms do not share a convention: a reverse-
// DNS launchd label and a hyphenated systemd unit.
const (
	GatewayLabel       = "ai.openbox.gateway"
	GatewaySystemdName = "openbox-gateway"
	TelemetryLabel     = "ai.openbox.telemetry"
)

// Gateway is the loopback base-URL relay.
func Gateway(addr, upstream, settingsPath string, verbose bool) Spec {
	args := []Arg{
		Literal("gateway"),
		Literal("--addr"), Value(addr),
		Literal("--upstream"), Value(upstream),
		Literal("--shutdown-grace"), Literal(grace),
	}
	args = withSettings(args, settingsPath)
	return Spec{
		Label:              GatewayLabel,
		SystemdName:        GatewaySystemdName,
		DisplayName:        "OpenBox local gateway",
		ServiceDescription: "Relays model calls through OpenBox for governance.",
		UnitDescription:    "OpenBox local gateway (model-call governance)",
		LogFile:            "gateway.log",
		Args:               withVerbose(args, verbose),
	}
}

// Telemetry is the local OTLP receiver (activity-id namespace `:otel:`).
func Telemetry(addr, settingsPath string, verbose bool) Spec {
	args := []Arg{
		Literal("telemetry"),
		Literal("--addr"), Value(addr),
		Literal("--shutdown-grace"), Literal(grace),
	}
	args = withSettings(args, settingsPath)
	return Spec{
		Label:              TelemetryLabel,
		SystemdName:        "openbox-telemetry",
		DisplayName:        "OpenBox telemetry receiver",
		ServiceDescription: "Receives the developer tool's own OTLP exports for governance.",
		UnitDescription:    "OpenBox telemetry receiver (model-call observation)",
		LogFile:            "telemetry.log",
		Args:               withVerbose(args, verbose),
	}
}

// Transport is the in-path CONNECT/TLS relay (activity-id namespace `:proxy:`).
func Transport(addr, settingsPath string, verbose bool) Spec {
	args := []Arg{
		Literal("transport"),
		Literal("--addr"), Value(addr),
		Literal("--shutdown-grace"), Literal(grace),
	}
	args = withSettings(args, settingsPath)
	return Spec{
		Label:              "ai.openbox.transport",
		SystemdName:        "openbox-transport",
		DisplayName:        "OpenBox transport relay",
		ServiceDescription: "Relays model calls in-path through OpenBox for governance.",
		UnitDescription:    "OpenBox transport relay (in-path model-call observation)",
		LogFile:            "transport.log",
		Args:               withVerbose(args, verbose),
	}
}

// ScannerLabel is the safety scanner lane's launchd label.
const ScannerLabel = "ai.openbox.scanner"

// Scanner is the resident safety scanner: it evaluates the Agent Threat Rules
// in Monitor behind a same-user unix socket. The socket and the safety
// directory are written into the unit, because a daemon has no $HOME.
func Scanner(socketPath, safetyDir string, verbose bool) Spec {
	args := []Arg{
		Literal("scanner"),
		Literal("--socket"), Value(socketPath),
		Literal("--safety-dir"), Value(safetyDir),
		Literal("--shutdown-grace"), Literal(grace),
	}
	return Spec{
		Label:              ScannerLabel,
		SystemdName:        "openbox-scanner",
		DisplayName:        "OpenBox safety scanner",
		ServiceDescription: "Scans agent content for known attack patterns, in Monitor, on this device.",
		UnitDescription:    "OpenBox safety scanner (local Agent Threat Rules scan)",
		LogFile:            "scanner.log",
		Args:               withVerbose(args, verbose),
	}
}

// ResourcesLabel is the resource lane's launchd label.
const ResourcesLabel = "ai.openbox.resources"

// Resources is the resident resource lane: it watches memory and the heavy
// work coding agents start (containers, builds, simulators, dev servers) and
// answers the hooks and the desktop on a same-user unix socket in dir. The
// directory is written into the unit, because a daemon has no $HOME. macOS
// and Linux only; Windows is refused like every other lane.
func Resources(dir string, verbose bool) Spec {
	args := []Arg{
		Literal("resources"), Literal("serve"),
		Literal("--dir"), Value(dir),
		Literal("--shutdown-grace"), Literal(grace),
	}
	return Spec{
		Label:              ResourcesLabel,
		SystemdName:        "openbox-resources",
		DisplayName:        "OpenBox resource lane",
		ServiceDescription: "Watches memory and the heavy work coding agents start, on this device.",
		UnitDescription:    "OpenBox resource lane (memory and agent workload, on this device)",
		LogFile:            "resources.log",
		Args:               withVerbose(args, verbose),
	}
}

// VerboseFlag is the one spelling, referenced by every Spec above and by the
// test that holds them together.
const VerboseFlag = "--verbose"

// SettingsFlag carries the settings path INTO the unit at install time, because
// a daemon cannot re-derive it: launchd gives it no HOME.
const SettingsFlag = "--settings"

// CodexSettingsFlag carries Codex's config.toml path into the unit, the
// second settings surface the telemetry lane needs once it serves two tools
// from one receiver. Empty is omitted, the same as SettingsFlag: a machine
// with no Codex install yet carries none.
const CodexSettingsFlag = "--codex-settings"

func withSettings(args []Arg, settingsPath string) []Arg {
	if settingsPath == "" {
		return args
	}
	return append(args, Literal(SettingsFlag), Value(settingsPath))
}

// WithCodexSettings returns a copy of s whose Args carry Codex's config.toml
// path, appended after whatever WithEnv/withVerbose already built. A caller
// building a lane for a machine that has not configured Codex yet passes ""
// and gets s back unchanged, matching SettingsFlag's own empty-is-omitted rule.
func (s Spec) WithCodexSettings(configPath string) Spec {
	if configPath == "" {
		return s
	}
	return s.withFlag(CodexSettingsFlag, configPath)
}

// MuseSettingsFlag carries Muse's settings.json path into the telemetry unit,
// the third settings surface one receiver serves, and into the transport unit
// when Muse is among the relay's providers. Muse's election reads its
// telemetry block from it per record, and a daemon has no $HOME to derive it
// from. Empty is omitted, like every other optional path flag.
const MuseSettingsFlag = "--muse-settings"

// WithMuseSettings returns a copy of s whose Args carry Muse's settings.json
// path, the same trailing-optional-flag shape WithCodexSettings uses.
func (s Spec) WithMuseSettings(settingsPath string) Spec {
	if settingsPath == "" {
		return s
	}
	return s.withFlag(MuseSettingsFlag, settingsPath)
}

// MuseSessionsFlag carries the absolute path of Muse's sessions directory into
// the telemetry unit. The daemon reads a model call's reply from the journals
// under it, and has no $HOME to derive it from. Empty is omitted: without the
// flag the daemon reads no Muse content.
const MuseSessionsFlag = "--muse-sessions"

// WithMuseSessions returns a copy of s whose Args carry Muse's sessions
// directory, the same trailing-optional-flag shape WithMuseSettings uses.
func (s Spec) WithMuseSessions(sessionsDir string) Spec {
	if sessionsDir == "" {
		return s
	}
	return s.withFlag(MuseSessionsFlag, sessionsDir)
}

// CodexSessionsFlag carries the absolute path of Codex's sessions directory
// (<CODEX_HOME>/sessions) into the telemetry unit. The daemon reads a model
// call's request and response from the rollout under it, and has no $HOME to
// derive it from. Empty is omitted: without the flag the daemon reads no Codex
// content.
const CodexSessionsFlag = "--codex-sessions"

// WithCodexSessions returns a copy of s whose Args carry Codex's sessions
// directory, the same trailing-optional-flag shape WithMuseSessions uses.
func (s Spec) WithCodexSessions(sessionsDir string) Spec {
	if sessionsDir == "" {
		return s
	}
	return s.withFlag(CodexSessionsFlag, sessionsDir)
}

// PACRecordFlag carries the absolute path of the activation record (which
// holds the system-PAC entry) into a lane unit. Both daemons resolve Codex's
// and Muse's elections from it per call, and a daemon has no $HOME to derive
// it from.
// Empty is omitted, like every other optional path flag.
const PACRecordFlag = "--pac-record"

// WithPACRecord returns a copy of s whose Args carry the activation record's
// path, the same trailing-optional-flag shape WithCodexSettings uses.
func (s Spec) WithPACRecord(recordPath string) Spec {
	if recordPath == "" {
		return s
	}
	return s.withFlag(PACRecordFlag, recordPath)
}

// ProvidersFlag carries the transport lane's provider union into the unit,
// mirroring transport.Config.Providers' own nil/empty distinction: a caller
// passing nil gets s back with its Args untouched (today's default, unit
// args byte-identical for every existing test), and one passing a non-nil,
// possibly zero-length, slice gets an explicit --providers value -- "" for
// zero providers, so a machine that uninstalled every governed tool starts a
// lane that intercepts nothing rather than falling back to claude-code.
const ProvidersFlag = "--providers"

// WithProviders returns a copy of s whose unit carries the provider union as
// a comma-separated value, appended after whatever WithEnv/withVerbose
// already built -- the same shape WithCodexSettings uses for its own
// optional trailing flag.
func (s Spec) WithProviders(providers []string) Spec {
	if providers == nil {
		return s
	}
	return s.withFlag(ProvidersFlag, strings.Join(providers, ","))
}

// withFlag returns a copy of s with one trailing `flag value` pair appended
// after whatever Args already holds, never aliasing s's own backing array.
func (s Spec) withFlag(flag, value string) Spec {
	args := make([]Arg, len(s.Args), len(s.Args)+2)
	copy(args, s.Args)
	s.Args = append(args, Literal(flag), Value(value))
	return s
}

func withVerbose(args []Arg, verbose bool) []Arg {
	if !verbose {
		return args
	}
	return append(args, Literal(VerboseFlag))
}
