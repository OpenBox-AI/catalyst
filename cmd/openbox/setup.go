package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

type setupInput struct {
	OwnerPID  int                     `json:"owner_pid"`
	Files     []setuptransaction.File `json:"files"`
	Args      []string                `json:"args"`
	Input     json.RawMessage         `json:"input"`
	Providers []string                `json:"providers"`
}

func (a *app) runSetup(args []string) int {
	if len(args) == 0 {
		return a.errorf("setup needs a subcommand")
	}
	op := args[0]
	fs := a.newFlagSet("setup " + op)
	id := fs.String("transaction", "", "setup attempt")
	asJSON := fs.Bool("json", false, "machine output")
	var startupDeadlineMS int64
	if op == "restart-lanes" || op == "ensure-resources" {
		fs.Int64Var(&startupDeadlineMS, "startup-deadline-ms", 0, "desktop startup deadline in Unix milliseconds")
	}
	if _, ok := parseFlags(fs, args[1:]); !ok || fs.NArg() != 0 || !*asJSON {
		return exitUsage
	}
	if op == "outcome" {
		home, e := devconfig.Home()
		if e != nil {
			return a.errorf("%v", e)
		}
		dir, e := setuptransaction.Path(home, *id)
		if e != nil {
			return a.errorf("%v", e)
		}
		s, e := setuptransaction.Read(dir)
		if e != nil {
			return a.errorf("%v", e)
		}
		return a.printDocument(map[string]any{"transaction": s.ID, "status": s.Status, "verified": s.Verified, "remote_cleanup_required": s.Registrations, "admin_cleanup_required": adminCleanupRequired(s)})
	}
	if op == "admin-cleanup" {
		if *id != "" {
			return exitUsage
		}
		return a.setupAdminCleanup()
	}
	if op == "runtime" {
		if *id != "" {
			return exitUsage
		}
		return a.setupRuntime()
	}
	if op == "protection-attempt" {
		return a.runProtectionAttempt()
	}
	if op == "managed-engine" || op == "update-managed-engine" || op == "recover-managed-engine" {
		if *id != "" {
			return exitUsage
		}
		return a.desktopManagedEngineAction(op == "update-managed-engine", op == "recover-managed-engine")
	}
	if op == "auto-update-managed-engine" {
		if *id != "" {
			return exitUsage
		}
		return a.autoUpdateManagedEngine()
	}
	if op == "prerequisites" {
		return a.setupPrerequisites()
	}
	if op == "pending" {
		doc, err := setupPending()
		if err != nil {
			return a.errorf("%v", err)
		}
		return a.printDocument(doc)
	}
	if op == "check-lanes" {
		if *id != "" {
			return exitUsage
		}
		a.repairCodexConfig()
		needed, err := a.desktopLanesNeedReconcile()
		if err != nil {
			return a.errorf("%v", err)
		}
		return a.printDocument(map[string]any{"event": "result", "ok": true, "needs_reconcile": needed})
	}
	var deadline time.Time
	if startupDeadlineMS != 0 {
		now := time.Now()
		remaining := time.UnixMilli(startupDeadlineMS).Sub(now)
		if remaining <= 0 || remaining > time.Minute {
			return a.errorf("OpenBox startup readiness deadline expired or is invalid")
		}
		deadline = now.Add(remaining)
	}
	if op == "ensure-resources" {
		if *id != "" {
			return exitUsage
		}
		if code, stop := a.refuseInAgentSession("openbox setup"); stop {
			return code
		}
		status, err := a.ensureResources(deadline)
		if err != nil {
			return a.errorf("ensure resource service: %v", err)
		}
		return a.printDocument(map[string]any{"event": "result", "ok": true, "status": status})
	}
	if op == "restart-lanes" {
		if *id != "" {
			return exitUsage
		}
		if code, stop := a.refuseInAgentSession("openbox setup"); stop {
			return code
		}
		if err := a.restartDesktopLanes(deadline); err != nil {
			return a.errorf("%v", err)
		}
		return a.printDocument(map[string]any{"event": "result", "ok": true})
	}
	if !slices.Contains([]string{"begin", "run", "verify", "commit", "rollback", "prepare-jev"}, op) {
		return a.errorf("unknown setup subcommand")
	}
	if code, stop := a.refuseInAgentSession("openbox setup"); stop {
		return code
	}
	var in setupInput
	input := a.stdin
	if input == nil {
		input = strings.NewReader("")
	}
	raw, err := io.ReadAll(io.LimitReader(input, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return a.errorf("setup input exceeds its limit or cannot be read")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil && err != io.EOF {
		return a.errorf("setup input: %v", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return a.errorf("setup input must contain exactly one object")
	}
	if err := validateSetupInput(op, raw); err != nil {
		return a.errorf("setup input: %v", err)
	}
	if len(in.Files) > 5 {
		return a.errorf("too many native setup files")
	}
	for _, f := range in.Files {
		if !filepath.IsAbs(f.Path) || (f.Source != "" && !filepath.IsAbs(f.Source)) || ((f.Source != "") == (f.Content != nil)) {
			return a.errorf("each native setup file needs an absolute path and exactly one source or content")
		}
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v", err)
	}
	result := func(fields map[string]any) int {
		fields["transaction"] = *id
		if err := machine.NewWriter(a.stdout).Result(true, fields); err != nil {
			return exitError
		}
		return exitOK
	}
	fail := func(err error) int { a.enterMachineMode(); return a.finishMachine(a.errorf("%v", err)) }
	if op == "begin" {
		if readRelayConsent(a.homeDir()) == relayGranted || currentRelayStatus(a.homeDir()).Active {
			return fail(errors.New("this existing system relay requires an administrator-controlled update that onboarding cannot automatically undo; keep using your current installation or turn off Relay in Settings before starting setup; no changes were made"))
		}
		if !setupProcessAlive(in.OwnerPID) {
			return fail(errors.New("desktop setup owner is not running"))
		}
		var model string
		if in.Providers != nil {
			tools, e := parseProviderList(strings.Join(in.Providers, ","))
			if e != nil || !slices.Equal(tools, in.Providers) {
				return fail(errors.New("invalid setup agents"))
			}
			model, err = setupJevModel(tools)
			if err != nil {
				return fail(err)
			}
		}
		*id, err = setuptransaction.Begin(home, in.OwnerPID, in.Files)
		if err != nil {
			return fail(err)
		}
		dir, _ := setuptransaction.Path(home, *id)
		if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error {
			s.OwnerIdentity = setupProcessIdentity(in.OwnerPID)
			s.Selected = in.Providers
			s.JevModel = model
			return nil
		}); err != nil {
			return fail(err)
		}
		if err = startSetupWatchdog(*id); err != nil {
			_ = a.rollbackSetup(dir)
			return fail(err)
		}
		return result(map[string]any{"prepare_jev": model != ""})
	}
	dir, err := setuptransaction.Path(home, *id)
	if err != nil {
		return fail(err)
	}
	s, err := setuptransaction.Read(dir)
	if err != nil {
		return fail(err)
	}
	if op == "prepare-jev" {
		if err := a.prepareSetupJev(dir, s); err != nil {
			return fail(err)
		}
		return result(map[string]any{})
	}
	if op == "rollback" {
		if err := a.rollbackSetup(dir); err != nil {
			return fail(err)
		}
		// The rollback restores only what the developer owns. Administrator-owned
		// hooks an attempt installed stay, and the document names them.
		return result(map[string]any{"rolled_back": true, "remote_cleanup_required": s.Registrations, "admin_cleanup_required": adminCleanupRequired(s)})
	}
	guard := flock.New(filepath.Join(dir, "operation.lock"))
	locked, err := guard.TryLock()
	if err != nil || !locked {
		return fail(errors.New("another setup operation is running"))
	}
	defer guard.Unlock()
	// Recovery can finish after the initial read but before this lock is
	// acquired. Never apply an operation using that stale active snapshot.
	s, err = setuptransaction.Read(dir)
	if err != nil {
		return fail(err)
	}
	if s.Status != "active" {
		return fail(fmt.Errorf("setup is %s", s.Status))
	}
	if !setupSameProcess(s.OwnerPID, s.OwnerIdentity) {
		if s.WorkerPID != 0 && s.WorkerPID != os.Getpid() && setupSameProcess(s.WorkerPID, s.WorkerIdentity) {
			return fail(errors.New("setup operation must stop before recovery"))
		}
		_ = a.rollbackSetupLocked(dir)
		return fail(errors.New("desktop setup owner exited"))
	}
	switch op {
	case "run":
		combined := slices.Equal(in.Args, []string{adminHooksPlanCommand}) && len(s.Selected) > 0 && slices.Equal(s.Providers, s.Selected)
		enrollment := slices.Equal(in.Args, []string{adminHooksPlanCommand, "--enrollment"}) && len(s.Selected) > 0 && len(s.Providers) == 0
		if combined {
			in.Args = []string{adminHooksPlanCommand, "--providers", strings.Join(s.Selected, ",")}
		} else if !enrollment && !allowedSetupCommand(in.Args) {
			return fail(errors.New("command is not part of desktop setup"))
		}
		if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error {
			s.WorkerPID = os.Getpid()
			s.WorkerIdentity = setupProcessIdentity(os.Getpid())
			s.Verified = false
			return nil
		}); err != nil {
			return fail(err)
		}
		previous, wasSet := os.LookupEnv(setuptransaction.Env)
		if err := os.Setenv(setuptransaction.Env, dir); err != nil {
			return fail(err)
		}
		restoreEnv := func() {
			if wasSet {
				_ = os.Setenv(setuptransaction.Env, previous)
			} else {
				_ = os.Unsetenv(setuptransaction.Env)
			}
		}
		defer restoreEnv()
		child := defaultApp()
		if len(s.Selected) > 0 {
			child.desktopSetup = &s
		}
		child.stdout = a.stdout
		child.stderr = a.stderr
		child.stdin = bytes.NewReader(in.Input)
		argv := append(append([]string{}, in.Args...), "--json")
		code := child.run(argv)
		restoreEnv()
		// A concurrent Desktop download must be joined before rollback. Its
		// owner restores on failure, with the watchdog covering owner exit.
		if code != exitOK && len(s.Selected) == 0 {
			if e := a.rollbackSetupLocked(dir); e != nil {
				return fail(fmt.Errorf("setup failed; recovery needs attention: %w", e))
			}
		}
		if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error {
			s.WorkerPID = 0
			if len(s.Selected) > 0 {
				s.HooksConfirmed = code == exitOK && ((combined && !child.adminPending) || (in.Args[0] == "admin-finalize" && slices.Equal(s.Providers, s.Selected)))
			}
			if code == exitOK && len(in.Args) > 0 && in.Args[0] == "init" {
				for i, arg := range in.Args {
					if arg == "--provider" && i+1 < len(in.Args) && !slices.Contains(s.Providers, in.Args[i+1]) {
						s.Providers = append(s.Providers, in.Args[i+1])
					}
				}
			}
			return nil
		}); err != nil {
			return fail(err)
		}
		return code
	case "verify":
		if len(s.Selected) > 0 && !s.HooksConfirmed {
			return fail(errors.New("setup must confirm the combined administrator step before verification"))
		}
		if len(s.Selected) > 0 && (!slices.Equal(s.Selected, in.Providers) || !slices.Equal(s.Providers, in.Providers)) {
			return fail(errors.New("setup agents changed before verification"))
		}
		if err := a.verifySetup(in.Providers); err != nil {
			_ = a.rollbackSetupLocked(dir)
			return fail(err)
		}
		if devconfig.HasBundledProviderRuntimes() {
			// Finishing setup is a user action: record the install each
			// protected tool runs, so workers find the same file. A tool
			// still waiting for its download is selected when it connects.
			for _, p := range in.Providers {
				_, _ = devconfig.SelectInstalledProvider(providerruntime.Binary(p))
			}
		}
		if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error { s.Verified = true; return nil }); err != nil {
			return fail(err)
		}
		return result(map[string]any{"verified": true})
	case "commit":
		if !s.Verified {
			return fail(errors.New("setup must pass verification before commit"))
		}
		if err := setuptransaction.Finish(dir, "committed"); err != nil {
			return fail(err)
		}
		for _, tool := range s.DeferredSpools {
			if _, err := discardPreviousSpool(tool); err != nil {
				fmt.Fprintf(a.stderr, "warning: previous identity queue remains: %v\n", err)
			}
		}
		return result(map[string]any{"committed": true})
	default:
		return fail(errors.New("unknown setup subcommand"))
	}
}

// setupAdminCleanup takes out the administrator-owned hooks a rolled-back
// setup left, through uninstall's own managed-hook removal. On macOS without
// a terminal the removal's plan is left pending for the desktop app's
// administrator dialog, which then runs admin-finalize.
func (a *app) setupAdminCleanup() int {
	if code, stop := a.refuseInAgentSession("openbox setup"); stop {
		return code
	}
	a.enterMachineMode()
	pending, err := setupPending()
	if err != nil {
		return a.finishMachine(a.errorf("%v", err))
	}
	if pending["recovery_required"] == true {
		return a.finishMachine(a.errorf("restore the interrupted setup before removing its administrator-owned hooks"))
	}
	if !a.removeManagedHooks() {
		return a.finishMachine(exitError)
	}
	a.setResult("pending_admin", a.adminPending)
	return a.finishMachine(exitOK)
}

func allowedSetupCommand(args []string) bool {
	if len(args) == 0 || len(args) > 8 {
		return false
	}
	for _, arg := range args {
		if len(arg) > 4096 {
			return false
		}
	}
	switch args[0] {
	case "auth":
		return len(args) == 1 || (len(args) == 2 && args[1] == "--login")
	case "init":
		return (len(args) == 3 || (len(args) == 4 && args[3] == "--standalone")) && args[1] == "--provider"
	case "admin-finalize":
		return len(args) == 3 && args[1] == "--plan" && filepath.IsAbs(args[2])
	case "config":
		return len(args) == 2 && args[1] == "set"
	case "analytics":
		return len(args) == 2 && (args[1] == "enable" || args[1] == "disable")
	case "lms":
		return len(args) == 2 && args[1] == "migrate"
	}
	return false
}

func validateSetupInput(op string, raw []byte) error {
	fields := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) != 0 {
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return errors.New("expected an object")
		}
	}
	allowed := map[string][]string{"begin": {"owner_pid", "files", "providers"}, "run": {"args", "input"}, "verify": {"providers"}}
	for key := range fields {
		if !slices.Contains(allowed[op], key) {
			return fmt.Errorf("field %q is not accepted by %s", key, op)
		}
	}
	if rawInput, ok := fields["input"]; ok && !bytes.Equal(bytes.TrimSpace(rawInput), []byte("null")) {
		var object map[string]json.RawMessage
		if json.Unmarshal(rawInput, &object) != nil || object == nil {
			return errors.New("command input must be an object")
		}
	}
	return nil
}
func (a *app) setupPrerequisites() int {
	cfg, err := lms.LoadInference()
	if err != nil {
		return a.errorf("%v", err)
	}
	tools := []statusTool{}
	mode := devconfig.ModeCloud
	models := map[string]lms.ProviderStatus{}
	desktop := devconfig.HasBundledProviderRuntimes()
	var inventory []lms.ProviderStatus
	if desktop {
		// A preview: what Connect, a model check or a session would select,
		// recorded by none of them until the user acts.
		inventory = lms.SetupProviderStatuses(context.Background(), cfg)
	} else {
		inventory = a.providers(true)
	}
	for _, p := range inventory {
		models[p.Selection.Provider] = p
	}
	for _, name := range provider.Supported() {
		t := statusTool{Provider: name, Governed: hooksInstalled(name)}
		t.setRuntime(models[name], a.homeDir())
		if desktop && t.Installed {
			t.RuntimePath = models[name].RuntimePath
		}
		if p, e := devconfig.DevConfigPathFor(name); e == nil {
			if fileExists(p) {
				c, err := devconfig.Load(p)
				if err != nil {
					return a.errorf("%s config is unreadable: %v", name, err)
				}
				t.Selected = true
				t.Mode = c.Mode
				t.NeedsRegistration = t.Governed && registeredAgentID(name) == ""
				if c.Mode == devconfig.ModeStandalone {
					mode = c.Mode
				}
			}
		}
		tools = append(tools, t)
	}
	options := []checkerOption{}
	if desktop {
		// External install details and model catalogs only read the same inventory.
		var checks sync.WaitGroup
		for i := range tools {
			checks.Go(func() { name := tools[i].Provider; tools[i].Detected = detectedInstall(name, models[name]) })
		}
		options = checkerOptionsFrom(context.Background(), cfg, inventory, func(ctx context.Context, p string, cfg lms.InferenceConfig) []lms.ModelOption {
			return lms.CatalogForStatus(ctx, p, cfg, models[p])
		}, cfg.Default.Provider)
		checks.Wait()
	} else {
		options = checkerOptions(context.Background(), cfg, cfg.Default.Provider)
	}
	doc := map[string]any{"tools": tools, "mode": mode, "checker_options": options, "default_model": map[string]string{"provider": cfg.Default.Provider, "model": cfg.Default.Model, "effort": cfg.Default.Effort}, "recovery_required": false}
	if openboxHome, err := devconfig.Home(); err == nil && protectionSupported() {
		if state, err := readProtection(openboxHome); err != nil || state != nil {
			doc["protection_suspended"] = true
		}
	}
	if runtime.GOOS == "windows" {
		home, err := devconfig.Home()
		if err != nil {
			return a.errorf("%v", err)
		}
		if err := scanner.ValidateSocketPath(store.SocketPath(store.Dir(home))); err != nil {
			doc["setup_blocked_reason"] = err.Error()
		} else if err := checkEarlierWindowsSetup(a.homeDir()); err != nil {
			doc["setup_blocked_reason"] = err.Error()
		} else {
			for _, label := range []string{laneservice.ScannerLabel, laneservice.TelemetryLabel} {
				if _, err := inspectLaneTask(a.homeDir(), label); err != nil {
					doc["setup_blocked_reason"] = fmt.Sprintf("Cannot check the Windows background tasks OpenBox needs: %v", err)
					break
				}
			}
		}
	}
	if readRelayConsent(a.homeDir()) == relayGranted || currentRelayStatus(a.homeDir()).Active {
		doc["setup_blocked_reason"] = "An existing system relay is configured. Updating it needs administrator access that onboarding cannot automatically undo. Keep using your current installation, or turn off Relay in Settings before starting setup. No proxy or certificate changes will be made."
	}
	pending, err := setupPending()
	if err != nil {
		return a.errorf("%v", err)
	}
	for key, value := range pending {
		doc[key] = value
	}
	return a.printDocument(doc)
}

// detectedInstall reports the developer's own install of a tool in a desktop
// build: the one in use when it is verified, else the one found and why
// OpenBox does not use it. Nothing unverified is run to fill it in.
func detectedInstall(tool string, st lms.ProviderStatus) *statusDetected {
	if st.RuntimeSource == devconfig.RuntimeExternalVerified {
		c := devconfig.CheckInstalledProvider(providerruntime.Binary(tool))
		if c.Verified && c.Executable == st.RuntimePath {
			return &statusDetected{Path: c.Path, Version: c.Version, Verified: true}
		}
		return &statusDetected{Path: st.RuntimePath, Version: st.RuntimeVersion, Verified: true}
	}
	if st.RuntimeSource == devconfig.RuntimeBundled {
		return nil
	}
	c := devconfig.CheckInstalledProvider(providerruntime.Binary(tool))
	if c.Path == "" {
		return nil
	}
	return &statusDetected{Path: c.Path, Reason: c.Reason}
}

// Recovery discovery must remain usable when installed configuration is broken.
// It reads only journals and never probes providers or loads inference settings.
func setupPending() (map[string]any, error) {
	doc := map[string]any{"recovery_required": false}
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(setuptransaction.Root(home))
	if os.IsNotExist(err) {
		return doc, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read setup recovery journals: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		s, err := setuptransaction.Read(filepath.Join(setuptransaction.Root(home), entry.Name()))
		if err != nil || s.Status != "committed" && s.Status != "rolled_back" {
			doc["recovery_required"] = true
			doc["transaction"] = entry.Name()
			break
		}
	}
	return doc, nil
}
func (a *app) verifySetup(selected []string) error {
	if len(selected) == 0 {
		return errors.New("choose at least one agent")
	}
	for _, name := range selected {
		if !slices.Contains(provider.Supported(), name) {
			return fmt.Errorf("unknown provider %s", name)
		}
		inst, err := providers.Lookup(name)
		if err != nil {
			return err
		}
		if pf, ok := inst.(provider.Preflighter); ok {
			if _, err := pf.Preflight(); err != nil {
				return err
			}
		}
		if !hooksInstalled(name) {
			return fmt.Errorf("%s hooks were not installed", name)
		}
		p, err := devconfig.DevConfigPathFor(name)
		if err != nil {
			return err
		}
		cfg, err := devconfig.Load(p)
		if err != nil {
			return err
		}
		if cfg.AgentID == "" {
			return fmt.Errorf("%s has no verified identity", name)
		}
	}
	home, err := devconfig.Home()
	if err != nil {
		return err
	}
	if err := waitForScannerFn(laneIdentity{}, store.SocketPath(store.Dir(home)), time.Second); err != nil {
		return fmt.Errorf("scanner readiness: %w", err)
	}
	if runtime.GOOS == "windows" {
		for _, label := range []string{laneservice.ScannerLabel, laneservice.TelemetryLabel} {
			if _, err := laneservice.ReadWindowsTaskConfig(laneservice.WindowsTaskPath(a.homeDir(), label)); err != nil {
				return fmt.Errorf("verify Windows task descriptor %s: %w", label, err)
			}
			task, err := inspectLaneTask(a.homeDir(), label)
			if err != nil {
				return fmt.Errorf("verify Windows task %s: %w", label, err)
			}
			if !task.Exists || !task.Enabled || !task.Running {
				return fmt.Errorf("required Windows task %s is not running", label)
			}
		}
		if err := probeWindowsTelemetry(telemetry.DefaultAddr); err != nil {
			return err
		}
	}
	// Every lane that init installed must be listening; an exit code alone is
	// insufficient because init reports partial lane failures as warnings.
	for _, name := range selected {
		if laneCapable(name) {
			if !fileExists(laneservice.Telemetry("", "", false).UnitPath(runtime.GOOS, a.homeDir())) {
				return errors.New("required telemetry service was not installed")
			}
			if up, _ := portOccupied(telemetry.DefaultAddr); !up {
				return errors.New("required telemetry service is not ready")
			}
			if telemetryListenerFn(telemetry.DefaultAddr) == listenerForeign {
				return errors.New(foreignTelemetry(telemetry.DefaultAddr))
			}
		}
	}
	if entry, e := activation.LoadSystemEntry(a.homeDir()); e != nil {
		return e
	} else if entry != nil && (entry.Pending || entry.Failed || entry.AdminPlan != "") {
		return errors.New("administrator setup is incomplete")
	}
	return nil
}
