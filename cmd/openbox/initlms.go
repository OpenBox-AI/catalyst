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

func describeProvider(p lms.ProviderStatus) string {
	served := ""
	if p.Served != "" {
		served = " · served " + p.Served
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s (%s) %s %s", p.Selection.Provider, p.Selection.Model, p.Selection.Effort, p.State, p.Reason)) + served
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
