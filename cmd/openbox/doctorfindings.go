package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
)

// `openbox doctor --json` is doctor for the desktop app: every report row
// becomes a finding, and the problems the app can repair carry a stable id
// and the fix: a CLI command the app runs through its allow-list, the admin
// plan it runs through the administrator dialog, or a sentence telling the
// developer what only they can do.

// findingFix is how a finding is repaired.
type findingFix struct {
	Argv       []string `json:"argv,omitempty"`
	NeedsAdmin bool     `json:"needs_admin"`
	PlanPath   string   `json:"plan_path,omitempty"`
	NeedsUser  string   `json:"needs_user,omitempty"`
	// SignIn names the coding tool whose own sign-in, `openbox lms login
	// --provider`, repairs the finding.
	SignIn string `json:"sign_in,omitempty"`
}

// finding is one doctor result.
type finding struct {
	ID       string      `json:"id"`
	Severity string      `json:"severity"` // ok | info | warn | error
	Area     string      `json:"area"`
	State    string      `json:"state,omitempty"`
	Summary  string      `json:"summary"`
	Detail   string      `json:"detail,omitempty"`
	Fix      *findingFix `json:"fix,omitempty"`
}

// doctorCollector gathers findings while the human report runs.
type doctorCollector struct {
	findings []finding
	seen     map[string]int
	last     *finding
	// next is the severity the report set for its next labelled row, where
	// the row's wording alone does not say it (see rowSeverity).
	next string
}

// rowSeverity sets the severity of the next labelled report row, for a row
// whose wording the capitals convention would misread: a coverage gap or a
// tool that is not set up is information, not a passing check.
func (a *app) rowSeverity(severity string) {
	if a.doctor != nil {
		a.doctor.next = severity
	}
}

// rowAlarm marks report rows that name something wrong; the human report
// writes them in capitals.
var (
	rowError = regexp.MustCompile(`^(NOT|FAILED|MISSING|UNREADABLE|PRESENT BUT|BROKEN|DOWN|STALE|REFUSED|BLOCKED)\b`)
	rowWarn  = regexp.MustCompile(`^(WARNING|not-firing|unknown)\b`)
	nonSlug  = regexp.MustCompile(`[^a-z0-9]+`)
)

func slug(s string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "_"), "_")
}

// collectRow records one doctor report row as a finding; a row with no
// label continues the previous finding's detail.
func (c *doctorCollector) collectRow(label, text string) {
	if label == "" {
		if c.last != nil {
			c.last.Detail = strings.TrimSpace(c.last.Detail + " " + strings.TrimSpace(text))
		}
		return
	}
	severity := "ok"
	switch {
	case c.next != "":
		severity, c.next = c.next, ""
	case label == "WARNING" || rowWarn.MatchString(text):
		severity = "warn"
	case rowError.MatchString(text):
		severity = "error"
	}
	id := "report." + slug(label)
	c.seen[id]++
	if n := c.seen[id]; n > 1 {
		id = fmt.Sprintf("%s_%d", id, n)
	}
	c.findings = append(c.findings, finding{ID: id, Severity: severity, Area: "report", Summary: label + ": " + text})
	c.last = &c.findings[len(c.findings)-1]
}

func (c *doctorCollector) add(f finding) {
	c.findings = append(c.findings, f)
	c.last = nil
}

// runDoctorJSON runs the full doctor with its human text discarded, then
// adds the repairable findings, and prints one document.
func (a *app) runDoctorJSON() int {
	c := &doctorCollector{seen: map[string]int{}}
	stdout := a.stdout
	a.stdout = io.Discard
	a.doctor = c
	code := a.runDoctorReport()
	a.doctor = nil
	a.stdout = stdout
	a.repairableFindings(c)
	if err := a.printDocumentTo(stdout, map[string]any{"findings": c.findings}); err != nil {
		return a.errorf("%v", err)
	}
	return code
}

// initFixArgv is the init that repairs tool's install, in the mode it is in.
func initFixArgv(tool string) []string {
	argv := []string{"openbox", "init", "--json", "--provider", tool}
	if p, err := devconfig.DevConfigPathFor(tool); err == nil {
		if cfg, err := devconfig.Load(p); err == nil && cfg.Mode == devconfig.ModeStandalone {
			argv = append(argv, "--standalone")
		}
	}
	return argv
}

// adminPendingFix repairs a pending system proxy change. The recorded plan is
// offered only while admin-apply would still accept it; with a governed tool,
// `init` is offered too, since it writes a fresh plan and the app can run that
// one however long the finding was on screen. Nil when neither is possible.
func adminPendingFix(osHome, planID string, tools []string, now time.Time) *findingFix {
	fix := &findingFix{}
	if len(tools) > 0 {
		fix.Argv = initFixArgv(tools[0])
		fix.NeedsAdmin = true
	}
	if planID != "" {
		path := filepath.Join(activation.AdminDir(osHome), "plan-"+planID+".json")
		if p, err := activation.LoadOwnAdminPlan(path, osHome); err == nil && p.CheckFresh(now) == nil {
			if p.Purpose != activation.AdminPurposeDeactivate {
				fix.NeedsAdmin, fix.PlanPath = true, path
			} else if readRelayConsent(osHome) == relayDeclined {
				// init cannot finish turning the relay off, and the app raises
				// a removal only for the command that asks for one.
				fix.NeedsAdmin, fix.Argv = true, []string{"openbox", "relay", "disable", "--json"}
			}
		}
	}
	if fix.Argv == nil && fix.PlanPath == "" {
		return nil
	}
	return fix
}

// repairableFindings are the problems the app can offer a fix for, each
// checked from local state with a stable id.
func (a *app) repairableFindings(c *doctorCollector) {
	for _, f := range a.protectionFindings(false) {
		c.add(f)
	}
}

// protectionFindings are the degraded protections both doctor and status
// report, from local state and loopback probes only, so the app's health
// pill, its setup summary and Health agree. forStatus adds the scanner's own
// probe, which doctor's report already carries as a row, and lets status, which
// the app polls, reuse a provider check from the last minute; doctor always
// checks fresh.
func (a *app) protectionFindings(forStatus bool) []finding {
	var out []finding
	tools := installedTools()
	for _, tool := range tools {
		// An older install's hooks in the developer's own settings still run,
		// but the agent can remove them: the move to the administrator-owned
		// file is asked for until it is done, never left half-way.
		if state, _, detail := toolHookState(tool); state == hookStateNeedsMigration {
			out = append(out, finding{ID: "hooks." + slug(tool) + "_needs_admin_install", Severity: "warn", Area: "hooks",
				State: state, Summary: tool + "'s OpenBox hooks are " + detail,
				Fix: &findingFix{Argv: initFixArgv(tool)}})
		}
		if !hooksInstalled(tool) {
			out = append(out, finding{ID: "hooks." + slug(tool) + "_missing", Severity: "error", Area: "hooks",
				Summary: tool + " is set up but its OpenBox hooks are not installed; its sessions are not governed",
				Fix:     &findingFix{Argv: initFixArgv(tool)}})
		}
	}

	// Approvals are signed with a key the agent cannot read; without it
	// every allow reply and acknowledgement is refused, the vault takes no
	// secret, and on macOS Jev is off (its worker signs each score).
	if len(tools) > 0 {
		if err := approvalKeyReady(); err != nil {
			out = append(out, finding{ID: "approvals.key_unavailable", Severity: "warn", Area: "approvals",
				Summary: "Catalyst can’t check your approvals right now, so it will keep paused actions blocked until this is fixed.",
				Detail:  err.Error(), Fix: &findingFix{Argv: initFixArgv(tools[0]), NeedsAdmin: true}})
		}
	}

	// Only doctor asks the engine: status is polled, and this starts a process.
	if len(tools) > 0 && !forStatus {
		if reason := jevKeyProblem(); reason != "" {
			out = append(out, finding{ID: "jev.key_unavailable", Severity: "warn", Area: "approvals",
				Summary: jevOffSummary, Detail: reason, Fix: &findingFix{NeedsUser: jevOffFix}})
		}
	}

	osHome := a.homeDir()
	if len(tools) > 0 {
		for _, lane := range activation.ActiveLanes(osHome) {
			addr := map[activation.Lane]string{activation.LaneGateway: "127.0.0.1:8788",
				activation.LaneTelemetry: "127.0.0.1:8789", activation.LaneTransport: "127.0.0.1:8790"}[lane]
			if up, _ := portOccupied(addr); !up {
				out = append(out, finding{ID: "lanes." + string(lane) + "_down", Severity: "error", Area: "lanes",
					Summary: fmt.Sprintf("Part of Catalyst (%s) isn’t running.", lane),
					Detail:  fmt.Sprintf("the %s lane is not listening on %s", lane, addr),
					Fix:     &findingFix{Argv: initFixArgv(tools[0])}})
			}
		}
		// Every tool exports to this one port, whichever settings file says so.
		if up, _ := portOccupied(telemetry.DefaultAddr); up && telemetryListenerFn(telemetry.DefaultAddr) == listenerForeign {
			out = append(out, finding{ID: "lanes.telemetry_foreign", Severity: "error", Area: "lanes",
				Summary: "Another program has taken the place of Catalyst’s telemetry service.",
				Detail:  foreignTelemetry(telemetry.DefaultAddr)})
		}
	}

	if entry, err := activation.LoadSystemEntry(osHome); err == nil && entry != nil && (entry.Pending || entry.AdminPlan != "" || entry.Failed) {
		f := finding{ID: "system_proxy.admin_pending", Severity: "warn", Area: "system_proxy",
			Summary: "Browser chats setup is waiting for an administrator password.", Detail: entry.Reason}
		f.Fix = adminPendingFix(osHome, entry.AdminPlan, tools, time.Now())
		out = append(out, f)
	}

	if home, err := devconfig.Home(); err == nil && len(tools) > 0 {
		dir := store.Dir(home)
		if forStatus && standaloneTool(tools) != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, err := doctorScannerStatus(ctx, store.SocketPath(dir))
			cancel()
			if err != nil {
				out = append(out, finding{ID: "scanner.not_running", Severity: "error", Area: "scanner",
					Summary: "Catalyst’s safety checks aren’t running, so risky actions aren’t being flagged.",
					Detail:  err.Error(),
					Fix:     &findingFix{Argv: initFixArgv(standaloneTool(tools))}})
			}
		}
	}

	out = append(out, inferenceFindings(a.providers(!forStatus))...)

	if m := devconfig.Managed(); m.Present {
		out = append(out, finding{ID: "managed.settings", Severity: map[bool]string{true: "ok", false: "error"}[m.Readable], Area: "managed",
			Summary: "Your organization controls these settings. Ask your administrator to change them.",
			Detail:  m.Path,
			Fix:     &findingFix{NeedsUser: "Ask your administrator to change these settings."}})
	}

	if f, ok := multipleInstalls(); ok {
		out = append(out, f)
	}
	return out
}

// jevKeyProblem is why Jev cannot sign its scores on this machine, or "".
func jevKeyProblem() string { return lms.JevKeyProblem(context.Background()) }

const (
	jevOffSummary = "Jev, the on-device safety check, is off because it can’t read the approval key."
	jevOffFix     = "Unlock your login keychain (sign in at this Mac; a remote session can leave it locked), then run openbox doctor again. If Jev is still off, run openbox init again."
)

// standaloneTool is the first of tools set up in standalone mode, the ones
// the resident scanner serves, or "".
func standaloneTool(tools []string) string {
	for _, tool := range tools {
		if p, err := devconfig.DevConfigPathFor(tool); err == nil {
			if cfg, err := devconfig.Load(p); err == nil && cfg.Mode == devconfig.ModeStandalone {
				return tool
			}
		}
	}
	return ""
}

// multipleInstalls reports a hook-recorded CLI, or an openbox on PATH, that
// is not the stable copy at ~/.local/bin/openbox the app installs. The Claude
// Code installer's own copy in its plugin bundle is not another openbox while
// it is the same build as the stable copy: init places it there on purpose.
func multipleInstalls() (finding, bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return finding{}, false
	}
	stable := stableCLIPath(home)
	var others []string
	if audit, err := providers.AuditHooks(providers.ClaudeUserSettingsPath()); err == nil {
		for _, e := range audit.Engines {
			if !ownHookEngine(e, home) {
				others = append(others, e+" (Claude Code hooks)")
			}
		}
	}
	if p, err := exec.LookPath("openbox"); err == nil && filepath.Clean(p) != stable {
		others = append(others, p+" (PATH)")
	}
	if len(others) == 0 {
		return finding{}, false
	}
	return finding{ID: "cli.multiple_installs", Severity: "warn", Area: "cli",
		Summary: "Another copy of Catalyst is installed. Remove the older one.",
		Detail:  "besides " + stable + ": " + strings.Join(others, "; "),
		Fix:     &findingFix{Argv: initFixArgv(firstNonEmptyStr(append(installedTools(), string(provider.ClaudeCode))...))}}, true
}

// stableCLIPath is the copy of openbox the app installs and keeps current.
func stableCLIPath(home string) string { return obgit.StableCLIPath(home) }

// claudePluginEngine is where the Claude Code installer copies the hook
// engine, inside OpenBox's own plugin bundle.
func claudePluginEngine(home string) string {
	return filepath.Join(home, ".claude", "plugins", "openbox-observe", "bin", "openbox")
}

// ownHookEngine reports whether a hook runs OpenBox's own current CLI: the
// stable copy itself, the administrator-owned engine when it is byte-for-byte
// the engine an install copies there, or an older install's plugin bundle
// copy when it is byte-for-byte the stable copy (or, with no stable copy,
// this binary). A copy from another build is not current, and re-running init
// replaces it.
func ownHookEngine(engine, home string) bool {
	engine = filepath.Clean(engine)
	stable := stableCLIPath(home)
	if engine == stable {
		return true
	}
	if engine == devconfig.AdminEnginePath() {
		// Status compares engine bytes even when this CLI is the user-local
		// copy and its install-time companions remain in the desktop app.
		source, err := engineSourceFn()
		return err == nil && cachedSameContents(engine, source)
	}
	if engine != claudePluginEngine(home) {
		return false
	}
	ref := stable
	if !fileExists(ref) {
		exe, err := os.Executable()
		if err != nil {
			return false
		}
		ref = exe
	}
	return cachedSameContents(engine, ref)
}

// inferenceFindings summarize each provider as its name and model alone, which
// Health shows as the title; the state is the detail and the next step the fix.
func inferenceFindings(statuses []lms.ProviderStatus) []finding {
	var fs []finding
	for _, p := range statuses {
		if p.State == lms.StateAvailable {
			fs = append(fs, finding{ID: "inference." + p.Selection.Provider + ".ready", Severity: "ok", Area: "lms", Summary: providerName(p), Detail: providerState(p)})
		} else {
			f := finding{ID: "inference." + p.Selection.Provider + ".unavailable", Severity: "warn", Area: "lms", Summary: providerName(p), Detail: providerState(p),
				Fix: &findingFix{NeedsUser: providerReason(p)}}
			switch {
			case p.SignIn == lms.SignedOut:
				f.Fix.SignIn = p.Selection.Provider
			case p.SignIn == "" && lms.SignInUnknown(p.Reason):
				// A check that did not answer is what happened, not an
				// instruction to the developer.
				f.Fix, f.Detail = nil, p.Reason
			}
			fs = append(fs, f)
		}
	}
	return fs
}

// statusSummary is f on the one line status has for it. An inference finding
// names only the model in its summary, so its state and next step are added.
func (f finding) statusSummary() string {
	if f.Area != "lms" {
		return f.Summary
	}
	line := f.Summary + ": " + f.Detail
	if f.Fix != nil && f.Fix.NeedsUser != "" {
		line += " (" + f.Fix.NeedsUser + ")"
	}
	return line
}
