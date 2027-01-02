package main

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// The local telemetry and relay ports are fixed, and a coding tool cannot tell
// which account answers there. On a Mac that several accounts use, another one
// can hold a port while the service is down and receive what the tool sends.
// Setup therefore sends no content there and does not turn the relay on.

const sharedMacRelayProblem = "This Mac has more than one login account, and another one could receive what the relay carries. " +
	"The relay is only for a Mac that one person uses."

// firstLoginUID is the first user ID macOS gives to a person's account.
const firstLoginUID = 500

// sharedMacFn reports whether another person can log in to this Mac. Accounts
// that cannot be listed count as shared. A seam: tests stand in.
var sharedMacFn = func() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return sharedMac(ctx, activation.ExecRunner)
}

func sharedMac(ctx context.Context, run activation.Runner) bool {
	ids, err := run(ctx, "/usr/bin/dscl", ".", "-list", "/Users", "UniqueID")
	if err != nil {
		return true
	}
	// Hidden accounts are an administrator's own. A list that cannot be read
	// hides none.
	hidden := map[string]bool{}
	if out, err := run(ctx, "/usr/bin/dscl", ".", "-list", "/Users", "IsHidden"); err == nil {
		for line := range strings.SplitSeq(string(out), "\n") {
			if f := strings.Fields(line); len(f) == 2 && (f[1] == "1" || strings.EqualFold(f[1], "yes") || strings.EqualFold(f[1], "true")) {
				hidden[f[0]] = true
			}
		}
	}
	people := 0
	for line := range strings.SplitSeq(string(ids), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || hidden[f[0]] {
			continue
		}
		if uid, err := strconv.Atoi(f[1]); err == nil && uid >= firstLoginUID {
			people++
		}
	}
	if people != 1 {
		return true
	}
	// The guest account has a system ID, and anyone can log in to it.
	if out, err := run(ctx, "/usr/bin/defaults", "read", "/Library/Preferences/com.apple.loginwindow", "GuestEnabled"); err == nil {
		if v := strings.TrimSpace(string(out)); v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes") {
			return true
		}
	}
	// A Mac bound to a directory lets that directory's people log in, and
	// none of them is in the local list.
	if out, err := run(ctx, "/usr/bin/dscl", "/Search", "-read", "/", "CSPSearchPath"); err == nil {
		for _, node := range strings.Fields(strings.TrimPrefix(strings.TrimSpace(string(out)), "CSPSearchPath:")) {
			if strings.HasPrefix(node, "/") && node != "/Local/Default" && node != "/BSD/local" {
				return true
			}
		}
	}
	return false
}

// disconnectSharedCodex leaves Codex's own telemetry off on a shared Mac, and
// turns off what an earlier setup connected: it always carries the arguments
// and output of tools. Its hooks keep recording and checking. Muse Code's
// telemetry carries no content and stays connected.
func (a *app) disconnectSharedCodex() error {
	if _, err := providers.RemoveCodexOtel(providers.CodexConfigTOMLPath()); err != nil {
		return err
	}
	a.row("telemetry", "off for Codex: this Mac has more than one login account, and another one could receive tool content. Hooks still record and check")
	return nil
}

// sharedTelemetryContent names the tools that still send content to the local
// port, from a setup before this Mac had another account.
func sharedTelemetryContent(home string) []string {
	var tools []string
	env := activation.CurrentEnv(claudeSettingsPath(home))
	if laneRouted(home, activation.LaneTelemetry) {
		for _, key := range activation.TelemetryContentKeys {
			if env[key] == "1" {
				tools = append(tools, string(provider.ClaudeCode))
				break
			}
		}
	}
	if providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		tools = append(tools, string(provider.Codex))
	}
	return tools
}

// stopSharedContent ends what an earlier setup still sends once this Mac has
// another account, and names the tools it changed. A tool reads its settings
// when it starts, so a session that is open keeps sending until it ends.
// codexConfig is empty where Codex is not connected.
func stopSharedContent(home, claudeSettings, codexConfig string) (stopped []string, err error) {
	claude := false
	env := activation.CurrentEnv(claudeSettings)
	for _, key := range activation.TelemetryContentKeys {
		claude = claude || env[key] == "1"
	}
	codex := codexConfig != "" && providers.HasOwnedCodexOtel(codexConfig)
	if !claude && !codex || !sharedMacFn() {
		return nil, nil
	}
	var errs []error
	if claude {
		if changed, err := activation.StopTelemetryContent(home, claudeSettings); err != nil {
			errs = append(errs, err)
		} else if changed {
			stopped = append(stopped, string(provider.ClaudeCode))
		}
	}
	if codex {
		if changed, err := providers.RemoveCodexOtel(codexConfig); err != nil {
			errs = append(errs, err)
		} else if changed {
			stopped = append(stopped, string(provider.Codex))
		}
	}
	return stopped, errors.Join(errs...)
}

// sharedContentInterval is how often the telemetry service looks for a new
// account on this Mac.
const sharedContentInterval = time.Hour

// stopSharedContentWhileRunning runs stopSharedContent when the telemetry
// service starts and then every hour, until ctx ends.
func stopSharedContentWhileRunning(ctx context.Context, home, claudeSettings, codexConfig string, logf func(string, ...any)) {
	for {
		stopped, err := stopSharedContent(home, claudeSettings, codexConfig)
		if len(stopped) > 0 {
			logf("openbox telemetry: this Mac has more than one login account, so %s no longer sends prompts and tool content here. Sessions that are open keep their settings until they restart",
				strings.Join(stopped, " and "))
		}
		if err != nil {
			logf("openbox telemetry: could not stop content on a Mac with more than one login account: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(sharedContentInterval):
		}
	}
}

// reportSharedMac is doctor's warning about a Mac that became shared after
// setup.
func (a *app) reportSharedMac(home string) {
	tools := sharedTelemetryContent(home)
	relayOn := runtime.GOOS == "darwin" && readRelayConsent(home) == relayGranted
	if len(tools) == 0 && !relayOn || !sharedMacFn() {
		return
	}
	if len(tools) > 0 {
		a.row("WARNING", "this Mac has more than one login account, and another one could receive the prompts and tool content that %s sends to %s. "+
			"The telemetry service turns this off within an hour while it runs. To do it now, run `openbox init --provider <tool>` for each", strings.Join(tools, ", "), "the local telemetry port")
		traceDoctorFinding("telemetry:shared-mac", "content", strings.Join(tools, " "))
	}
	if relayOn {
		a.row("WARNING", "%s Run `openbox relay disable`", sharedMacRelayProblem)
		traceDoctorFinding("relay:shared-mac", "on", "")
	}
}
