package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// `openbox status --json` is the desktop app's poll: one cheap summary for
// the menu bar and its notifications, every 60 seconds. It reads local files
// only and probes each lane's loopback port; it starts no process, reaches no
// remote host, and writes nothing, the trace included.

// statusMaxRecent bounds the blocks in recent_findings, and separately the
// warnings (capRecent).
const statusMaxRecent = 50

// statusNow is the clock status reads; a seam for tests.
var statusNow = time.Now

type statusTool struct {
	Provider  string `json:"provider"`
	Installed bool   `json:"installed"`
	Selected  bool   `json:"selected"`
	Governed  bool   `json:"governed"`
	Mode      string `json:"mode,omitempty"`
	// A governed standalone tool can have hooks before it has an agent to link.
	NeedsRegistration bool `json:"needs_registration,omitempty"`
	// HooksState is where the tool's OpenBox hooks are: managed (the
	// administrator-owned file, running the administrator-owned engine),
	// needs_migration (only in the developer's own settings, from an older
	// install, or in the administrator-owned file running an engine the
	// developer can replace), user_level (the developer's settings, where the
	// tool has no administrator-owned location) or missing.
	HooksState string `json:"hooks_state,omitempty"`
	// HooksDetail is the sentence behind HooksState, as doctor prints it.
	HooksDetail string `json:"hooks_detail,omitempty"`
	// HooksOutdated: managed, but written by an older version, so an action
	// still runs if the engine is missing or killed. Setup rewrites them.
	HooksOutdated bool `json:"hooks_outdated,omitempty"`
	// hooksFile is the file holding the hooks HooksState describes.
	hooksFile string
	// SignIn is the tool's own CLI sign-in, the one OpenBox lists models and
	// runs checks through: lms.SignedIn, lms.SignedOut, or empty when the
	// tool is not installed or its sign-in cannot be read.
	SignIn         string `json:"sign_in,omitempty"`
	RuntimeSource  string `json:"runtime_source,omitempty"`
	RuntimeVersion string `json:"runtime_version,omitempty"`
	RuntimePath    string `json:"runtime_path,omitempty"`
	AuthMode       string `json:"auth_mode,omitempty"`
	// Detected is the developer's own install of the tool, which a desktop
	// build checks against the pinned publisher and version. Only setup
	// prerequisites reports it.
	Detected *statusDetected `json:"detected,omitempty"`
	Coverage statusCoverage  `json:"coverage"`
	Capture  statusCapture   `json:"capture"`
}

// statusDetected is an install found outside OpenBox's own copies. Version
// is present only for a verified install: an unverified one is never run.
type statusDetected struct {
	Path     string `json:"path"`
	Version  string `json:"version,omitempty"`
	Verified bool   `json:"verified,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type statusHealthAction struct {
	Type        string   `json:"type"`
	Destination string   `json:"destination,omitempty"`
	Argv        []string `json:"argv,omitempty"`
	NeedsAdmin  bool     `json:"needs_admin,omitempty"`
	PlanPath    string   `json:"plan_path,omitempty"`
	NeedsUser   string   `json:"needs_user,omitempty"`
}

type statusHealthReason struct {
	Code     string             `json:"code"`
	Severity string             `json:"severity"`
	Subject  string             `json:"subject"`
	Summary  string             `json:"summary"`
	Action   statusHealthAction `json:"action"`
}

type statusLane struct {
	Lane string `json:"lane"`
	Addr string `json:"addr"`
	Up   bool   `json:"up"`
	// Foreign: another program holds the port, so Up is false.
	Foreign bool `json:"foreign,omitempty"`
}

type statusFinding struct {
	ID      string    `json:"id"`
	Verdict string    `json:"verdict"`
	Source  string    `json:"source"` // safety | constraint, or rule | goal for a WARN
	At      time.Time `json:"at"`
	Summary string    `json:"summary,omitempty"`
	// SessionID is the session the verdict was for, when it is known.
	SessionID string `json:"session_id,omitempty"`
	ModelOnly bool   `json:"model_only,omitempty"`
}

// statusQuestion is one open question OpenBox put to the developer instead of
// deciding: the app notifies once and offers Continue or Stop.
type statusQuestion struct {
	DesktopApproval bool      `json:"desktop_approval,omitempty"`
	ID              string    `json:"id"`
	SessionID       string    `json:"session_id"`
	Tool            string    `json:"tool"`
	Target          string    `json:"target"`
	RuleText        string    `json:"rule_text"`
	Reason          string    `json:"reason"`
	At              time.Time `json:"at"`
	Kind            string    `json:"kind,omitempty"`
}

type statusCounts struct {
	BlockedToday  int `json:"blocked_today"`
	FindingsToday int `json:"findings_today"`
}

type statusView struct {
	ProtectionLifecycle string `json:"protection_lifecycle,omitempty"`
	CLIVersion          string `json:"cli_version"`
	CLIPath             string `json:"cli_path"`
	HookCLIPath         string `json:"hook_cli_path"`
	// HookCLICurrent is whether the hooks run OpenBox's own current CLI: the
	// stable copy, or the plugin bundle's identical copy of it.
	HookCLICurrent bool         `json:"hook_cli_current"`
	Mode           string       `json:"mode"`
	Tools          []statusTool `json:"tools"`
	Lanes          []statusLane `json:"lanes"`
	AdminPending   bool         `json:"admin_pending"`
	// Relay is the opt-in relay lane: the developer's answer and whether the
	// system proxy points at it.
	Relay relayStatus `json:"relay"`
	// Analytics is the developer's answer to sharing usage data with OpenBox.
	Analytics     analyticsStatus      `json:"analytics"`
	Health        string               `json:"health"`
	Counts        statusCounts         `json:"counts"`
	Recent        []statusFinding      `json:"recent_findings"`
	Questions     []statusQuestion     `json:"questions"`
	HealthReasons []statusHealthReason `json:"health_reasons"`
	// Problems are the degraded protections behind a health other than ok,
	// one sentence each, as Health states them.
	Problems  []string                  `json:"problems"`
	Retention trace.RetentionProjection `json:"retention"`
}

func (a *app) runStatus(args []string) int {
	fs := a.newFlagSet("openbox status")
	asJSON := fs.Bool("json", false, "print the summary as JSON (required: this verb is for programs)")
	summary := fs.Bool("summary", false, "omit whole-set question construction")
	restoredRead := fs.Bool("restored-read", false, "read restored history without starting provider checks")
	readMode := noIngestFlag(fs)
	fs.Usage = func() { fmt.Fprintln(a.stderr, "usage: openbox status [--summary] [--no-ingest] --json") }
	if _, ok := parseFlags(fs, args); !ok || fs.NArg() > 0 || !*asJSON {
		fs.Usage()
		return exitUsage
	}
	now := statusNow()
	mode := readMode()
	if *restoredRead {
		mode = readindex.NoIngest
	}
	db, indexState, err := openHomeIndex(now, mode)
	if err != nil {
		return a.errorf("%v", err)
	}
	defer db.Close()
	if mode != readindex.NoIngest {
		if home, err := devconfig.Home(); err == nil {
			_ = intervention.Sweep(home, now, time.Duration(devconfig.RetentionDays())*24*time.Hour)
		}
	}
	v, err := a.buildStatusProjection(now, db, !*summary, !*restoredRead)
	if err != nil {
		return a.errorf("%v", err)
	}
	return a.printIndexedDocument(v, indexState)
}

func (a *app) buildStatus(now time.Time, db *readindex.DB) (statusView, error) {
	return a.buildStatusProjection(now, db, true, true)
}

func (a *app) buildStatusProjection(now time.Time, db *readindex.DB, includeQuestions, probeProviders bool) (statusView, error) {
	home, err := devconfig.Home()
	if err != nil {
		return statusView{}, err
	}
	v := statusView{CLIVersion: version, Mode: devconfig.ModeCloud, Tools: []statusTool{}, Lanes: []statusLane{},
		Recent: []statusFinding{}, Questions: []statusQuestion{}, HealthReasons: []statusHealthReason{}, Problems: []string{}}
	v.ProtectionLifecycle = protectionStatusPhase(home)
	if includeQuestions {
		v.Questions = openQuestions(db)
	}
	retainDays := devconfig.RetentionDays()
	if exe, err := os.Executable(); err == nil {
		v.CLIPath = exe
	}
	osHome := a.homeDir()
	v.Relay = currentRelayStatus(osHome)
	v.Analytics = analyticsAnswer(readAnalyticsConsent())
	invalidConfigs := map[string]bool{}
	if v.Relay.Active {
		if since, err := time.Parse(time.RFC3339Nano, v.Relay.activatedAt); err == nil && db != nil {
			if last, source, err := db.LatestRelayActivity(since); err == nil && !last.IsZero() {
				v.Relay.LastSource = source
				v.Relay.LastCapture = last.Format(time.RFC3339Nano)
			}
		}
		if a.codexPaths().proxy().Observed {
			v.Relay.Seen = append(v.Relay.Seen, string(provider.Codex))
		}
		if mp := a.musePaths(); activation.ResolveMuseProxy(mp.pacRecord, mp.marker).Observed {
			v.Relay.Seen = append(v.Relay.Seen, string(provider.Muse))
		}
	}

	v.Retention = storeRetention(home, now, retainDays)
	providerModels := map[string]lms.ProviderStatus{}
	if probeProviders {
		for _, p := range a.providers(false) {
			providerModels[p.Selection.Provider] = p
		}
	}
	for _, tool := range provider.Supported() {
		t := statusTool{Provider: tool}
		t.setRuntime(providerModels[tool], osHome)
		if p, err := devconfig.DevConfigPathFor(tool); err == nil && fileExists(p) {
			t.Selected = true
			t.Installed = true
			if mode, err := devconfig.ResolveModeAt(p); err != nil {
				invalidConfigs[tool] = true
			} else {
				t.Mode = mode
				if t.Mode == devconfig.ModeStandalone {
					v.Mode = devconfig.ModeStandalone
				}
			}
		}
		t.Governed = hooksInstalled(tool)
		t.NeedsRegistration = t.Governed && registeredAgentID(tool) == ""
		t.HooksState, t.hooksFile, t.HooksDetail = toolHookState(tool)
		t.HooksOutdated = t.HooksState == hookStateManaged && managedHooksOutdated(tool)
		t.Capture = projectStatusCapture(t)
		v.Tools = append(v.Tools, t)
	}
	hookHistory := readStatusHookHistory(db, now, hookRegistrationTimes(v.Tools))
	var coverageSessions []sessionRef
	if len(hookHistory.Records) > 0 {
		coverageSessions = listSessions(db)
	}
	for i := range v.Tools {
		v.Tools[i].Coverage = projectStatusCoverage(v.Tools[i], now, retainDays, hookHistory, coverageSessions)
	}
	if audit, err := providers.AuditHooks(hookFile("claude-code")); err == nil && len(audit.Engines) > 0 {
		v.HookCLIPath = audit.Engines[0]
		v.HookCLICurrent = true
		for _, e := range audit.Engines {
			v.HookCLICurrent = v.HookCLICurrent && ownHookEngine(e, osHome)
		}
	}

	lanes := activation.ActiveLanes(osHome)
	if !slices.Contains(lanes, activation.LaneTelemetry) &&
		(providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) || providers.HasOwnedMuseTelemetry(providers.MuseSettingsPath(), osHome)) {
		lanes = append(lanes, activation.LaneTelemetry)
	}
	// The relay is reached through the system PAC, never a tool's env block,
	// so its record is what says the lane is installed.
	if (v.Relay.Active || v.Relay.Consent == relayGranted) && transportInstalled(osHome) &&
		!slices.Contains(lanes, activation.LaneTransport) {
		lanes = append(lanes, activation.LaneTransport)
	}
	addrs := map[activation.Lane]string{activation.LaneGateway: gateway.DefaultAddr,
		activation.LaneTelemetry: telemetry.DefaultAddr, activation.LaneTransport: transport.DefaultAddr}
	for _, lane := range lanes {
		up, _ := portOccupied(addrs[lane])
		foreign := up && lane == activation.LaneTelemetry && telemetryListenerFn(addrs[lane]) == listenerForeign
		v.Lanes = append(v.Lanes, statusLane{Lane: string(lane), Addr: addrs[lane], Up: up && !foreign, Foreign: foreign})
	}
	if entry, err := activation.LoadSystemEntry(osHome); err == nil && entry != nil {
		v.AdminPending = entry.Pending || entry.AdminPlan != "" || entry.Failed
	}

	since24h := now.Add(-24 * time.Hour)
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if err := statusFromIndex(&v, home, db, midnight, since24h); err != nil {
		return statusView{}, err
	}
	v.Recent = capRecent(v.Recent)
	if v.ProtectionLifecycle == "paused" {
		v.Health = "paused"
		return v, nil
	}

	seenReasons := map[string]bool{}
	addReason := func(reason statusHealthReason) {
		if seenReasons[reason.Code] {
			return
		}
		seenReasons[reason.Code] = true
		v.HealthReasons = append(v.HealthReasons, reason)
	}
	for _, t := range v.Tools {
		if invalidConfigs[t.Provider] {
			addReason(statusHealthReason{Code: "provider." + t.Provider + ".config_invalid", Severity: "danger", Subject: t.Provider,
				Summary: t.Provider + " is selected for protection, but its OpenBox configuration cannot be read",
				Action:  statusHealthAction{Type: "navigate", Destination: "protection"}})
		}
		if t.Selected && !t.Governed {
			addReason(statusHealthReason{Code: "provider." + t.Provider + ".hooks_missing", Severity: "danger", Subject: t.Provider,
				Summary: t.Provider + " is selected for protection but its OpenBox hooks are not installed",
				Action:  statusHealthAction{Type: "cli", Argv: initFixArgv(t.Provider)}})
		}
		if t.HooksState == hookStateNeedsMigration {
			summary := t.Provider + "’s OpenBox hooks are still in your own settings; move them to the administrator-owned file (one administrator prompt)"
			if t.hooksFile == devconfig.ManagedHooksFileHere(t.Provider).Path {
				summary = t.Provider + "'s OpenBox hooks do not run the administrator-owned engine, so the agent could change what they run; " +
					"reinstall them (one administrator prompt)"
			}
			addReason(statusHealthReason{Code: "provider." + t.Provider + ".hooks_needs_admin_install", Severity: "attention", Subject: t.Provider,
				Summary: summary, Action: statusHealthAction{Type: "cli", Argv: initFixArgv(t.Provider)}})
		}
		if t.HooksOutdated {
			addReason(statusHealthReason{Code: "provider." + t.Provider + ".hooks_needs_admin_install", Severity: "attention", Subject: t.Provider,
				Summary: t.Provider + "'s OpenBox hooks let an action run if Catalyst is missing or killed; update them (one administrator prompt)",
				Action:  statusHealthAction{Type: "cli", Argv: initFixArgv(t.Provider)}})
		}
	}
	if unreachable, err := policyUnreachableTools(db, now); err == nil {
		for _, tool := range unreachable {
			addReason(statusHealthReason{Code: "provider." + tool + ".policy_unreachable", Severity: "danger", Subject: tool,
				Summary: policyUnreachableSummary, Action: statusHealthAction{Type: "navigate", Destination: "settings"}})
		}
	}
	for _, l := range v.Lanes {
		if l.Foreign {
			addReason(statusHealthReason{Code: "lane." + l.Lane + ".foreign", Severity: "danger", Subject: l.Lane,
				Summary: foreignTelemetry(l.Addr), Action: statusHealthAction{Type: "navigate", Destination: "protection"}})
		} else if !l.Up {
			addReason(statusHealthReason{Code: "lane." + l.Lane + ".down", Severity: "danger", Subject: l.Lane,
				Summary: "the " + l.Lane + " lane is not listening", Action: statusHealthAction{Type: "navigate", Destination: "protection"}})
		}
	}
	if v.Retention.SizePressure == "over_budget" {
		addReason(statusHealthReason{Code: "store.over_soft_limit", Severity: "attention", Subject: "store",
			Summary: storeSizeNotice(v.Retention), Action: statusHealthAction{Type: "navigate", Destination: "settings"}})
	}
	if probeProviders {
		// The same degraded protections Health lists (model, scanner, package
		// index, another copy of openbox): the pill and the setup summary are
		// not "working" while Health is not clean.
		for _, f := range a.protectionFindings(true) {
			if f.Severity == "warn" || f.Severity == "error" {
				if strings.HasPrefix(f.ID, "hooks.") || strings.HasPrefix(f.ID, "lanes.") {
					continue
				}
				addReason(statusHealthReason{Code: f.ID, Severity: map[string]string{"warn": "attention", "error": "danger"}[f.Severity],
					Subject: f.Area, Summary: f.statusSummary(), Action: statusActionForFinding(f)})
			}
		}
	} else {
		addReason(statusHealthReason{Code: "protection.connection_required", Severity: "attention", Subject: "protection",
			Summary: "Set up your agents so Catalyst can check them on this " + deviceWord() + ".", Action: statusHealthAction{Type: "navigate", Destination: "protection"}})
	}
	v.Health = "ok"
	for _, reason := range v.HealthReasons {
		v.Problems = append(v.Problems, reason.Summary)
		if reason.Severity == "danger" {
			v.Health = "error"
		} else if v.Health == "ok" {
			v.Health = "warn"
		}
	}
	return v, nil
}

func (t *statusTool) setRuntime(p lms.ProviderStatus, home string) {
	t.RuntimeSource, t.RuntimeVersion, t.AuthMode = p.RuntimeSource, p.RuntimeVersion, p.AuthMode
	t.SignIn = p.SignIn
	if devconfig.HasBundledProviderRuntimes() {
		// A verified install of the developer's stands in for OpenBox's
		// download; anything else means the download is still needed.
		t.Installed = devconfig.PinnedSource(p.RuntimeSource)
		if !t.Installed {
			t.RuntimeSource = devconfig.RuntimeBundled
		}
		return
	}
	t.Installed = p.RuntimeSource != "" || toolOnMachine(t.Provider, home)
}

func statusActionForFinding(f finding) statusHealthAction {
	if f.Fix != nil && len(f.Fix.Argv) > 0 {
		argv := append([]string(nil), f.Fix.Argv...)
		if len(argv) > 0 && argv[0] == "openbox" {
			argv = argv[1:]
		}
		return statusHealthAction{Type: "cli", Argv: argv, NeedsAdmin: f.Fix.NeedsAdmin,
			PlanPath: f.Fix.PlanPath, NeedsUser: f.Fix.NeedsUser}
	}
	return statusHealthAction{Type: "navigate", Destination: "protection"}
}

// storeBytes is readindex.StoreBytes; a seam so a test can put the store
// past the soft limit without writing a gigabyte.
var storeBytes = readindex.StoreBytes

// storeRetention is the retention projection over the store under home.
func storeRetention(home string, now time.Time, retainDays int) trace.RetentionProjection {
	var size trace.StoreSize
	size.Bytes, size.Err = storeBytes(home)
	return trace.RetentionStatus(now, retainDays, size, devconfig.StoreSoftLimitBytes)
}

// storeSizeNotice is what the app says for storeSoftLimitWarning. It has a
// setting for the window, so it names no command.
func storeSizeNotice(r trace.RetentionProjection) string {
	days := "days"
	if r.RetainDays == 1 {
		days = "day"
	}
	return fmt.Sprintf("Your local history uses %d MiB, more than the suggested %d MiB. Catalyst keeps it for %d %s and deletes nothing early. "+
		"To use less space, keep history for fewer days in Settings.", r.StoreBytes>>20, r.SoftLimitBytes>>20, r.RetainDays, days)
}

// storeSoftLimitWarning is what doctor says when the store is past its
// soft limit. Nothing is deleted for size, so the only way to a smaller
// store is a shorter window.
func storeSoftLimitWarning(r trace.RetentionProjection) string {
	return fmt.Sprintf("the local store holds %d MiB, past its %d MiB soft limit; nothing is deleted early for size, "+
		"so set a shorter retention_days (now %d) with `openbox config set` to keep it smaller",
		r.StoreBytes>>20, r.SoftLimitBytes>>20, r.RetainDays)
}

// statusFromIndex counts today's findings, rule and Catalyst blocks and lists the
// recent blocks from the store: the counts come from SQL and only the newest
// blocks are decoded, so status stays fast however busy the day was. The
// recent list is safety blocks before rule blocks before warnings (WARN,
// which no count includes), each in record order, then newest first.
func statusFromIndex(v *statusView, home string, db *readindex.DB, midnight, since24h time.Time) error {
	blocked := blockedOutcomes
	total, blockedN, err := db.FindingCounts(midnight, blocked, reportOutcomes)
	if err != nil {
		return err
	}
	rows, err := db.NewestFindings(since24h, blocked, statusMaxRecent)
	if err != nil {
		return err
	}
	ruleToday, err := db.EnforcementFindingCount(midnight, []string{verdictBlock, verdictHalt})
	if err != nil {
		return err
	}
	answers := ackAnswers(home)
	// An approval request is a block only while unanswered, which the acks decide.
	if err := db.EachEnforcementLine(midnight, []string{verdictRequireApproval}, 1, false, func(line []byte) bool {
		ruleToday += len(ruleBlocksFromLines([][]byte{line}, midnight, answers))
		return true
	}); err != nil {
		return err
	}
	var blocks []ruleBlock
	if err := db.EachEnforcementLine(since24h, []string{verdictBlock, verdictHalt, verdictRequireApproval}, 0, true, func(line []byte) bool {
		blocks = append(blocks, ruleBlocksFromLines([][]byte{line}, since24h, answers)...)
		return len(blocks) < statusMaxRecent
	}); err != nil {
		return err
	}

	// Warnings a call went on with are listed for the notifications; they are
	// not blocks, and no count includes them.
	var warnings []ruleWarning
	if err := db.EachEnforcementLine(since24h, []string{hookflow.EnforcementVerdictWarn}, 1, true, func(line []byte) bool {
		warnings = append(warnings, ruleWarningsFromLines([][]byte{line}, since24h)...)
		return len(warnings) < statusMaxRecent
	}); err != nil {
		return err
	}

	// Catalyst's own refusals are counted, not listed: the app notifies from the
	// recent list, and the agent's chat has already shown each of these.
	local, err := readLocalBlocks(db, midnight, time.Time{})
	if err != nil {
		return err
	}

	v.Counts.FindingsToday += total
	v.Counts.BlockedToday += blockedN + ruleToday + len(local)
	personal := map[string]bool{}
	anySelected, organizationSelected := false, false
	for _, tool := range v.Tools {
		if tool.Selected {
			anySelected = true
			personal[tool.Provider] = tool.Mode == devconfig.ModeStandalone
			organizationSelected = organizationSelected || !personal[tool.Provider]
		}
	}
	modelOnly := func(tool string) bool {
		if advisory, known := personal[tool]; known {
			return advisory
		}
		// Historical rule decisions sometimes only carry a harness tool name such as Bash.
		return anySelected && !organizationSelected
	}
	for _, r := range rows {
		rec, ok := store.ParseLine(r.Line, r.Ref)
		if !ok {
			continue
		}
		f := findingOf(rec)
		v.Recent = append(v.Recent, statusFinding{ID: f.FindingID, Verdict: "BLOCK", Source: "safety", At: rec.TS.UTC(),
			Summary: strings.TrimSpace(f.Category + " " + f.RuleID), SessionID: rec.SessionRef, ModelOnly: modelOnly(rec.Provider)})
	}
	for _, b := range blocks {
		v.Recent = append(v.Recent, statusFinding{ID: b.ID, Verdict: b.Verdict, Source: "constraint", At: b.At,
			Summary: strings.TrimSpace(b.Rule + " " + b.Path), SessionID: b.SessionID, ModelOnly: modelOnly(b.Tool)})
	}
	for _, w := range warnings {
		v.Recent = append(v.Recent, statusFinding{ID: w.ID, Verdict: hookflow.EnforcementVerdictWarn, Source: w.Source, At: w.At,
			Summary: w.Summary, SessionID: w.SessionID, ModelOnly: w.ModelOnly || modelOnly(w.Tool)})
	}
	return nil
}

// capRecent orders recent findings newest first and keeps the newest
// statusMaxRecent blocks and, apart from them, the newest statusMaxRecent
// warnings, so a burst of warnings never pushes a block out of the list the
// app notifies from.
func capRecent(recent []statusFinding) []statusFinding {
	sort.SliceStable(recent, func(i, j int) bool { return recent[i].At.After(recent[j].At) })
	out := make([]statusFinding, 0, len(recent))
	blocks, warnings := 0, 0
	for _, f := range recent {
		n := &blocks
		if f.Verdict == hookflow.EnforcementVerdictWarn {
			n = &warnings
		}
		if *n < statusMaxRecent {
			*n++
			out = append(out, f)
		}
	}
	return out
}

// openQuestions lists every decision waiting in every session still open,
// oldest first. A goal-drift pause says whether the desktop dialog can
// answer it; a goal ask it cannot carries the reply to type instead.
func openQuestions(db *readindex.DB) []statusQuestion {
	out := []statusQuestion{}
	for _, r := range listSessions(db) {
		waiting, _ := sessionDecisions(r)
		for _, item := range waiting {
			view := statusQuestion{ID: item.QuestionID, SessionID: r.state.SessionID, Tool: r.tool, Target: item.Target,
				RuleText: item.Summary, Reason: item.Reason, At: item.AskedAt}
			if item.Kind == decisionKindDrift {
				view.Kind = item.Kind
				view.DesktopApproval = desktopapproval.Available()
				if !view.DesktopApproval && askIDPattern.MatchString(item.QuestionID) {
					view.Reason = hookflow.AskQuestion(hookflow.Ask{ID: item.QuestionID, Reason: item.Reason})
				}
			}
			out = append(out, view)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// hookRegistrationTimes is when each tool's current OpenBox hooks were
// written: its hook settings file's modification time while they are
// installed. It is zero otherwise, since an interruption is judged on any
// earlier observation.
func hookRegistrationTimes(tools []statusTool) map[string]time.Time {
	since := make(map[string]time.Time, len(tools))
	for _, t := range tools {
		since[t.Provider] = time.Time{}
		if !t.Governed {
			continue
		}
		if info, err := os.Stat(hookFile(t.Provider)); err == nil && info.Mode().IsRegular() {
			since[t.Provider] = info.ModTime()
		}
	}
	return since
}

// toolHints are where each supported tool shows it is on this machine: its
// binary (overridable the way its adapter reads it) and its own config
// directory (overridable by the tool's env var). Either one is enough, because
// an app opened from Finder runs with a PATH that rarely holds ~/.local/bin.
var toolHints = map[string]struct{ binEnv, bin, dirEnv, dir string }{
	"claude-code": {"CLAUDE_BIN", "claude", "CLAUDE_CONFIG_DIR", ".claude"},
	"codex":       {"CODEX_BIN", "codex", "CODEX_HOME", ".codex"},
	"muse":        {"", "muse", "", ""},
}

// toolOnMachine reports whether tool is installed here, whether or not
// OpenBox has set anything up for it yet.
func toolOnMachine(tool, home string) bool {
	h, ok := toolHints[tool]
	if !ok {
		return false
	}
	if toolExecutable(tool, home, os.Getenv) {
		return true
	}
	dir := ""
	if h.dirEnv != "" {
		dir = os.Getenv(h.dirEnv)
	}
	if dir == "" && h.dir != "" && home != "" {
		dir = filepath.Join(home, h.dir)
	}
	if dir == "" {
		return false
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}

// toolExecutable checks for a provider executable without running it.
func toolExecutable(tool, home string, getenv func(string) string) bool {
	h, ok := toolHints[tool]
	if !ok {
		return false
	}
	bin := h.bin
	if h.binEnv != "" {
		if v := getenv(h.binEnv); v != "" {
			bin = v
		}
	}
	if _, err := exec.LookPath(bin); err == nil {
		return true
	}
	if !strings.ContainsRune(bin, os.PathSeparator) {
		for _, dir := range userBinDirs(home) {
			if st, err := os.Stat(filepath.Join(dir, bin)); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				return true
			}
		}
	}
	return false
}

// userBinDirs are where developer tools usually install, which a GUI app's
// PATH leaves out.
func userBinDirs(home string) []string {
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home != "" {
		dirs = append([]string{filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin")}, dirs...)
	}
	return dirs
}

// deviceWord is this computer's word in a sentence: "Mac", "PC", or "computer".
func deviceWord() string {
	switch runtime.GOOS {
	case "darwin":
		return "Mac"
	case "windows":
		return "PC"
	}
	return "computer"
}
