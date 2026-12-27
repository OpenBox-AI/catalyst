package main

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

var lmsGOOS = runtime.GOOS
var modelProviders = func() []lms.ProviderStatus {
	cfg, err := lms.LoadInference()
	if err != nil {
		return []lms.ProviderStatus{{State: lms.CodeModelNotReady, Reason: err.Error()}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// Desktop inventory should show the same CLI a new session would use,
	// even before the user has saved a selection on this machine.
	if devconfig.HasBundledProviderRuntimes() {
		return lms.SetupProviderStatuses(ctx, cfg)
	}
	return lms.ProviderStatuses(ctx, cfg)
}

// Settings uses the full inventory for its model picker. Health reports only
// installed providers, including an installed runtime that failed verification.
func installedModelProviders() []lms.ProviderStatus {
	inventory := modelProviders()
	statuses := make([]lms.ProviderStatus, 0, len(inventory))
	for _, p := range inventory {
		if !p.NotInstalled {
			statuses = append(statuses, p)
		}
	}
	return statuses
}

// describeProvider is one provider's status on one line of text.
func describeProvider(p lms.ProviderStatus) string {
	line := providerName(p) + ": " + providerState(p)
	if reason := providerReason(p); reason != "" {
		line += " (" + reason + ")"
	}
	return line
}

func providerName(p lms.ProviderStatus) string {
	if p.Selection.Provider == "" {
		return "inference settings"
	}
	return fmt.Sprintf("%s %s (%s)", p.Selection.Provider, p.Selection.Model, p.Selection.Effort)
}

// providerState words the state for people. JSON output keeps the code.
func providerState(p lms.ProviderStatus) string {
	state := "unavailable"
	switch {
	case p.State == lms.StateAvailable:
		state = "available"
	case p.SignIn == lms.SignedOut:
		state = "signed out"
	case p.State == lms.CodeModelNotReady:
		state = "not ready"
	case p.State == lms.CodeRateLimited:
		state = "temporarily unavailable"
	}
	if p.Served != "" {
		state += " · served " + p.Served
	}
	return state
}

// providerReason is why the provider cannot be used, or what to do about it.
// A failed request that left no message has its code as the reason.
func providerReason(p lms.ProviderStatus) string {
	switch {
	case p.Reason == "" || p.Reason != p.State:
		return strings.TrimPrefix(p.Reason, p.Selection.Provider+": ")
	case p.State == lms.CodeRateLimited:
		return "quota or rate limit reached"
	}
	return "the last request to this model failed"
}

const noInferenceProviders = "no inference providers installed"

func summarizeProviders(statuses []lms.ProviderStatus) string {
	if len(statuses) == 0 {
		return noInferenceProviders
	}
	var parts []string
	for _, p := range statuses {
		parts = append(parts, describeProvider(p))
	}
	return strings.Join(parts, ", ")
}

func (a *app) setupLMS(home string) {
	a.reportLMS()
	if pol, err := devconfig.ResolveLocalConstraintsPolicy(); err != nil {
		fmt.Fprintln(a.stderr, err)
	} else {
		a.row("goal memory", "%s (%s)", onOff(pol.Enabled), pol.Action)
	}
}
func legacyModelPath(file string) (string, error) {
	h, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, file), nil
}

var lmsSocketPathFn = func() (string, error) { return legacyModelPath("lms.sock") }

func lmsBootout(spec laneservice.Spec, home string) error {
	if err := captureSetupService(identityOf(spec, home)); err != nil {
		return err
	}
	return stopLaunchdJob(spec.LaunchdLabel(home), spec.LaunchdPath(home))
}
