package main

import (
	"fmt"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// adminHooksPlanCommand combines all selected agents into one approval.
const adminHooksPlanCommand = "admin-hooks-plan"

// Machine error codes of admin-hooks-plan, which the desktop maps to its own
// words: the engine this app would install fails its signature check, the
// list of agents is not one setup can install hooks for, the administrator
// prompt this command raised itself (Windows) was declined, or this account
// cannot become an administrator. The last two also end init's hooks step.
const (
	errCodeEngineSignature = "engine_signature"
	errCodeBadProviders    = "bad_providers"
	errCodeCancelled       = "cancelled"
	errCodeNotAdmin        = "not_admin"
)

// engineSourceCheckFn checks, as the developer, the engine an install would
// copy: its signature and hardened runtime (verifyDesktopEngineSource). A seam,
// because a test's stand-in engine is not signed.
var engineSourceCheckFn = verifyDesktopEngineSource

// runAdminHooksPlan is `openbox admin-hooks-plan --providers a,b --json`. It
// builds, in one install_hooks plan, every administrator change the chosen
// agents need: the administrator-owned engine, the approval key and each
// agent's managed hooks, so a first run asks for the password once. The plan
// is left pending for the app's administrator dialog on macOS. Desktop
// invokes it after local initialization and model preparation finish.
//
// The engine is checked before the plan is written, as the developer's own
// account can: a build whose engine the elevated step would refuse is
// reported (engine_signature) before anyone is asked for a password.
func (a *app) runAdminHooksPlan(args []string) int {
	fs := a.newFlagSet(adminHooksPlanCommand)
	enrollment := fs.Bool("enrollment", false, "prepare organization signing before Desktop registration")
	list := fs.String("providers", "", "comma-separated agents: "+strings.Join(provider.Supported(), "|"))
	if _, ok := parseFlags(fs, args); !ok || fs.NArg() != 0 {
		return exitUsage
	}
	if code, stop := a.refuseInAgentSession("openbox " + adminHooksPlanCommand); stop {
		return code
	}
	var tools []string
	if *enrollment {
		if a.desktopSetup == nil || len(a.desktopSetup.Selected) == 0 || len(a.desktopSetup.Providers) != 0 || *list != "" {
			return a.machineError(errCodeBadProviders, exitUsage, "enrollment requires a new Desktop setup before agent initialization")
		}
	} else {
		var err error
		tools, err = parseProviderList(*list)
		if err != nil {
			return a.machineError(errCodeBadProviders, exitUsage, err.Error())
		}
	}
	source, err := engineSourceWithCompanions()
	if err != nil {
		return a.errorf("cannot find the engine to install: %v", err)
	}
	if runtime.GOOS == "darwin" {
		if err := engineSourceCheckFn(source); err != nil {
			return a.machineError(errCodeEngineSignature, exitError,
				fmt.Sprintf("this copy of OpenBox cannot install its engine: %v. Nothing was changed", err))
		}
	}
	ops, err := engineInstallOps(source)
	if err != nil {
		return a.machineError(errCodeEngineSignature, exitError,
			fmt.Sprintf("cannot install %s as the hook engine: %v. Nothing was changed", source, err))
	}
	keyOps, err := approvalKeyInstallOps(devconfig.AdminEnginePath())
	if err != nil {
		return a.errorf("%v. Nothing was changed", err)
	}
	hooked := hooksToInstall(tools)
	if len(hooked) == 0 && len(keyOps) == 0 && (a.desktopSetup == nil || !usesManagedEngine(tools)) {
		// No managed hook runs the engine, so it is not copied on its own: a
		// later step that needs it brings it.
		ops = nil
	}
	ops = append(ops, managedInstallOps(hooked)...)
	ops = append(ops, keyOps...)
	a.resultFields["tools"] = tools
	if len(ops) == 0 {
		a.resultFields["needs_admin"] = false
		a.row("hooks", "nothing needs an administrator: %s", strings.Join(tools, ", "))
		return exitOK
	}
	plan := activation.AdminPlan{Purpose: activation.AdminPurposeInstallHooks, Ops: ops}
	if a.desktopSetup != nil {
		plan.SetupID = a.desktopSetup.ID
		plan.JevModel = a.desktopSetup.JevModel
	}
	if !a.runHooksPlan(plan, hooked) {
		return exitError
	}
	a.resultFields["needs_admin"] = a.adminPending
	return exitOK
}

// hooksToInstall is the agents among tools whose administrator-owned hooks
// are missing or out of date. An agent with no admin lane here (Muse on
// macOS) keeps its hooks in the developer's own settings, which init writes.
func hooksToInstall(tools []string) []string {
	var out []string
	for _, tool := range tools {
		if !devconfig.ManagedHooksFileHere(tool).HasLane() {
			continue
		}
		if managedUpToDate(tool) && !userHooksLeft(tool) {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// parseProviderList reads --providers: known agents, each once, in the order
// given.
func parseProviderList(list string) ([]string, error) {
	var tools []string
	for _, raw := range strings.Split(list, ",") {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if _, err := providers.Lookup(name); err != nil {
			return nil, fmt.Errorf("--providers: %q is not an agent OpenBox protects (one of: %s)", name, strings.Join(provider.Supported(), ", "))
		}
		if !slices.Contains(tools, name) {
			tools = append(tools, name)
		}
	}
	if len(tools) == 0 {
		return nil, fmt.Errorf("--providers names no agent (one of: %s)", strings.Join(provider.Supported(), ", "))
	}
	return tools, nil
}

// Existing managed hooks also need the engine, even when their files are current.
func usesManagedEngine(tools []string) bool {
	return slices.ContainsFunc(tools, func(tool string) bool { return devconfig.ManagedHooksFileHere(tool).HasLane() })
}
