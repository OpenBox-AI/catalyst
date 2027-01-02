package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewaycheck"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/managed"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

func (a *app) runDoctor(args []string) int {
	fs := a.newFlagSet("doctor")
	asJSON := fs.Bool("json", false, "print every finding, and the fix for each one that has one, as JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *asJSON {
		return a.runDoctorJSON()
	}
	return a.runDoctorReport()
}

// captureOffWarning is what turning content capture off costs an organization.
const captureOffWarning = "organization policies that read command text or file content can no longer check this tool's actions. " +
	"Those actions reach OpenBox marked content_withheld, and only a policy that looks for the mark holds them. Ask your administrator first."

// cloudToolsWithoutCapture are the installed organization-mode tools whose
// events carry no content.
func cloudToolsWithoutCapture() (out []string) {
	for _, tool := range installedTools() {
		mode, err := devconfig.ResolveModeFor(tool)
		if err != nil || mode != devconfig.ModeCloud {
			continue
		}
		if capture, err := devconfig.ResolveContentCaptureFor(tool); err == nil && !capture {
			out = append(out, tool)
		}
	}
	return out
}

// runDoctorReport is the human report; in JSON mode its rows are collected
// as findings instead of read.
func (a *app) runDoctorReport() int {
	// Every line doctor prints is a finding the trace should hold, including
	// the rows with no structured record of their own.
	tee := &doctorOutputTee{w: a.stdout}
	a.stdout = tee
	defer func() { tee.flush(); a.stdout = tee.w }()

	p := devconfig.EffectivePosture()
	// A standalone install has no OpenBox server, so every row about one
	// (login, reachability, gateway and telemetry lanes, spool, org rules)
	// is left out and the standalone section reports what decides instead.
	standalone := doctorStandalone()
	fmt.Fprintf(a.stdout, "OpenBox developer-runtime posture\n\n")

	fmt.Fprintf(a.stdout, "Identity\n")
	a.reportIdentities()

	fmt.Fprintf(a.stdout, "Approvals (what an agent could still forge here)\n")
	a.reportApprovalLimits()
	// The JSON report carries this as a finding with its fix instead.
	if a.doctor == nil && len(installedTools()) > 0 {
		if reason := jevKeyProblem(); reason != "" {
			a.wrapRow("Jev", "OFF: %s %s (%s)", jevOffSummary, jevOffFix, reason)
		}
	}

	fmt.Fprintf(a.stdout, "Posture (what decides a call on this machine)\n")
	flags := p.Flags()
	names := make([]string, 0, len(flags))
	width := 0
	allDefault := true
	for n := range flags {
		names = append(names, n)
		if len(n) > width {
			width = len(n) // derived, so a longer flag name cannot break the column
		}
		if devconfig.Source(p.ConfigSource[n]) != devconfig.SourceDefault {
			allDefault = false
		}
	}
	sort.Strings(names)
	// A machine nobody has touched is the common case, and eight rows saying
	// "from default" is eight rows of nothing. The moment one value comes from
	// anywhere else, every row is worth reading: which one moved, and from
	// where, is the whole question.
	if allDefault {
		var on, off []string
		for _, n := range names {
			if flags[n] {
				on = append(on, n)
				continue
			}
			off = append(off, n)
		}
		a.wrapRow("defaults", "ON %s", strings.Join(on, ", "))
		a.wrapRow("", "OFF %s", strings.Join(off, ", "))
	} else {
		for _, n := range names {
			source := p.ConfigSource[n]
			note := ""
			switch devconfig.Source(source) {
			case devconfig.SourceManaged:
				note = "  (org mandate; not overridable here)"
			case devconfig.SourceManagedDefault:
				note = "  (org default; overridable)"
			}
			fmt.Fprintf(a.stdout, "  %-*s %-5v  from %s%s\n", width, n, flags[n], source, note)
		}
	}

	m := devconfig.Managed()
	switch {
	case !m.Present:
		a.row("managed", "%s", m.Path)
		a.row("", "absent; every setting above is developer-controlled")
	case !m.Readable:
		a.row("managed", "%s", m.Path)
		a.row("", "PRESENT BUT UNREADABLE; this machine is meant to be managed and is not.")
		fmt.Fprintf(a.stdout, "    Until it is fixed, cloud mode and every governance switch are locked at their\n")
		fmt.Fprintf(a.stdout, "    strictest values. Fix the file (check its permissions and that it is valid JSON).\n")
	default:
		a.row("managed", "%s: active", m.Path)
		if len(m.Locked) == 0 {
			fmt.Fprintf(a.stdout, "    locked: (none); values act as org defaults the developer may override\n")
		} else {
			fmt.Fprintf(a.stdout, "    locked: %v\n", m.Locked)
		}
		if len(m.UnknownKeys) > 0 {
			fmt.Fprintf(a.stdout, "    WARNING: unrecognized keys, ignored: %v\n", m.UnknownKeys)
			fmt.Fprintf(a.stdout, "      They set nothing. Check the spelling against dev.json's field\n")
			fmt.Fprintf(a.stdout, "      names; an org that misspells a field believes it mandated something.\n")
		}
		if len(m.UnknownLocked) > 0 {
			fmt.Fprintf(a.stdout, "    WARNING: locked names no setting recognizes: %v; these lock NOTHING.\n", m.UnknownLocked)
			fmt.Fprintf(a.stdout, "      Check the spelling against the dev.json field names; a typo here is a\n")
			fmt.Fprintf(a.stdout, "      mandate the org believes is in force and is not.\n")
		}
	}

	a.reportLoosening()

	if standalone {
		a.row("decided by", "this machine (standalone: your rule files and the safety check; no OpenBox server)")
	} else {
		a.row("decided by", "%s", orUnset(p.DecisionAuthority))
		a.row("if offline", "%s", orUnset(p.FailurePolicy))
		a.row("", "gated calls are DENIED and the run halts when OpenBox cannot record an event")
		if tools := cloudToolsWithoutCapture(); len(tools) > 0 {
			a.wrapRow("", "WARNING: content capture is off for %s, so an organization policy that reads command text or file content "+
				"may never match there. Rules on this machine still see the action", strings.Join(tools, ", "))
		}
	}
	a.row("last verdict", "%s", lastDecisionSummary())

	a.reportHaltedRuns()

	denials, denialsUnreadable := recentConfigDenials(5)
	switch {
	case denialsUnreadable:
		a.row("denials", "(unreadable)")
	case len(denials) == 0:
		a.row("denials", "none recorded")
	default:
		a.row("denials", "%d recent config change(s) denied, most recent first:", len(denials))
		for _, d := range denials {
			a.row("", "%s", d)
		}
	}

	if !standalone {
		a.reportReachability()
	}
	for _, prov := range []managed.Provider{managed.ProviderClaudeCode, managed.ProviderCodex} {
		// The provider goes in the value: "claude-code cfg" is longer than the
		// label column, and a row that breaks the column to say one word is a
		// worse trade than a slightly longer value.
		a.row("provider cfg", "%s: %s", prov, managed.ProviderState(prov))
	}

	a.reportHookRegistration()

	if !standalone {
		a.reportGateway()
		a.reportLanes()
	}
	a.reportSystemPAC()
	a.reportBackupExclusion()
	a.reportStoreSize()
	if runtime.GOOS == "windows" {
		if root, err := devconfig.Home(); err == nil {
			a.row("storage schedule", "%s", windowsStorageSchedule(a.homeDir(), root))
		}
	}
	a.reportSetAsideIndex()
	a.reportCoverage()
	if !standalone {
		a.reportSpool()
	}
	a.reportMuse()
	a.reportLMS()
	a.reportLocalScorer()
	if !standalone {
		a.reportOrgConstraints()
		a.reportCloudSafety()
	}
	a.reportStandalone()

	fmt.Fprintf(a.stdout, "\nOnly `managed` values prove anything: `user` and `env` can be changed by\n")
	fmt.Fprintf(a.stdout, "whoever runs this command, and only a deployed provider config survives a\n")
	fmt.Fprintf(a.stdout, "developer who does not want it.\n")
	if releaseKeyBroken() {
		fmt.Fprintf(a.stdout, "\nFAIL: this is a release build, but it embeds the development block-list signing key.\n")
		fmt.Fprintf(a.stdout, "Its block list and check catalogue are not release-signed. Reinstall from an official release.\n")
		return exitError
	}
	return exitOK
}

// reportStoreSize warns when the local store is past its soft limit, or its
// size cannot be read. Nothing is deleted for size, so a store under the
// limit needs no row.
func (a *app) reportStoreSize() {
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	r := storeRetention(home, time.Now(), devconfig.RetentionDays())
	switch r.SizePressure {
	case "over_budget":
		a.rowSeverity("warn")
		a.wrapRow("local store", "WARNING: %s", storeSoftLimitWarning(r))
	case "unknown":
		a.rowSeverity("warn")
		a.row("local store", "size unknown: %s could not be read", readindex.Path(home))
	}
}

// reportSetAsideIndex names an older read index the store could not adopt
// because the file did not read (readindex sets it aside so the store can
// open). Its review history is not in the store; the file is kept only for
// whoever wants to recover it.
func (a *app) reportSetAsideIndex() {
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	for _, p := range readindex.UnreadableLegacyIndexes(home) {
		a.rowSeverity("warn")
		a.wrapRow("local store", "an older index could not be read and was set aside as %s; its review history is not in the store. Delete the file once nothing needs recovering from it.", p)
	}
}

func orUnset(s string) string {
	if s == "" {
		return "(unset)"
	}
	return s
}

// enforcementTail is the newest n records of the enforcement sink, oldest
// first, from the store. The store holds only lines that decode and carry a
// time, so a corrupt line is no record at all.
func enforcementTail(n int) ([][]byte, error) {
	var lines [][]byte
	err := withStore(readindex.IngestIfStale, func(db *readindex.DB) error {
		var err error
		lines, err = db.NewestEnforcementLines(n)
		return err
	})
	return lines, err
}

// lastDecisionSummary is the newest enforcement record's decision. A WARN
// record lists warnings a call went on with, not a decision, so it is passed
// over. "(unreadable)" means the store could not be read.
func lastDecisionSummary() string {
	lines, err := enforcementTail(lastDecisionScanLines)
	if err != nil {
		return "(unreadable)"
	}
	for i := len(lines) - 1; i >= 0; i-- {
		var rec struct {
			PolicyID string `json:"policy_id"`
			Source   string `json:"source"`
			Verdict  string `json:"verdict"`
		}
		if json.Unmarshal(lines[i], &rec) != nil {
			return "(unreadable)"
		}
		if rec.Verdict == hookflow.EnforcementVerdictWarn {
			continue
		}
		if rec.PolicyID == "" {
			return fmt.Sprintf("%s via %s; NO policy decided this call", orUnset(rec.Verdict), orUnset(rec.Source))
		}
		return fmt.Sprintf("policy %s (%s via %s)", rec.PolicyID, orUnset(rec.Verdict), orUnset(rec.Source))
	}
	if len(lines) == lastDecisionScanLines {
		// Older records exist past the warnings this looked through.
		return fmt.Sprintf("(none in the last %d records)", lastDecisionScanLines)
	}
	return "(none recorded)"
}

// lastDecisionScanLines bounds how far back lastDecisionSummary looks past
// WARN records for the newest decision.
const lastDecisionScanLines = 64

// configDenialToolKind matches configToolKind in
// internal/adapters/claude-code/configgate.go. Duplicated, not imported: this
// package cannot reach that adapter's unexported constant, and the value is a
// stable wire field already written to the shared enforcements.jsonl sink.
const configDenialToolKind = "config"

// configDenialScanLines bounds how many of the newest enforcement records
// recentConfigDenials walks back through to find tool_kind=="config" ones; a
// denial further back is not recent.
const configDenialScanLines = 4096

// recentConfigDenials reports the last n config-change denials from the same
// enforcement tail lastDecisionSummary reads: one sink, two readers.
// unreadable is set when the store could not be read, so the caller prints
// "(unreadable)" only then and "none recorded" for a sink with no denials.
func recentConfigDenials(n int) (out []string, unreadable bool) {
	raw, err := enforcementTail(configDenialScanLines)
	if err != nil {
		return nil, true
	}
	for i := len(raw) - 1; i >= 0 && len(out) < n; i-- {
		var rec struct {
			Timestamp       string `json:"ts"`
			ToolKind        string `json:"tool_kind"`
			AppliedDecision string `json:"applied_decision"`
			PolicyID        string `json:"policy_id"`
			Reason          string `json:"reason"`
		}
		if json.Unmarshal(raw[i], &rec) != nil {
			continue
		}
		// A change the gate let proceed is recorded too, with no applied
		// decision: only a change something actually refused is a denial.
		if rec.ToolKind != configDenialToolKind || rec.AppliedDecision == "" {
			continue
		}
		out = append(out, fmt.Sprintf("%s  %s (policy %s): %s",
			rec.Timestamp, orUnset(rec.AppliedDecision), orUnset(rec.PolicyID), rec.Reason))
	}
	return out, false
}

func withPresence(path string) string {
	if _, err := os.Stat(path); err == nil {
		return path + "  (present)"
	}
	return path + "  (absent)"
}

// reportIdentities prints one row per store: the org config, which carries the
// coordinates every tool shares, and then each governed tool's own.
//
// This is the answer to "why did governance stop". A tool with no store is
// governing nothing, silently, and the only in-product place that says so is
// here -- so an absent row names the command that fixes it rather than just
// reporting a missing file.
//
// It reads through the explicit per-tool accessors and never binds. A bind
// held across these reads would be the one way every row could report the
// first tool's identity, and the differing DIDs are what would stop showing
// it.
func (a *app) reportIdentities() {
	var orgCfg devconfig.DevConfig
	orgPath, err := devconfig.DevConfigPathFor("")
	if err == nil {
		orgCfg, _ = devconfig.Load(orgPath)
		a.row("org", "%s  (URLs; no agent identity)", withPresence(orgPath))
	}
	standalone := doctorStandalone()
	if !standalone {
		a.reportLogin()
	}
	for _, name := range provider.Supported() {
		cfgPath, err := devconfig.DevConfigPathFor(name)
		if err != nil {
			a.row(name, "unreadable: %v", err)
			continue
		}
		cfg, _ := devconfig.Load(cfgPath)
		// Legacy first, and unconditional on whatever else the store carries:
		// resolveCredentialsFrom refuses a legacy store outright (ErrLegacyStore)
		// before it ever looks at AgentID, so a store that somehow holds both a
		// legacy marker and a v3 agent id is one this binary still cannot speak
		// for. Reporting the v3 row instead would tell an operator hooks are
		// working when they are not.
		switch ls, lsErr := devconfig.LegacyStoreFor(name); {
		case lsErr == nil && ls.Legacy:
			a.reportLegacyIdentity(name, cfgPath, ls)
			traceDoctorFinding("identity:"+name, "legacy", "pre-IAMv3 identity; hooks send nothing")
		case cfg.AgentID != "" && cfg.IdentityMethod == devconfig.IdentityMethodKeycloakWorkload:
			a.reportV3Identity(name, cfgPath, cfg)
			a.reportURLDrift(name, orgCfg, cfg)
			traceDoctorFinding("identity:"+name, "governed", "agent "+cfg.AgentID+" (keycloak_workload)")
		case cfg.AgentID != "" && cfg.Mode == devconfig.ModeStandalone:
			a.row(name, "%s", withPresence(cfgPath))
			a.row("", "standalone; local agent %s, never registered", cfg.AgentID)
			traceDoctorFinding("identity:"+name, "standalone", "local agent "+cfg.AgentID)
		case standalone:
			a.rowSeverity("info")
			a.row(name, "%s", withPresence(cfgPath))
			a.row("", "not set up; run `openbox init --provider %s --standalone`", name)
			traceDoctorFinding("identity:"+name, "ungoverned", cfgPath+": no agent")
		default:
			a.rowSeverity("info")
			a.row(name, "%s", withPresence(cfgPath))
			a.row("", "no agent; governing nothing. Run `openbox init --provider %s`", name)
			traceDoctorFinding("identity:"+name, "ungoverned", cfgPath+": no agent")
		}
	}
	a.reportIdentitySource()
	fmt.Fprintln(a.stdout)
}

// reportLogin checks the saved login against its deployment locally: never its
// value, a mask of it, or a trace of it, and without calling the identity
// provider -- a report must not spend or rotate the login it describes.
func (a *app) reportLogin() {
	d, err := devconfig.CurrentDeployment()
	if err != nil {
		a.row("login", "deployment unavailable: %v", err)
		return
	}
	d, refresh, err := devconfig.LoginFor(d.Backend, d.Organization)
	alias := d.Organization
	switch {
	case err != nil:
		a.row("login", "unavailable: %v", err)
	case refresh != "" && alias != "":
		a.row("login", "saved for %s  (used by `openbox init`; %s, enrols developer agents only)", alias, credentialStorage())
	case refresh != "":
		a.row("login", "saved, but no organization is configured; run openbox auth")
	default:
		a.row("login", "not logged in; run openbox auth")
	}
}

// reportLegacyIdentity is the loud path for a store this binary cannot speak
// for at all (devconfig.ErrLegacyStore): the mapper drops every event, so this
// is the only place in the product that says so, and it says it once per
// legacy tool, in wording the tests pin.
func (a *app) reportLegacyIdentity(name, cfgPath string, ls devconfig.LegacyStore) {
	reasons := "no reason recorded"
	if len(ls.Reasons) > 0 {
		reasons = strings.Join(ls.Reasons, "; ")
	}
	a.row(name, "%s", cfgPath)
	a.wrapRow("", "LEGACY (pre-IAMv3) identity: hooks send nothing and deny its tool calls. %s. Run `openbox init "+
		"--provider %s` (if the old agent's name is taken it registers under a suffixed name, "+
		"and events queued under the old identity are discarded)", reasons, name)
}

// reportV3Identity is the healthy row for a keycloak_workload store: the
// coordinate (agent id), the attribution label derived from it -- labelled
// "(derived)" everywhere it appears, never "DID", since a workload agent has
// no developer_did on the backend at all -- the registered key's public
// thumbprint, and the cached-token state. Nothing here ever reads or prints a
// secret value into the output. Cache metadata must match this identity.
func (a *app) reportV3Identity(name, cfgPath string, cfg devconfig.DevConfig) {
	did, err := devconfig.AttributionDIDFor(cfg.AgentID)
	if err != nil {
		a.row(name, "%s  agent %s (keycloak_workload); could not derive its attribution label: %v", cfgPath, cfg.AgentID, err)
		return
	}
	a.row(name, "%s  agent %s (keycloak_workload), attribution %s (derived)", cfgPath, cfg.AgentID, did)

	creds, err := devconfig.ResolveCredentialsFor(name)
	if err != nil {
		a.row("", "key kid: unavailable; %v", err)
		return
	}
	kid, err := workloadKeyKid(creds.WorkloadPrivateKey)
	if err != nil {
		a.row("", "key kid: unavailable; %v", err)
		return
	} else {
		a.row("", "key kid %s", kid)
	}

	binding := workloadauth.CacheBinding(creds.BaseURL, creds.APIKey, kid)
	a.row("", "token cache: %s", tokenCacheState(creds.TokenCachePath, time.Now(), binding, kid))
}

// workloadKeyKid parses one tool's registered workload signing key -- from its
// .env, the env override, either -- and returns the public half's RFC 7638
// thumbprint, the same kid value the backend holds. The private key itself is
// parsed only long enough to reach its PublicKey field and is never returned,
// logged, or otherwise retained.
func workloadKeyKid(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("no %s configured", devconfig.EnvWorkloadPrivateKey)
	}
	key, err := workloadauth.ParsePrivateKey(raw)
	if err != nil {
		return "", err
	}
	return workloadauth.Thumbprint(&key.PublicKey)
}

// Decode only non-secret metadata. Old and foreign records cannot be reused.
type tokenCacheEntry struct {
	ExpiresAt     time.Time `json:"expires_at"`
	Binding       string    `json:"binding"`
	KeyThumbprint string    `json:"key_thumbprint"`
}

// tokenCacheState answers absent | valid for Ns | expired Ns ago | unreadable
// for one tool's workload-token cache, checking its binding first. A missing
// file is "absent"; anything else this cannot parse -- corrupt JSON, a
// permission error -- is "unreadable", since a cache is never load-bearing for
// correctness (workloadauth.FileCache treats both the same way on the read
// path this call is never sent to). A zero expires_at (a negative-cache-only
// entry, with no live token) reads as "absent": there is no bearer to report
// on.
func tokenCacheState(path string, now time.Time, binding, kid string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "absent"
		}
		return "unreadable (ignored; the next call re-authenticates)"
	}
	var entry tokenCacheEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return "unreadable (ignored; the next call re-authenticates)"
	}
	if entry.ExpiresAt.IsZero() {
		return "absent"
	}
	if entry.Binding != binding || entry.KeyThumbprint != kid {
		return "ignored (unbound or different deployment or identity)"
	}
	if now.Before(entry.ExpiresAt) {
		return fmt.Sprintf("valid for %ds", int(entry.ExpiresAt.Sub(now).Seconds()))
	}
	return fmt.Sprintf("expired %ds ago", int(now.Sub(entry.ExpiresAt).Seconds()))
}

// An exported URL alone cannot hide a mismatch in a stored deployment.
func (a *app) reportURLDrift(name string, org, tool devconfig.DevConfig) {
	actual, err := devconfig.ReportEndpoints(tool)
	if err != nil {
		a.row("", "deployment unavailable: %v", err)
		return
	}
	if actual.Explicit {
		return
	}
	expected, err := devconfig.StoredEndpoints(org)
	if err != nil {
		a.row("", "organization deployment unavailable: %v", err)
		return
	}
	for _, f := range []struct{ label, org, tool string }{
		{"core URL", expected.Core, actual.Core},
		{"backend URL", expected.Backend, actual.Backend},
	} {
		if f.org != f.tool {
			a.row("", "%s differs from org (%s vs %s); confirm with `openbox auth`, then re-run `openbox init --provider %s`", f.label, f.tool, f.org, name)
		}
	}
	if devconfig.RequireEnrollment {
		if _, err := devconfig.ResolveCredentialsFor(name); err != nil {
			a.row("", "deployment unavailable: %v", err)
			return
		}
	}
	a.row("", "Core %s, backend %s", actual.Core, actual.Backend)
}

// retiredIdentityEnvNames are the v1 signing-identity exports: retired
// alongside the DID-based signing path, read by nothing at runtime, and
// reported here only so a developer or an org who set one on purpose learns
// it does nothing rather than assuming it still shadows every file. The last
// two names match devconfig's own (unexported) legacySeedEnvNames.
var retiredIdentityEnvNames = []string{
	devconfig.EnvDID, devconfig.EnvAgentPrivateKey, "OPENBOX_ED25519_SEED", "OPENBOX_SEED",
}

// Only a complete CI identity selects deployment URLs from the environment.
func (a *app) reportIdentitySource() {
	var supplied []string
	for _, name := range []string{devconfig.EnvAPIKeyDirect, devconfig.EnvWorkloadPrivateKey, devconfig.EnvAgentID} {
		if a.getenv(name) != "" {
			supplied = append(supplied, name)
		}
	}
	if len(supplied) == 3 {
		if d, err := devconfig.ReportEndpoints(devconfig.DevConfig{}); err != nil {
			a.row("in effect", "CI deployment unavailable: %v", err)
		} else {
			a.row("in effect", "%s (environment); CI Core %s, backend %s", strings.Join(supplied, ", "), d.Core, d.Backend)
		}
	} else {
		a.row("in effect", "each tool's own files above")
		if len(supplied) > 0 {
			a.row("", "incomplete environment identity (%s); stored enrollment must still verify", strings.Join(supplied, ", "))
		}
		if a.getenv(devconfig.EnvBaseURL) != "" || a.getenv(devconfig.EnvBackendURL) != "" {
			a.row("", "environment URL overrides ignored for stored identities")
		}
	}

	var retired []string
	for _, name := range retiredIdentityEnvNames {
		if a.getenv(name) != "" {
			retired = append(retired, name)
		}
	}
	if len(retired) > 0 {
		a.row("", "%s set but IGNORED (retired with the v1 signing path)", strings.Join(retired, ", "))
	}

	// The organization key is read by nothing now, but it is still a live
	// credential wherever it was left; say where, so it is removed rather than
	// forgotten.
	var where []string
	if a.getenv(devconfig.EnvControlToken) != "" {
		where = append(where, "set")
	}
	if orgEnv, err := devconfig.OrgEnvFilePath(); err == nil {
		if kv, err := devconfig.ParseEnvFile(orgEnv); err == nil && kv[devconfig.EnvControlToken] != "" {
			where = append(where, "stored")
		}
	}
	if len(where) > 0 {
		fmt.Fprintf(a.stdout, "warning: %s is %s but no longer used; `openbox auth` logs you in instead. "+
			"Run it to remove the key from the file, and unset the variable.\n",
			devconfig.EnvControlToken, strings.Join(where, " and "))
		traceDoctorFinding("identity:control-token", "unused", strings.Join(where, " and "))
	}
}

// reportGateway four separate questions, kept separate on purpose.
func (a *app) reportGateway() {
	home := a.homeDir()
	r := gatewaycheck.Inspect(home, claudeManagedSettingsPath(), 750*time.Millisecond, a.getenv)

	// An unconfigured gateway is the expected state since the transport relay
	// superseded it, so it reports in two lines and stops. A machine that has
	// one still gets the whole section below.
	if r.SettingsPath == "" {
		fmt.Fprintf(a.stdout, "\nLocal gateway\n")
		a.row("configured", "no; ANTHROPIC_BASE_URL is not set in any settings file")
		traceDoctorFinding("gateway:configured", "no", "ANTHROPIC_BASE_URL is not set in any settings file")
		a.row("bypass", "%s", map[bool]string{true: "DETECTABLE, not prevented", false: "no exposure found"}[r.BypassCapable])
		// The reason is the whole of that claim, and this is now the common
		// machine, so dropping it would make "DETECTABLE" unreachable. Safe to
		// wrap here, unlike the configured branch: the notes that lead with a
		// settings path are only appended when there IS one.
		for _, note := range r.BypassNotes {
			a.wrapRow("", "- %s", note)
		}
		return
	}

	fmt.Fprintf(a.stdout, "\nLocal gateway (model-call governance)\n")

	{
		a.row("configured", "%s", r.ConfiguredAddr)
		a.row("from", "%s", r.SettingsPath)
		owner := "uid " + strconv.Itoa(r.OwnerUID)
		switch r.OwnerUID {
		case 0:
			owner = "root"
		case -1:
			owner = "unknown (this OS exposes no owner to check)"
		}
		a.row("owned by", "%s", owner)
		a.row("tier", "%s", r.Tier)
		if !r.TargetsGateway {
			a.row("target", "NOT loopback; this machine is pointed at something else")
		}
		if r.Alive {
			a.row("reachable", "yes")
			traceDoctorFinding("gateway:reachable", "yes", r.ConfiguredAddr)
		} else {
			a.row("reachable", "NO; %s", r.AliveErr)
			a.row("", "model calls will FAIL rather than escape, which is the safe")
			a.row("", "direction. Start the gateway: `openbox gateway`")
			traceDoctorFinding("gateway:reachable", "no", fmt.Sprintf("%v", r.AliveErr))
		}
		// So a differing env value is reported as information, never as a fault; the
		// file above is what the tool uses.
		if r.EnvDiffersFromSettings {
			a.row("environment", "ANTHROPIC_BASE_URL=%s is also set here, and DIFFERS", r.EnvValue)
			a.row("", "The settings file above takes precedence for Claude Code, so the")
			a.row("", "file is what the tool uses. Confirm with `/status` in a session.")
		} else if r.EnvValue != "" {
			a.row("environment", "agrees (ANTHROPIC_BASE_URL=%s)", r.EnvValue)
		} else {
			fmt.Fprintf(a.stdout, "  verify with  `/status` in a Claude Code session; it prints the base URL\n")
			a.row("", "actually in force. doctor reads the file, which is the source")
			a.row("", "that wins, but only the session can confirm what it resolved.")
		}
		a.row("log", "%s", gatewayservice.LogPath(home))
	}

	a.row("bypass", "%s", map[bool]string{true: "DETECTABLE, not prevented", false: "no exposure found"}[r.BypassCapable])
	for _, note := range r.BypassNotes {
		// Not wrapped: two of these notes lead with the settings path, and the
		// managed path on macOS ("/Library/Application Support/...") carries a
		// space -- so wrapping would break the path across two lines. A long
		// line is the better failure.
		a.row("", "- %s", note)
	}
}

func (a *app) reportLanes() {
	home := a.homeDir()
	settingsPath := gatewayservice.SettingsPath(home)
	election := activation.ResolveElection(settingsPath)

	fmt.Fprintf(a.stdout, "\nLanes (which one emits model-call turns, and are they up)\n")
	claude := a.claudeCodePresent(settingsPath)
	undecidable := claude && election.SettingsProblem != ""
	switch {
	case !claude:
		// settings.json is Claude Code's election alone. Without Claude Code its
		// verdict says nothing about this machine: Codex and Muse record model
		// calls through lanes they report in their own sections.
		a.row("elected", "no Claude Code settings or system-PAC entry found, so its lane election does not apply here")
		a.row("", "Codex's lanes are reported in the Codex section below; Muse's in the")
		a.row("", "Muse section's `model calls` row.")
	case undecidable:
		a.row("elected", "CANNOT BE DECIDED; %s", election.SettingsProblem)
		a.row("", "This is NOT the same as no lane being routed. Nothing here knows")
		a.row("", "what this machine is configured to do, so treat every lane line")
		a.row("", "below as unverified. They are still printed: whether a unit is")
		a.row("", "installed and whether anything is listening do not come from the")
		a.row("", "settings file, and they are what recovery starts from.")
	case election.Elected == "":
		a.row("", "The lines below are Claude Code's election, read from its settings.json.")
		a.row("elected", "(none); %s", election.Reason)
		a.row("", "No lane emits Claude Code's model-call turns, so its token counts and")
		a.row("", "costs on this machine are ABSENT rather than merely incomplete.")
	default:
		a.row("", "The lines below are Claude Code's election, read from its settings.json.")
		a.row("elected", "%s", election.Elected)
		a.wrapRow("because", "%s", election.Reason)
	}
	for _, lane := range election.Routed {
		if !slices.Contains(election.Candidates, lane) {
			fmt.Fprintf(a.stdout, "  NOT IN PATH  %s is configured but cannot see this machine's model calls -\n", lane)
			a.row("", "ANTHROPIC_BASE_URL sends them somewhere it does not intercept.")
		}
	}

	// The relay is reached only through the system PAC, so it is routed
	// exactly when that record is committed, for whichever tools it lists.
	pacCommitted := false
	if entry, err := activation.LoadSystemEntry(a.homeDir()); err == nil && entry != nil {
		pacCommitted = entry.PACActivated && !entry.Pending && !entry.Failed
	}
	relayConsent := readRelayConsent(a.homeDir())

	// A lane with nothing wrong is one row; a lane with something wrong keeps
	// the whole section it always had. Which means every line printed here is
	// either a coordinate or a problem, and the reader never learns to skip a
	// block because it is usually fine.
	var unhealthy []laneCheck
	for _, lane := range []laneCheck{
		{name: "telemetry", spec: laneservice.Telemetry(telemetry.DefaultAddr, "", false), addr: telemetry.DefaultAddr},
		{name: "transport", spec: laneservice.Transport(transport.DefaultAddr, "", false), addr: transport.DefaultAddr},
	} {
		lane.unit = lane.spec.UnitPath(runtime.GOOS, home)
		lane.routed = slices.Contains(election.Routed, activation.Lane(lane.name))
		lane.inPath = slices.Contains(election.Candidates, activation.Lane(lane.name))
		if lane.name == "telemetry" {
			// settings.json is Claude Code's election alone. Codex and Muse export
			// to this receiver from their own config, straight to it, so a machine
			// where they use it has the lane configured and in path whatever
			// settings.json says.
			lane.usedBy = a.otherTelemetryLaneUsers()
			if len(lane.usedBy) > 0 {
				lane.routed, lane.inPath = true, true
			}
		}
		if lane.name == "transport" {
			// An install from before the PAC-only rule may still route Claude
			// Code here by its env block until its next init removes the keys.
			envRouted := lane.routed
			if relayConsent != relayGranted && !pacCommitted && !envRouted && (lane.unit == "" || !fileExists(lane.unit)) {
				// The relay is the one lane the developer opts into; off is
				// their choice, not a fault.
				a.rowSeverity("info")
				a.row("transport", "off: the relay is not turned on (%s). Hooks and telemetry still record; "+
					"browser and desktop chats are not watched. Turn it on with `openbox relay enable` "+
					"or in the app under Settings, Relay", strings.ReplaceAll(relayConsent, "_", " "))
				traceDoctorFinding("lane:transport", "off", relayConsent)
				continue
			}
			lane.routed = pacCommitted || envRouted
			lane.inPath = pacCommitted || lane.inPath
		}
		lane.listening, _ = portOccupied(lane.addr)
		if lane.name == "telemetry" && lane.listening && telemetryListenerFn(lane.addr) == listenerForeign {
			lane.listening, lane.foreign = false, true
		}
		if !lane.healthy(undecidable) {
			unhealthy = append(unhealthy, lane)
			continue
		}
		state := "routed"
		if election.Elected == activation.Lane(lane.name) {
			state = "routed, ELECTED"
		}
		a.row(lane.name, "listening on %s; %s", lane.addr, state)
		traceDoctorFinding("lane:"+lane.name, "healthy", fmt.Sprintf("listening on %s; %s", lane.addr, state))
	}
	// One line rather than the three it used to take, because it is a standing
	// caveat and not a finding: a lane can be up, routed and elected and still
	// emit nothing, with no developer DID or a posture key off.
	a.note("A reachable lane can still be recording nothing; its log says which.")
	// The one lane coordinate a healthy machine still needs by name: this is
	// the certificate the intercepted handshakes are signed with, and nothing
	// else prints it now that `init` reports lanes as a summary.
	if openboxHome, err := devconfig.Home(); err == nil {
		if a.managedRelay {
			if fileExists(managedRootPEM()) {
				a.row("relay CA", "%s", managedRootPEM())
			}
			if notice := managedRelayRenewal(); notice != "" {
				a.row("WARNING", "%s", notice)
			}
			cert, key := transport.CAPaths(openboxHome)
			if fileExists(cert) || fileExists(key) {
				a.row("WARNING", "Legacy Relay files remain. Run openbox relay disable to retire old trust or enable to migrate.")
			}
		} else if caPath, _ := transport.CAPaths(openboxHome); fileExists(caPath) {
			a.row("relay CA", "%s", caPath)
			ca, err := transport.LoadOrCreateCA(openboxHome)
			if errors.Is(err, transport.ErrCAPermissions) {
				a.row("WARNING", "%v", err)
			}
			if err == nil && transport.CANeedsReissue(ca) {
				a.row("WARNING", "legacy constrained CA: %s tunnelled, not intercepted, until it is "+
					"re-issued: re-run `openbox init` to re-issue it, then restart the tool",
					strings.Join(legacyTunnelledHosts(ca), ", "))
			}
		}
	}

	for _, lane := range unhealthy {
		traceDoctorFinding("lane:"+lane.name, "unhealthy",
			fmt.Sprintf("unit=%v routed=%v listening=%v", lane.unit != "" && fileExists(lane.unit), lane.routed, lane.listening))
		fmt.Fprintf(a.stdout, "\n%s lane\n", strings.ToUpper(lane.name[:1])+lane.name[1:])
		switch {
		case lane.unit == "":
			a.row("unit", "(no daemon packaging on %s)", runtime.GOOS)
		case fileExists(lane.unit):
			a.row("unit", "%s", lane.unit)
		default:
			a.row("unit", "not installed")
		}
		a.row("configured", "%s", lane.configured(settingsPath, election.Routed))
		if lane.listening {
			a.row("reachable", "yes (%s)", lane.addr)
		} else if lane.foreign {
			a.row("reachable", "NO; %s", foreignTelemetry(lane.addr))
		} else {
			a.row("reachable", "NO; nothing is listening on %s", lane.addr)
			if lane.routed {
				a.row("", "The tool is pointed at a port with nothing behind it.")
			}
		}
		// This branch is the settings.json election, which is Claude Code's alone:
		// Codex's two lanes are elected from config.toml and the system-PAC record
		// and reported in their own section below. The literal "claude-code" here
		// is therefore not a missed provider case.
		if election.Elected == activation.Lane(lane.name) && !lane.listening && !lane.foreign {
			a.row("WARNING", "this lane is ELECTED but nothing is listening, so NO lane is emitting")
			a.row("", "model-call turns on this machine. If you did not install it, something")
			a.row("", "else set its env keys; the election reads where the tool is routed,")
			a.row("", "not what OpenBox installed. `openbox init --provider claude-code`")
			a.row("", "brings it back up; `openbox uninstall` clears the routing.")
		}
		a.row("log", "%s", laneLogPath(lane.spec, home))
	}

	// Additive: Codex's election reads config.toml, a different native
	// surface than the settings.json loop above, so it cannot be folded into
	// that loop's iteration without running Codex's answer through the CC
	// reader. Appended rather than interleaved so a Claude-Code-only machine's
	// lane section stays byte-identical to before this existed.
	a.reportSharedMac(a.homeDir())
	a.reportCodexLane()
	a.reportCodexProxy()
	a.reportDeliveryDrops()
}

// reportDeliveryDrops discloses each lane daemon's own combined drop count
// (hookflow.LaneQueue.Dropped() for every provider's own lane records, plus
// -- on the transport lane -- its chat DeliverPool.Dropped()): an append
// that never reached the spool, an event a drain attempted that core did not
// accept, a chat record the pool could not accept, one queued behind a chat
// record core did not accept, or one abandoned by a shutdown drain. `doctor` runs as a separate process with no channel into a
// running daemon's memory, so this reads a small status file the daemon
// itself persists (hookflow.StatusPersister) -- no IPC, no port. Renders
// nothing for a lane whose status file is absent, which is what keeps a
// machine that has never run these daemons (or a binary from before this
// existed) unaffected.
func (a *app) reportDeliveryDrops() {
	openboxHome, err := devconfig.Home()
	if err != nil {
		return
	}
	var printed bool
	for _, lane := range []string{"telemetry", "transport"} {
		status, ok := readDeliveryStatus(openboxHome, lane)
		if !ok {
			continue
		}
		if !printed {
			fmt.Fprintf(a.stdout, "\nDelivery (lane records queue through each tool's session spool; "+
				"one attempt each; a failure halts its run)\n")
			printed = true
		}
		a.row(lane, "%d record(s) not accepted since %s", status.Dropped, status.Since.Local().Format(time.RFC3339))
	}
}

// readDeliveryStatus reads one lane's persisted DeliverPool status. A
// missing or unreadable file reads as "nothing to report" (ok=false): a
// doctor row that is simply absent is the right shape for a status file that
// was never written or could not be parsed, never an error -- this is a
// diagnostic surface, never load-bearing for governance.
func readDeliveryStatus(openboxHome, lane string) (hookflow.DeliverStatus, bool) {
	raw, err := os.ReadFile(hookflow.DeliverStatusPath(openboxHome, lane))
	if err != nil {
		return hookflow.DeliverStatus{}, false
	}
	var status hookflow.DeliverStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		return hookflow.DeliverStatus{}, false
	}
	return status, true
}

// claudeCodePresent reports whether Claude Code's election is worth printing:
// its settings file exists, or the system-PAC record lists it. A settings path
// that cannot be stat'ed for any reason but absence counts as present, so an
// unreadable file still reaches the election's "cannot be decided" row instead
// of reading as no Claude Code at all.
func (a *app) claudeCodePresent(settingsPath string) bool {
	if _, err := os.Stat(settingsPath); err == nil || !os.IsNotExist(err) {
		return true
	}
	entry, err := activation.LoadSystemEntry(a.homeDir())
	return err == nil && entry != nil && slices.Contains(entry.Providers, string(provider.ClaudeCode))
}

// codexPresent reports whether OpenBox has anything installed for Codex that
// doctor should describe: an owned [otel] block, or a system-PAC record that
// lists Codex.
func (a *app) codexPresent() bool {
	if providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		return true
	}
	entry, err := activation.LoadSystemEntry(a.homeDir())
	return err == nil && entry != nil && slices.Contains(entry.Providers, string(provider.Codex))
}

// codexPaths are the three files Codex's election reads, resolved the way the
// daemons resolve them, so doctor reports the answer the daemons are acting on.
func (a *app) codexPaths() codexElectionPaths {
	return newCodexElectionPaths(providers.CodexConfigTOMLPath(), activation.RecordPath(a.homeDir()), nil)
}

// proxy is the relay's half of Codex's election and why it is or is not routed.
func (p codexElectionPaths) proxy() activation.CodexProxyStatus {
	return activation.ResolveCodexProxy(p.config, p.pacRecord, p.marker)
}

// reportCodexLane is Codex's election, reported separately from the
// settings.json-keyed loop above because it reads different native surfaces
// (config.toml and the system-PAC record). Renders nothing on a machine that
// has never run `openbox init --provider codex`'s telemetry step, which is
// what keeps a Claude-Code-only machine's `doctor` output unchanged.
func (a *app) reportCodexLane() {
	configPath := providers.CodexConfigTOMLPath()
	if !providers.HasOwnedCodexOtel(configPath) {
		return
	}
	election := a.codexPaths().resolve()
	fmt.Fprintf(a.stdout, "\nCodex telemetry lane (config.toml, not settings.json)\n")
	// Below the election rows whichever way the reachability check returns.
	defer a.reportCodexContent()
	switch {
	case election.SettingsProblem != "":
		a.row("elected", "CANNOT BE DECIDED; %s", election.SettingsProblem)
	case election.Elected == "":
		a.row("elected", "(none); %s", election.Reason)
	default:
		a.row("elected", "%s; %s", election.Elected, election.Reason)
	}
	listening, _ := portOccupied(telemetry.DefaultAddr)
	if listening && telemetryListenerFn(telemetry.DefaultAddr) == listenerForeign {
		a.row("reachable", "NO; %s", foreignTelemetry(telemetry.DefaultAddr))
		return
	}
	if listening {
		a.row("reachable", "yes (%s)", telemetry.DefaultAddr)
		return
	}
	a.row("reachable", "NO; nothing is listening on %s", telemetry.DefaultAddr)
	if election.Elected == activation.LaneTelemetry {
		a.row("WARNING", "this lane is ELECTED but nothing is listening, so Codex's model-call turns are not being recorded")
	}
}

// reportCodexProxy is the Codex proxy arm: the relay serves it through the
// system PAC (macOS), and it is elected over telemetry only once the PAC is
// committed and the relay has seen a Codex call. Says which of the two
// Codex's model calls are recorded by, and why, plus the calls the relay
// held but could not attribute.
func (a *app) reportCodexProxy() {
	if !a.codexPresent() {
		return
	}
	paths := a.codexPaths()
	fmt.Fprintf(a.stdout, "\nCodex proxy/transport lane\n")
	if !systemPACSupportedFn() {
		a.row("election", "telemetry only: there is no system PAC on %s, so Codex cannot be routed through the relay", runtime.GOOS)
		return
	}
	entry, err := activation.LoadSystemEntryAt(paths.pacRecord)
	switch {
	case err != nil:
		a.row("providers", "unreadable: %v", err)
	case entry == nil || len(entry.Providers) == 0:
		a.row("providers", "(none recorded)")
	default:
		a.row("providers", "%s (the system PAC's union)", strings.Join(entry.Providers, ", "))
	}
	proxy := paths.proxy()
	election := paths.resolve()
	switch {
	case election.SettingsProblem != "":
		a.row("election", "CANNOT BE DECIDED; %s", election.SettingsProblem)
	case election.Elected == activation.LaneTransport:
		a.row("election", "proxy elected; telemetry standing by")
		traceDoctorFinding("codex:election", "proxy", "")
		a.reportCodexRelayLoss()
		if listening, _ := portOccupied(transport.DefaultAddr); !listening {
			a.row("WARNING", "the relay is ELECTED for Codex but nothing is listening on %s, so Codex's", transport.DefaultAddr)
			a.row("", "model calls are not being recorded; `openbox init --provider codex` brings it back")
		}
	default:
		reason := proxy.Reason
		if reason == "" {
			reason = "the relay is not routed for Codex"
		}
		a.row("election", "telemetry only: %s", reason)
		traceDoctorFinding("codex:election", "telemetry", reason)
	}
	a.reportCarrierSkips()
}

// reportCodexRelayLoss is the cost of electing the relay: telemetry stands
// by, so a Codex-host call the relay cannot record (an unrecognised path, no
// session carrier) is recorded by nobody. Counted from the local trace.
func (a *app) reportCodexRelayLoss() {
	dir := trace.Dir()
	if dir == "" {
		return
	}
	n, err := countCodexHostSkips()
	switch {
	case err != nil:
		a.row("lost", "unknown: the local trace could not be read: %v", err)
	case n == 0:
		a.row("lost", "0 Codex-host calls skipped while the relay is elected")
	default:
		a.row("lost", "%d Codex-host call(s) skipped while the relay is elected; telemetry stands by, so", n)
		a.row("", "nothing recorded them (local trace, `capture.outcome` skipped/dropped)")
	}
}

// localTraceWindow is where doctor's trace counts start: the first day the
// local retention window keeps. Rows older than it are on their way out (the
// next ingest prunes them) and are neither counted nor decoded.
func localTraceWindow() time.Time {
	return devconfig.RetentionStartDay(time.Now(), devconfig.RetentionDays())
}

// countCodexHostSkips counts relayed calls on hosts only Codex's rows cover
// that the relay skipped or dropped for any reason other than another lane
// being elected, inside the local retention window. Shared hosts
// (api.meta.ai) are excluded: they are not evidence of a Codex call.
func countCodexHostSkips() (int, error) {
	recs, err := storeTraceRecords(localTraceWindow(),
		func(line []byte) bool {
			return bytes.Contains(line, []byte("skipped")) || bytes.Contains(line, []byte("dropped"))
		},
		func(r trace.Record) bool {
			if r.Stage != trace.StageCapture || (r.Outcome != "skipped" && r.Outcome != "dropped") {
				return false
			}
			if reason, _ := r.Detail["reason"].(string); reason == "not_elected" {
				return false
			}
			raw, _ := r.Detail["url"].(string)
			u, err := url.Parse(raw)
			if err != nil {
				return false
			}
			return slices.Equal(transport.CandidatesForHost(u.Hostname()), []string{string(provider.Codex)})
		})
	if err != nil {
		return 0, err
	}
	return len(recs), nil
}

// reportCarrierSkips counts the relayed calls the relay held but would not
// attribute to a provider, from the local capture trace where the emitter
// records every skip with its reason: no_provider_carrier (a shared host and
// no carrier header: a browser, or a tool this build does not know) and
// ambiguous_carrier (several providers' carriers at once). Never guessed at
// emission, so this is the only place they surface.
func (a *app) reportCarrierSkips() {
	dir := trace.Dir()
	if dir == "" {
		return
	}
	none, ambiguous, err := countCarrierSkips()
	if err != nil {
		a.row("unattributed", "unknown: the local trace could not be read: %v", err)
		return
	}
	a.row("unattributed", "%d with no provider carrier, %d ambiguous (skipped, never guessed; local trace)", none, ambiguous)
}

// countCarrierSkips tallies the emitter's skipped-carrier outcomes in the
// store, inside the local retention window. The header prefilter keeps the
// multi-hundred-KiB bodies of every other capture out of the decoder.
func countCarrierSkips() (none, ambiguous int, err error) {
	recs, err := storeTraceRecords(localTraceWindow(),
		func(line []byte) bool { return bytes.Contains(line, []byte("_carrier")) },
		func(r trace.Record) bool {
			if r.Stage != trace.StageCapture || r.Outcome != "skipped" {
				return false
			}
			reason, _ := r.Detail["reason"].(string)
			return reason == sessionkey.SkipNoProviderCarrier || reason == sessionkey.SkipAmbiguousCarrier
		})
	if err != nil {
		return 0, 0, err
	}
	for _, r := range recs {
		if reason, _ := r.Detail["reason"].(string); reason == sessionkey.SkipNoProviderCarrier {
			none++
		} else {
			ambiguous++
		}
	}
	return none, ambiguous, nil
}

// legacyTunnelledHosts names the host-table entries a legacy constrained CA
// (transport.CANeedsReissue) cannot mint a leaf for, across every provider
// this binary supports -- not only the ones actually installed here, since a
// second `init` can widen the union at any time and the CA problem it would
// hit is worth naming before it does. Each of these stays blind-tunnelled
// (transport.Proxy.intercepts gates on CA.CanIssueFor) rather than failing a
// handshake, so this is a "not yet governed" finding, not an outage.
func legacyTunnelledHosts(ca *transport.CA) []string {
	var blocked []string
	for _, r := range transport.Union(provider.Supported()...) {
		if !ca.CanIssueFor(r.Host) {
			blocked = append(blocked, r.Host)
		}
	}
	sort.Strings(blocked)
	return blocked
}

// laneCheck is one lane's four observable facts, gathered before anything is
// printed so the same answer decides both the summary row and whether the full
// section is printed at all.
type laneCheck struct {
	name string
	spec laneservice.Spec
	addr string
	unit string

	routed    bool
	inPath    bool
	listening bool
	// foreign: another program holds the port, so listening is false.
	foreign bool
	// usedBy names the tools other than Claude Code that use this lane through
	// their own config.
	usedBy []string
}

// configured is the "configured" row's value: Claude Code's settings.json when
// it routes the lane, otherwise the tools that use it from their own config.
// The transport lane's Codex-by-PAC case keeps its old reading (routed true,
// settings.json named), which this does not change.
func (l laneCheck) configured(settingsPath string, ccRouted []activation.Lane) string {
	ccUses := slices.Contains(ccRouted, activation.Lane(l.name))
	switch {
	case ccUses && len(l.usedBy) > 0:
		return "yes; " + settingsPath + ", and " + strings.Join(l.usedBy, ", ") + " from their own config"
	case ccUses:
		return "yes; " + settingsPath
	case len(l.usedBy) > 0:
		return "yes; " + strings.Join(l.usedBy, ", ") + " from their own config"
	case l.routed:
		return "yes; " + settingsPath
	}
	return "no; the tool is not pointed at it"
}

// otherTelemetryLaneUsers names the tools, besides Claude Code, whose own
// config points their export at the telemetry receiver: Codex when OpenBox owns
// an [otel] block in its config.toml, Muse when its settings elect the lane.
func (a *app) otherTelemetryLaneUsers() []string {
	var users []string
	if providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		users = append(users, string(provider.Codex))
	}
	// The telemetry arm alone (no PAC record): whether Muse's export points at
	// the receiver, whichever lane is currently elected to record its calls.
	if a.museInPlay() && activation.ResolveMuseElection(providers.MuseSettingsPath(), telemetry.DefaultAddr, "", "").Elected == activation.LaneTelemetry {
		users = append(users, string(provider.Muse))
	}
	return users
}

// healthy is a lane doing its job: installed, pointed at, able to see the
// calls, and answering. An undecidable election makes every one of these
// unverified, so nothing is summarized away.
func (l laneCheck) healthy(undecidable bool) bool {
	return !undecidable && l.unit != "" && fileExists(l.unit) &&
		l.routed && l.inPath && l.listening
}

// maxHaltedRunsShown bounds the halted-runs list: a latch has no expiry and
// no remove path except `openbox uninstall` (sessionhalt.go: "presence is
// the decided state", by design), so a long-lived machine can accumulate far
// more than fits a terminal. The total count is always exact; only the
// per-run list is capped, to the most recent.
const maxHaltedRunsShown = 10

// reportHaltedRuns lists currently-latched runs: presence is the decided
// state (sessionhalt.go), so this is a plain directory listing, never a live
// check. Only a live HALT verdict (Cause == "") still halts a run; a latch
// file with Cause != "" is a legacy delivery-failure latch from before
// delivery failures stopped latching runs (SessionHalted itself now ignores
// these, so a stuck session recovers on its own), and doctor reports it
// separately, ignored, rather than counting it toward "halted". It shows the
// true total of each and, for up to the maxHaltedRunsShown most recent
// halted runs, "verdict" and the event type it could not record, never the
// reason text a policy or the event carries, keeping this row inside INV-2's
// content-free boundary. A policy latch never expires on its own: it says
// so, so an operator does not read a long-unlatched-looking list as "these
// cleared themselves" -- only a new session (a fresh run id) is ever
// unhalted, and only `openbox uninstall` removes the latches themselves.
func (a *app) reportHaltedRuns() {
	dir := hookflow.DefaultHaltDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return // no halt dir yet: nothing has ever latched
	}

	type latch struct{ cause, eventType, ts string }
	var latches []latch
	var ignored []latch
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			continue
		}
		var info hookflow.SessionHaltInfo
		if len(raw) == 0 || json.Unmarshal(raw, &info) != nil {
			// A latch that will not parse (corrupt, or an empty/0-byte file
			// an older binary's own create-then-write window could leave
			// mid-write, before RecordDeliveryFailure stopped writing latches
			// at all) still halts its run (presence is the decided state,
			// and its Cause is undecidable); doctor still counts it, just
			// with nothing further to show, and sorts last (no ts to sort
			// by).
			latches = append(latches, latch{cause: "(unreadable)"})
			continue
		}
		if info.Cause != "" {
			// A legacy delivery-failure latch: SessionHalted ignores it, so
			// this run is NOT halted. Reported separately so an operator can
			// still see (and, via `openbox uninstall`, clear) the stale file.
			ignored = append(ignored, latch{cause: info.Cause, eventType: info.EventType, ts: info.TS})
			continue
		}
		latches = append(latches, latch{cause: "verdict", eventType: info.EventType, ts: info.TS})
	}
	if len(latches) == 0 && len(ignored) == 0 {
		return
	}
	if len(latches) > 0 {
		traceDoctorFinding("halted-runs", "present", fmt.Sprintf("%d run(s) latched", len(latches)))
	}

	// Most recent first; an empty ts (unreadable/mid-write) sorts last.
	sort.Slice(latches, func(i, j int) bool { return latches[i].ts > latches[j].ts })
	sort.Slice(ignored, func(i, j int) bool { return ignored[i].ts > ignored[j].ts })

	if len(latches) > 0 {
		fmt.Fprintf(a.stdout, "\nHalted runs (presence is the decided state; a policy latch never expires on its own -- "+
			"only a new session starts unhalted; `openbox uninstall` removes them)\n")
		a.row("latched", "%d run(s) total", len(latches))
		shown := latches
		if len(shown) > maxHaltedRunsShown {
			shown = shown[:maxHaltedRunsShown]
			a.row("", "showing the %d most recent", maxHaltedRunsShown)
		}
		for _, l := range shown {
			if l.eventType != "" {
				a.row("", "%s (%s) at %s", l.cause, l.eventType, l.ts)
			} else {
				a.row("", "%s at %s", l.cause, l.ts)
			}
		}
	}
	if len(ignored) > 0 {
		fmt.Fprintf(a.stdout, "\nIgnored legacy delivery-failure latches (a delivery failure no longer halts a "+
			"run; these predate that change and are no longer honored -- `openbox uninstall` removes the files)\n")
		a.row("ignored", "%d file(s) total", len(ignored))
		shown := ignored
		if len(shown) > maxHaltedRunsShown {
			shown = shown[:maxHaltedRunsShown]
			a.row("", "showing the %d most recent", maxHaltedRunsShown)
		}
		for _, l := range shown {
			if l.eventType != "" {
				a.row("", "%s (%s) at %s", l.cause, l.eventType, l.ts)
			} else {
				a.row("", "%s at %s", l.cause, l.ts)
			}
		}
	}
}

// reportSpool is where the machine-wide backlog is actionable, which
// `evidence_undelivered` is not: it counts carry-over files only.
func (a *app) reportSpool() {
	spool := hookflow.Spool{Dir: devconfig.SpoolDir(transportSpoolSubdir)}

	fmt.Fprintf(a.stdout, "\nSpooled evidence (waiting to reach the control plane)\n")
	a.row("directory", "%s", spool.Dir)

	backlog := spool.BacklogCount()
	switch {
	case backlog == 0:
		a.row("waiting", "0; delivery is self-triggering, so an empty queue is the healthy state")
		traceDoctorFinding("spool:waiting", "empty", spool.Dir)
	default:
		a.row("waiting", "%d event(s), of which %d are in carry-over files from a failed", backlog, spool.UndeliveredCount())
		a.row("", "delivery. A lane daemon sweeps every %s; `openbox hook claude-code", hookflow.DefaultSweepInterval)
		a.row("", "flush` does it now.")
		traceDoctorFinding("spool:waiting", "backlog", fmt.Sprintf("%d event(s) in %s", backlog, spool.Dir))
	}

	discarded := spool.DiscardedCount()
	if discarded > 0 {
		traceDoctorFinding("spool:discarded", "loss", fmt.Sprintf("%d event(s) discarded in %s", discarded, spool.Dir))
		a.row("DISCARDED", "at least %d event(s) were given up on and are GONE: core did not", discarded)
		a.row("", "accept their one delivery attempt, or they passed the %d-day retention", int(hookflow.RetireSpoolAfter.Hours()/24))
		a.row("", "age unattempted. This is real loss of governance evidence, recorded in")
		a.row("", "%s. \"At least\" because that record is size-capped and restarts,", spool.DiscardPath())
		a.row("", "so it is a floor.")
	}
	if backlog > 0 || discarded > 0 {
		fmt.Fprintf(a.stdout, "  flusher log  %s\n", spool.FlusherLogPath())
	}

	a.reportProviderSpool(provider.Codex, spool.Dir)
	a.reportProviderSpool(provider.Muse, spool.Dir)
}

// reportProviderSpool is the additive half of the spool section: a Codex- or
// Muse-only machine spools to its own directory, never "cc-spool", so the
// block above -- reading only the cc-spool directory -- reports a healthy
// empty queue while a real backlog waits in a directory it never looked at.
// It renders nothing, not even a directory row, when the provider's resolved
// spool path matches ccDir (OPENBOX_SPOOL_DIR overrides the whole path for
// every provider, so all resolve to the same directory; comparing resolved
// paths keeps that machine from double-counting its own backlog) or when
// that spool has nothing waiting or discarded -- so a Claude-Code-only
// machine's output stays byte-identical to before this existed.
func (a *app) reportProviderSpool(name provider.Name, ccDir string) {
	ps := hookflow.Spool{Dir: providers.SpoolDirFor(string(name))}
	if ps.Dir == "" || filepath.Clean(ps.Dir) == filepath.Clean(ccDir) {
		return
	}

	backlog := ps.BacklogCount()
	discarded := ps.DiscardedCount()
	if backlog == 0 && discarded == 0 {
		return
	}

	// The row label names the owning provider (constraint: the remediation
	// must say who owns a non-zero backlog), mirroring how reportIdentities and
	// reportStoreReachability label multi-provider rows above.
	a.row(string(name), "%s", ps.Dir)
	switch {
	case backlog == 0:
		a.row("", "waiting 0; delivery is self-triggering, so an empty queue is the healthy state")
	default:
		a.row("", "waiting %d event(s), of which %d are in carry-over files from a failed delivery.", backlog, ps.UndeliveredCount())
		a.row("", "A lane daemon sweeps every %s; `openbox hook %s flush` does it now.", hookflow.DefaultSweepInterval, name)
	}
	if discarded > 0 {
		a.row("", "DISCARDED at least %d event(s): core did not accept their one delivery", discarded)
		a.row("", "attempt, or they passed the %d-day retention age unattempted. Recorded in %s.",
			int(hookflow.RetireSpoolAfter.Hours()/24), ps.DiscardPath())
	}
	fmt.Fprintf(a.stdout, "  flusher log  %s\n", ps.FlusherLogPath())
}

// reportCoverage answers what absence cannot; docs/coverage.md §1b.
func (a *app) reportCoverage() {
	home := a.homeDir()
	settingsPath := gatewayservice.SettingsPath(home)

	fmt.Fprintf(a.stdout, "\nCoverage (has anything un-routed a lane, and what is not routed at all)\n")
	switch coverage, err := activation.CoverageOf(home); {
	case err != nil:
		a.row("unknown", "%v", err)
		a.row("", "Treat the lane lines above as unverified.")
	case len(coverage) == 0:
		a.row("n/a", "no lane has written env keys on this machine")
	case allIntact(coverage):
		// Nothing has been un-routed, which is one fact however many lanes
		// there are. A lane that HAS been changed still gets its own lines.
		a.row("intact", "every managed key on this machine is still as installed")
		traceDoctorFinding("coverage", "intact", "every managed key still as installed")
	default:
		for _, c := range coverage {
			if c.Intact() {
				a.row(string(c.Lane), "intact; all %d managed key(s) still as installed", len(c.Managed))
				traceDoctorFinding("coverage:"+string(c.Lane), "intact", fmt.Sprintf("%d managed key(s)", len(c.Managed)))
				continue
			}
			label := "CHANGED"
			if c.Vanished() {
				label = "UN-ROUTED"
			}
			traceDoctorFinding("coverage:"+string(c.Lane), strings.ToLower(label), c.Describe())
			// `coverage` reads the activation record's env-key lanes, which only
			// Claude Code writes (Codex's routing is config.toml and the system PAC),
			// so the literal "claude-code" below is not a missed provider case.
			a.row(string(c.Lane), "%s: %s", label, c.Describe())
			a.row("", "`openbox init --provider claude-code` rewrites them.")
			a.row("", "Note: during an install this state is normal for a few seconds -")
			a.row("", "the daemon is started BEFORE its env keys are written, on purpose.")
		}
	}

	// The machine's OWN port: the default would call a routed app unrouted.
	// A desktop app follows the system PAC, which points at the relay's own
	// address, so that port is the next source after Claude Code's env.
	envPort := activation.RelayPortFrom(activation.ReadSettingsEnv(settingsPath).Env)
	for _, app := range activation.DesktopApps {
		pacRoutes, pacPort := a.systemPACRoutes(provider.Name(app.Provider))
		relayPort := envPort
		if relayPort == "" {
			relayPort = pacPort
		}
		relayAddr := transport.DefaultAddr
		if relayPort == "" {
			relayPort = portOf(transport.DefaultAddr)
		} else {
			relayAddr = "127.0.0.1:" + relayPort
		}
		desktop := activation.InspectDesktop(context.Background(), app, relayPort, pacRoutes)
		if desktop.Gap() {
			a.rowSeverity("info")
		}
		a.wrapRow(app.Name+" desktop app", "%s", desktop.Describe(relayAddr))
		if desktop.Note != "" {
			a.wrapRow("", "%s", desktop.Note)
		}
	}
}

// systemPACRoutes reports whether the machine's system PAC is active and
// lists p -- only then can a direct connection mean "opened before the proxy
// was set" rather than "no proxy routes it" -- and the relay port its PAC URL
// names, or "" when there is none.
func (a *app) systemPACRoutes(p provider.Name) (routes bool, port string) {
	entry, err := activation.LoadSystemEntry(a.homeDir())
	if err != nil || entry == nil || !entry.PACActivated || entry.Pending || entry.Failed ||
		!slices.Contains(entry.Providers, string(p)) {
		return false, ""
	}
	if u, err := url.Parse(entry.PACURL); err == nil {
		port = u.Port()
	}
	return true, port
}

// allIntact reports that no lane's managed env keys have been changed since
// they were installed.
func allIntact(coverage []activation.Coverage) bool {
	for _, c := range coverage {
		if !c.Intact() {
			return false
		}
	}
	return true
}

func portOf(addr string) string {
	if _, port, err := net.SplitHostPort(addr); err == nil {
		return port
	}
	return ""
}

// reportHookRegistration covers both levels an OpenBox registration can live
// at, and the conditions that only exist between them.
//
// An install writes the user-wide file, so that one is the answer to "is this
// machine governed". A project file is ordinarily absent; when it is not, its
// entries are a second registration of the same gate, and where the two name
// different engine paths the tool de-duplicates neither.
func (a *app) reportHookRegistration() {
	fmt.Fprintf(a.stdout, "\nHook registration\n")
	for _, tool := range provider.Supported() {
		state, _, detail := toolHookState(tool)
		a.row(tool, "%s: %s", state, detail)
		traceDoctorFinding("hooks:"+tool, state, detail)
	}
	// An older install could register in a project's own file; the install
	// sweeps the current one, and doctor names one it finds.
	if wd, err := os.Getwd(); err == nil {
		path := providers.ClaudeProjectSettingsPath(wd)
		if audit, err := providers.AuditHooks(path); err == nil && len(audit.Engines) > 0 {
			a.row("this project", "%s still carries OpenBox hook entries from an older install; "+
				"the next install removes them", path)
		}
	}
	if present, err := devconfig.ClaudeRegistryPolicy(); err == nil && present {
		a.row("machine policy", "HKLM\\SOFTWARE\\Policies\\ClaudeCode sets Claude Code settings; IT's policy is "+
			"read before the managed file OpenBox writes")
	}
	a.reportBlockedHooks()
}

// reportBlockedHooks answers what absence cannot: on an org-managed machine the
// hooks can be installed, correct, and never run. That is the failure mode
// worth the most here, because it is silent and total -- the install prints
// success and doctor, reading none of these keys, used to agree.
func (a *app) reportBlockedHooks() {
	state := resolveHookBlock()
	a.row("can they run", "%s", state.summary)
	for _, line := range state.detail {
		fmt.Fprintf(a.stdout, "    %s\n", line)
	}
}

// reportReachability answers the question a separate verify command used to, in the
// place people actually look when something is wrong.
//
// It is the first thing in doctor that touches the network, which makes its
// failure behaviour the design: doctor is what you run WHEN the control plane
// is unreachable, so an unreachable one has to be a reported line and never a
// non-zero exit that suppresses everything below it. The timeout is bounded for
// the same reason -- a doctor that hangs tells you nothing at all.
func (a *app) reportReachability() {
	fmt.Fprintf(a.stdout, "\nControl plane\n")
	// One line per store, and one store's failure never suppresses another's:
	// a machine with claude-code working and codex uninstalled is a normal
	// machine, and reporting only the first would hide whichever one is broken.
	for _, name := range provider.Supported() {
		a.reportStoreReachability(name)
	}
}

func (a *app) reportStoreReachability(tool string) {
	// A standalone tool never contacts an OpenBox server, not even from
	// doctor; on a machine with a cloud tool beside it, only that one is
	// checked.
	if mode, err := devconfig.ResolveModeFor(tool); err == nil && mode == devconfig.ModeStandalone {
		a.row(tool, "not checked; standalone mode never contacts an OpenBox server")
		traceDoctorFinding("reachability:"+tool, "not-checked", "standalone")
		return
	}
	// A legacy store already got the loud, full explanation in the Identity
	// section above (reportLegacyIdentity), which is the one place the
	// "hooks send nothing" claim needs to be made; resolving credentials here
	// would only refuse with the identical ErrLegacyStore text, which is noise
	// repeated rather than a second fact.
	if ls, err := devconfig.LegacyStoreFor(tool); err == nil && ls.Legacy {
		a.row(tool, "NOT CHECKED; legacy (pre-IAMv3) identity -- see the Identity section above")
		traceDoctorFinding("reachability:"+tool, "not-checked", "legacy identity")
		return
	}

	creds, err := devconfig.ResolveCredentialsFor(tool)
	if err != nil {
		a.row(tool, "NOT CHECKED; %v", err)
		a.row("", "Run `openbox init --provider %s`. Until then its hooks fire, fail", tool)
		a.row("", "to resolve credentials, and every gated call is DENIED (fail-closed).")
		traceDoctorFinding("reachability:"+tool, "not-checked", fmt.Sprintf("%v", err))
		return
	}

	c, err := client.New(client.Config{
		BaseURL:            creds.BaseURL,
		APIKey:             creds.APIKey,
		WorkloadPrivateKey: creds.WorkloadPrivateKey,
		// Memory: this proves the full cold-path chain (bootstrap + exchange)
		// every run, rather than reporting a warm cache that could outlive a
		// revocation.
		TokenCachePath: "",
	})
	if err != nil {
		a.row(tool, "NOT CHECKED; the local credentials are unusable: %v", err)
		traceDoctorFinding("reachability:"+tool, "not-checked", fmt.Sprintf("unusable credentials: %v", err))
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), doctorReachTimeout)
	defer cancel()
	result, err := c.ValidateDetailed(ctx)
	if err != nil && client.FailureClass(err) == client.ClassAgentInactive {
		// Not an outage, and the outage advice below would send the developer
		// to wait for one. Classified from this live, cold call, never from a
		// token cache: the negative cache lives 60 s.
		a.row(tool, "DISABLED: OpenBox refuses this agent (agent_inactive).")
		a.wrapRow("", "If your Developer role was removed, ask an OpenBox admin; once it is restored, "+
			"the agent comes back and hooks resume on their own. If this agent was enrolled with an "+
			"organization key (before personal logins), it will not come back: run `openbox auth`, delete "+
			"~/.openbox/%s, then `openbox init --provider %s`.", tool, tool)
		traceDoctorFinding("identity:"+tool, "disabled", client.ClassAgentInactive)
		return
	}
	if err != nil {
		// Status and guidance only. The error never carries the key, the token,
		// or the assertion (INV-1); a token-acquisition failure names its own
		// stage (bootstrap/exchange) through the wrapped *workloadauth.Error.
		a.row(tool, "NO; %v", err)
		a.row("", "Events spool locally and deliver when this clears, so a short")
		a.row("", "outage costs nothing. `openbox doctor` re-checks.")
		traceDoctorFinding("reachability:"+tool, "no", fmt.Sprintf("%v", err))
		return
	}
	a.row(tool, "reachable; authenticated as agent %s @ %s", result.AgentName, creds.BaseURL)
	traceDoctorFinding("reachability:"+tool, "yes", fmt.Sprintf("agent %s @ %s", result.AgentName, creds.BaseURL))
}

// doctorReachTimeout keeps the check short. Doctor is a report, and a report
// that blocks on a dead endpoint is worse than one that says it timed out.
const doctorReachTimeout = 5 * time.Second

// reportCodexContent is what the Codex telemetry lane's content reader left in
// the local trace: whether Codex's rollout still looks like the format the
// reader was built on, and how many bodies could not be attached.
func (a *app) reportCodexContent() {
	a.reportCodexContentSource()
	sum, err := summarizeContentMisses("codex.content", time.Now())
	var msg, status string
	switch {
	case err != nil:
		status, msg = "unverified", fmt.Sprintf("unverified: the local trace could not be read (%v)", err)
	case sum.byReason["unverified"] > 0:
		status, msg = "unverified", fmt.Sprintf("unverified: Codex's rollout no longer looks like the format the content reader was built on (%d finding(s) in the last 7 days); model-call bodies are skipped until the reader is updated", sum.byReason["unverified"])
	default:
		status, msg = "ok", "ok: no drift in Codex's rollout recorded in the last 7 days"
	}
	a.wrapRow("content format", "%s", msg)
	traceDoctorFinding("codex:content-format", status, msg)
	if err != nil {
		return
	}
	rate := contentRateMessage(sum)
	a.wrapRow("content rate", "%s", rate)
	traceDoctorFinding("codex:content-rate", "info", rate)
}

// reportCodexContentSource says whether the installed telemetry daemon can read
// Codex's rollout at all: it has no $HOME or $CODEX_HOME to derive the path
// from, so the unit's --codex-sessions is the only way it gets one.
func (a *app) reportCodexContentSource() {
	row := func(status, format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		a.wrapRow("content source", "%s", msg)
		traceDoctorFinding("codex:content-source", status, msg)
	}
	if capture, err := devconfig.ResolveContentCaptureFor(string(provider.Codex)); err == nil && !capture {
		row("info", "Codex model-call content: not recorded because content_capture is off")
		return
	}
	unit := a.readTelemetryUnit()
	if _, hasCodex := unit.flag(laneservice.CodexSettingsFlag); unit.state != unitRead || !hasCodex {
		// No unit to read, or one that builds no Codex emitter: the lane rows
		// above already say why Codex has no telemetry daemon.
		return
	}
	sessions, _ := unit.flag(laneservice.CodexSessionsFlag)
	if sessions == "" {
		row("warning", "WARNING: Codex model-call content: not recorded; the telemetry unit (%s) carries no %s, so its daemon cannot read Codex's rollout and every model call ships without its request and response. `openbox init --provider codex` reinstalls it", unit.path, laneservice.CodexSessionsFlag)
		return
	}
	row("ok", "ok: Codex model-call content: the telemetry unit reads Codex's rollout from %s", sessions)
}

// Report the supervisor separately from whether any storage work succeeded.
func windowsStorageSchedule(home, root string) string {
	cfg, err := laneservice.ReadWindowsTaskConfig(laneservice.WindowsTaskPath(home, laneservice.ScannerLabel))
	if err != nil || !protectionTaskMatchesHome(cfg, root) || !scannerTaskDirectory(cfg.Args, store.Dir(root)) {
		return "scanner task descriptor missing or mismatched. Re-run init to repair"
	}
	task, err := inspectLaneTask(home, laneservice.ScannerLabel)
	switch {
	case err != nil:
		return "cannot verify scanner task"
	case !task.Exists:
		return "scanner task missing. Re-run init to repair"
	case !task.Enabled:
		return "scanner task disabled"
	case !task.Running:
		return "scanner task stopped"
	default:
		return "scanner task running. Maintenance runs at startup and hourly"
	}
}

func scannerTaskDirectory(args []string, dir string) bool {
	for i, arg := range args {
		if arg == "--safety-dir" && i+1 < len(args) {
			return args[i+1] == dir
		}
	}
	return false
}
