package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// uninstall is the full reversal of `openbox init`, in the reverse of install
// ordering: the gate stops firing first, then the daemons come down, then the
// artifacts go, and the credentials last.
//
// It detects what is installed rather than being told, because a machine that
// was installed by an older binary or a different flag set still has to come
// off, and because a `--provider` here would let an operator "uninstall" while
// leaving another provider's hooks firing.
//
// Two rules shape the output. Removal is effective immediately in both
// directions: Claude Code's file watcher picks up settings edits at once, so a
// successful removal ends governance of live sessions with no restart to wait
// for — and a surface whose removal FAILED keeps firing from the moment this
// command exits, against a machine whose credentials it just deleted. And the
// purge destroys evidence that cannot be recovered, so the loss is printed
// rather than implied.

// uninstallState accumulates what happened, so the final report can name
// consequences instead of implying a clean machine.
type uninstallState struct {
	tasks            []uninstallTask
	desktopUninstall bool
	// Held through final home purge so no owned FinOps dispatcher can restart
	// while its epoch fence is being removed.
	finopsRelease   func()
	finopsLeasePath string
	deleted         int
	failed          bool
	hookFailed      []hookFailure // surfaces this run could not clean
	// laneConflicts and relay carry removalResult's account of the lanes.
	laneConflicts []activation.Lane
	relay         *relayResidue
	// telemetryKept: the telemetry daemon was left running on purpose because
	// Muse's pointer at it could not be restored.
	telemetryKept bool
	kept          []string // org-owned files, reported and left
	// Paths this run tried to delete and could not, for a reason other than
	// their already being gone. Without it the identity-directory sweep finds
	// them still sitting there and reports them as files OpenBox never wrote,
	// which is the wrong diagnosis and sends the operator looking for
	// contamination instead of a delete to retry.
	undeleted []string
	backlog   int // events in the spool that no flush could deliver
	// keepPriorRecords holds, by record path, the prior-value records whose
	// restore did not run to completion this pass -- the settings file would
	// not parse, so removeHookSurfaces never reached the restore call, or the
	// restore itself errored. removeArtifacts must not purge such a record: it
	// is the only thing a later `uninstall`, once the blocker is fixed, can
	// restore the developer's original value from. A restore that ran and found
	// drift is not this case -- see restoreProviderSettings.
	keepPriorRecords map[string]keptPriorRecord
}

// keptPriorRecord names, for the report, the settings surface and the key whose
// restore is still owed.
type keptPriorRecord struct{ settingsPath, key string }

// priorRecordFor is the prior-value record and the settings key a provider's
// install forced, or "" for a provider that forces none. One table, so the
// restore, its error naming and the purge that must spare the record cannot
// disagree.
func priorRecordFor(name, home string) (recordPath, key string) {
	switch provider.Name(name) {
	case provider.ClaudeCode:
		return providers.ClaudePriorSettingsPath(home), providers.ClaudeThinkingSummariesKey
	case provider.Muse:
		return providers.MusePriorSettingsPath(home), providers.MuseTelemetryKey
	}
	return "", ""
}

func (st *uninstallState) keepPriorRecord(name, home, settingsPath string) {
	recPath, key := priorRecordFor(name, home)
	if recPath == "" {
		return
	}
	if st.keepPriorRecords == nil {
		st.keepPriorRecords = map[string]keptPriorRecord{}
	}
	st.keepPriorRecords[recPath] = keptPriorRecord{settingsPath: settingsPath, key: key}
}

func (a *app) runUninstall(args []string) int {
	fs := a.newFlagSet("uninstall")
	keepData := fs.Bool("keep-data", false,
		"keep the local store (your OpenBox history, <OpenBox home>/store) for a later reinstall; "+
			"everything else is still deleted")
	// The full wipe is the default now. These flags stay accepted so a script
	// written for them keeps working: --keep-trace is --keep-data, and the
	// purge flags ask for what uninstall already does.
	keepTrace := fs.Bool("keep-trace", false, "deprecated: the same as --keep-data")
	_ = fs.Bool("purge-trace", true, "deprecated: uninstall deletes the local trace")
	_ = fs.Bool("purge-rules", false, "deprecated: uninstall deletes your rule file with the rest of the OpenBox home")
	_ = fs.Bool("purge-home", false, "deprecated: uninstall deletes the whole OpenBox home")
	yes := fs.Bool("yes", false, "do not ask for confirmation (still needs an interactive terminal; refused with --json)")
	dryRun := fs.Bool("dry-run", false, "list what uninstall would remove, and change nothing")
	var desktop bool
	if runtime.GOOS == "windows" {
		fs.BoolVar(&desktop, "desktop", false, "finish removal from the Windows uninstaller, including the installed command-line tools")
	}
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.errorf("`openbox uninstall` takes no arguments: it removes whatever is installed on this "+
			"machine, for every provider. Got %q", fs.Arg(0))
	}
	// A home this process cannot name is not a home it may guess: every deletion
	// below would otherwise resolve against the current directory.
	home, code := a.gatewayHome()
	if home == "" {
		return code
	}
	var warning uninstallWarning
	if *dryRun && desktop {
		return a.errorf("--dry-run cannot be combined with --desktop")
	}
	a.uninstallItems = newUninstallItems()
	defer func() { a.uninstallItems = nil }()
	if desktop {
		stderr := a.stderr
		a.stderr = io.MultiWriter(stderr, &warning)
		defer func() { a.stderr = stderr }()
		if *keepData || *keepTrace || !a.machine {
			return a.errorf("desktop uninstall requires --json and removes all local OpenBox data")
		}
		if err := desktopStopped(); err != nil {
			return a.errorf("%v", err)
		}
	}
	// And that guard is about $HOME, while every credential path derives from
	// devconfig.Home(), which prefers OPENBOX_HOME. An absolute $HOME with a
	// relative OPENBOX_HOME passed the guard and then resolved nothing, so the
	// inventory came back empty and this command reported "not installed on
	// this machine" at exit 0 with every credential intact. Looking nowhere and
	// calling it clean is the one answer it must never give.
	openboxHome, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v\n  Refusing to report on a machine this command cannot examine: "+
			"an empty inventory here would be indistinguishable from a clean one.", err)
	}
	if desktop {
		if proceed, code := a.confirmUninstall(*yes, requestUninstallApprovalRepair); !proceed {
			return code
		}
		if err := a.restoreUninstallSetup(openboxHome); err != nil {
			return a.errorf("Could not restore interrupted setup: %v", err)
		}
	}
	st := &uninstallState{desktopUninstall: desktop}
	defer func() {
		if st.finopsRelease != nil {
			st.finopsRelease()
		}
	}()
	inv := a.uninstallInventory(home)
	inv.openboxHome = openboxHome
	inv.keepData = *keepData || *keepTrace
	if listUninstallTasks != nil {
		st.tasks, err = listUninstallTasks(home)
		if err != nil {
			return a.errorf("Could not inspect Windows scheduled tasks: %v", err)
		}
	}
	// A home the recursive delete may not touch (the user home, an ancestor of
	// it, a symlink, one holding the org's managed configuration) does not stop
	// the uninstall: every file OpenBox knows by name is still removed, and the
	// home is reported kept, with the reason.
	if err := validatePurgeHome(openboxHome, home, purgeProtectedPaths()); err != nil {
		inv.wipeRefused = err.Error()
	} else {
		inv.wipeHome = true
	}
	empty := !desktop && len(st.tasks) == 0 && inv.empty()
	if empty && a.managedRelay {
		orphan, err := orphanRelayEntry(home)
		if err != nil {
			return a.errorf("Cannot verify Relay cleanup: %v", err)
		}
		empty = orphan == nil
		if !empty {
			a.row("Relay", "residual Relay trust or service requires administrator cleanup")
		}
	}
	if empty {
		fmt.Fprintf(a.stdout, "\nOpenBox is not installed on this machine; nothing to remove.\n")
		a.setResult("changed", false)
		if *dryRun {
			a.setResult("dry_run", true)
		}
		return exitOK
	}
	a.printInventory(inv)
	for _, task := range st.tasks {
		a.row("scheduled task", "%s", task.path)
	}
	a.uninstallItems.planning = false
	// Everything above only read the machine: a dry run stops here, before the confirmation and
	// before any step that changes something.
	if *dryRun {
		fmt.Fprintf(a.stdout, "\nDry run: nothing was changed. Run `openbox uninstall` to remove what is listed.\n")
		a.setResult("changed", false)
		a.setResult("dry_run", true)
		return exitOK
	}
	if !desktop {
		if proceed, code := a.confirmUninstall(*yes, nil); !proceed {
			return code
		}
	}
	var runtimeFiles []installedDesktopFile
	if desktop {
		runtimeFiles, err = desktopRuntimeFiles(home)
		if err != nil {
			return a.errorf("%v", err)
		}
	}
	if err := a.protection.beginUninstall(openboxHome, home); err != nil {
		return a.errorf("could not remove the paused OpenBox services: %v", err)
	}
	// Confirmed: the scanner's hook guard lets go of every tool's hooks
	// before they are removed, so it does not put them back while the
	// scanner is still running.
	if err := disarmHookGuard(store.Dir(openboxHome), ""); err != nil {
		return a.errorf("could not suspend hook protection; uninstall did not start: %v", err)
	}
	a.flushSpools(st, inv)
	a.removeHookSurfaces(st, inv)
	// OpenBox's entries in the administrator-owned hook files go through one
	// administrator step; IT's entries stay. The developer confirmed the
	// uninstall above, out of band.
	if !a.removeManagedHooks() {
		st.failed = true
	}
	a.removeLanes(st, home)
	if s := a.protection; s != nil && s.Phase == "uninstalling" && s.AdminPlan != "" {
		if err := s.save(openboxHome); err != nil {
			return a.errorf("Could not save the administrator step. Retry removal: %v", err)
		}
	}
	// --keep-data keeps only the store, so whatever the journals still hold
	// goes into it now: after the lane daemons that ingest are down, before
	// anything holding history is deleted.
	if inv.keepData {
		err := a.preserveHistory(st, inv, time.Now())
		traceUninstallStep("keep-data-ingest", err, nil)
		if err != nil {
			return a.errorf("could not bring the local store up to date, so --keep-data would lose history: %v\n"+
				"  Hook registrations and lanes were removed; nothing else was deleted. Fix the cause and run "+
				"`openbox uninstall --keep-data` again, or run `openbox uninstall` to delete everything.", err)
		}
	}
	a.removeAdminPlans(home)
	a.removeStandalone(st, inv)
	a.removeArtifacts(st, inv)
	if d := ruleLocksDir(); d != "" {
		_ = os.Remove(filepath.Dir(d)) // the cache's openbox directory, only when empty
	}
	a.removeCredentials(st, inv)
	// Unconditional, and after the credential step rather than inside it: a
	// store can hold a config and no credential file at all -- an interrupted
	// adopt leaves exactly that, because adopt writes the config first on
	// purpose -- and nesting this inside the credential step put it behind that
	// step's "nothing to delete" guard. Skipped when the whole home is about
	// to go, since the finalizer takes these directories with it; run when a
	// step already failed, since the home is then kept and each directory
	// left behind is named with its reason.
	if !inv.wipeHome || st.failed {
		a.removeEmptyIdentityDirs(st, inv.wipeHome)
	}
	a.reportUnrestorableRouting(st, home)
	// Last, so no step above writes the trace again once it is gone.
	a.removeTrace(st, inv)
	a.removeDesktopData(st, inv)
	// While activation.json still exists: the home it lives in goes next.
	a.restoreBackupExclusions(st, inv)
	a.sweepConfigDir(st, inv)
	a.removeOpenBoxHome(st, inv)
	if !st.failed {
		a.forgetActivationRecord(inv)
	}
	a.printUninstallReport(st, inv)
	a.setResult("changed", true)
	a.setResult("removed", st.deleted)
	a.setResult("pending_admin", a.adminPending)
	if st.failed {
		if a.lastError == "" {
			a.lastError = warning.message
		}
		if a.lastError == "" && inv.wipeRefused != "" {
			a.lastError = fmt.Sprintf("Could not remove %s: %s", openboxHome, inv.wipeRefused)
		}
		if a.lastError == "" && len(st.undeleted) > 0 {
			a.lastError = "Could not remove " + strings.Join(st.undeleted, ", ")
		}
		return exitError
	}
	if desktop && !a.adminPending {
		if err := a.verifyDesktopRemoval(inv); err != nil {
			return a.errorf("%v", err)
		}
		if err := removeDesktopRuntime(runtimeFiles); err != nil {
			return a.errorf("%v", err)
		}
		remaining, err := desktopRuntimeFiles(home)
		if err != nil {
			return a.errorf("%v", err)
		}
		if len(remaining) > 0 {
			return a.errorf("%s appeared during cleanup. Retry to check the new installation", remaining[0].path)
		}
		a.setResult("desktop_removed", true)
	}
	return exitOK
}

func (a *app) confirmUninstall(yes bool, repair func() error) (bool, int) {
	if proceed, code := a.requireDeveloper("openbox uninstall", "Remove everything listed above?", yes, true); !proceed {
		return false, code
	}
	if e := confirmLastingWithRepair(a.stderr, "openbox uninstall", "remove OpenBox and every protection it gives your agents from this computer", repair); e != nil {
		return false, a.errorf("%v", e)
	}
	return true, exitOK
}

// removeTrace deletes the local trace, the developer's history of what
// OpenBox did; --keep-data keeps the store, not the trace. It runs after
// every other step, and turns this
// process's own trace off first, so nothing uninstall still does (its exit
// record included) writes the directory back. Only OpenBox's own trace files
// go, and the directory only once nothing else is in it: OPENBOX_TRACE_DIR
// may name a directory that holds the developer's own files too. A file
// that cannot be removed is reported, never fatal: the credentials are gone
// by then. The runtime directory that held it goes too once nothing else is
// in it.
func (a *app) removeTrace(st *uninstallState, inv uninstallInventory) {
	dir := inv.traceDir
	if dir == "" {
		return
	}
	trace.SetDir("")
	removed, err := purgeTraceDirFn(dir)
	if err != nil {
		fmt.Fprintf(a.stderr, "warning: could not delete the local trace at %s: %v\n", dir, err)
		st.failed = true
		st.undeleted = appendUnique(st.undeleted, dir)
		return
	}
	st.deleted++
	if !removed {
		a.row("deleted", "the trace files in %s (the directory holds other files, so it stays)", dir)
		return
	}
	a.row("deleted", "%s (the local trace)", dir)
	if parent := devconfig.ConfigDir(); filepath.Dir(filepath.Clean(dir)) == filepath.Clean(parent) {
		_ = os.Remove(parent) // only when empty
	}
}

// traceFileName is a file OpenBox writes in the trace directory or its lms
// subdirectory: a day's trace, compressed or mid-compression, the model
// helper's per-process traces, and the locks that guard them.
var traceFileName = regexp.MustCompile(`^(?:trace-[0-9-]+(?:\.p[0-9]{3})?\.jsonl(?:\.gz)?(?:\.tmp)?|\.rotate\.lock|\.write\.lock)$`)

// purgeTraceDirFn is the trace purge, a seam so a test that reads back what
// uninstall recorded in the trace can keep it.
var purgeTraceDirFn = purgeTraceDir

// purgeTraceDir removes OpenBox's trace files from dir and its lms
// subdirectory, then each directory if it is empty. It never removes
// anything else. removed reports whether dir itself is gone.
func purgeTraceDir(dir string) (removed bool, err error) {
	var errs []error
	for _, d := range []string{filepath.Join(dir, "lms"), dir} {
		entries, err := os.ReadDir(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range entries {
			if e.Type().IsRegular() && traceFileName.MatchString(e.Name()) {
				if err := os.Remove(filepath.Join(d, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
					errs = append(errs, err)
				}
			}
		}
		_ = os.Remove(d) // only when empty
	}
	if err := errors.Join(errs...); err != nil {
		return false, err
	}
	_, statErr := os.Lstat(dir)
	return errors.Is(statErr, fs.ErrNotExist), nil
}

// uninstallInventory is every path this command owns, resolved once. Resolving
// up front is what lets the operator see the blast radius before a byte is
// lost, and keeps the deletion steps from re-deriving a path that a previous
// step changed.
type uninstallInventory struct {
	home string
	// openboxHome is the resolved configuration root, deleted as a whole last
	// when wipeHome. wipeRefused is why validatePurgeHome would not let it be
	// (then wipeHome is false and the home is reported kept). keepData keeps
	// its store folder and nothing else.
	openboxHome string
	wipeHome    bool
	wipeRefused string
	keepData    bool
	// configDir is OpenBox's folder under the user config base, and
	// configOwned the entries in it OpenBox writes. Only those are removed:
	// the folder's name is shared (the Openbox window manager uses
	// ~/.config/openbox on Linux).
	configDir   string
	configOwned []string
	// desktopDirs are the OpenBox app's data folders that exist, and
	// desktopRunning whether the app was open when they were listed.
	desktopDirs    []string
	desktopRunning bool
	// backupExclusions is what activation.json says `init` kept out of Time
	// Machine, read before any step runs: the lane step deletes that record.
	backupExclusions []activation.BackupExclusion
	backupErr        error
	// FinOps needs epoch-fenced clearing, never a generic recursive removal.
	finopsDir string
	// loginBackendURL is the org's backend, resolved before anything is
	// removed (the org dev.json goes with posture, ahead of the credentials),
	// and set only when a login is stored: it is where that login is revoked.
	loginBackendURL string
	loginDigest     [sha256.Size]byte
	hookSurfaces    []hookSurface
	pluginDir       string
	lanes           []activation.Lane
	posture         []string
	ownedDirs       []string
	spools          []spoolState
	// One credential file per governed tool, plus the org-level one that holds
	// the saved login. A single string here was right while a machine had one
	// identity; leaving it would orphan every per-tool key and seed behind a
	// command whose whole promise is that it reverses all of it.
	envFiles []string
	// The residue of a credential write killed between its temp file and its
	// rename. Deleted with the credentials and listed beside them, but kept out
	// of envFiles because the flush gate asks "can anything still deliver?" and
	// no adapter reads one of these -- counting it would make the gate answer
	// yes on a machine whose real credentials are gone.
	envResidue []string
	// tokenCaches is each tool's workload-token.json: a live bearer, good for
	// up to five minutes after the .env it was minted for is long gone, so it
	// is inventoried and removed independently of whether that .env still
	// exists (WriteWorkloadIdentity already deletes it on every re-init; this
	// is the same rule at uninstall).
	tokenCaches []string
	managed     []string
	// unrecordedLane is a unit file or routed env key with no activation record
	// behind it.
	unrecordedLane bool
	// codexOtelPath and codexOtelPresent are the additive config.toml surface:
	// Codex's telemetry pointer lives outside the generic activation record
	// (it has its own parsed-marker ownership model, like hooks.json), so it
	// is swept here rather than through hookSurfaces or activation.ActiveLanes.
	codexOtelPath    string
	codexOtelPresent bool
	// The standalone pieces outside posture and owned directories: the
	// scanner unit (stopped before its directory goes) and the developer's
	// rule file.
	scannerUnit string
	userRules   string
	// resourcesUnit is the resource lane's unit, stopped before its
	// directory goes.
	resourcesUnit string
	// traceDir is the local trace directory when it exists; it is deleted
	// last.
	traceDir string
}

// laneResidue reports whether anything on this machine still looks like a
// lane, independent of the activation record. codexOwnsTelemetry is true
// when providers.HasOwnedCodexOtel already confirmed a healthy Codex-only
// telemetry install: setupCodexTelemetry never calls activation.Activate
// (Codex's [otel] ownership lives in config.toml's own parsed marker instead,
// so a mixed CC+Codex machine's two telemetry installs never collide on one
// activation-record key -- see initlane.go), so the telemetry unit existing
// with zero activation-record lanes is that install's normal, healthy shape
// on a Codex-only machine, not residue from an interrupted removal.
//
// The same holds for the transport unit where Codex has a proxy arm: a Codex
// install on macOS runs the relay too, and it routes Codex by the system PAC
// rather than by an activation-record lane, so a transport unit with no
// record is that install's normal shape.
func laneResidue(home string, codexOwnsTelemetry, museOwnsTelemetry bool) bool {
	specs := []laneservice.Spec{laneservice.Gateway("", "", "", false)}
	if !(codexOwnsTelemetry && systemPACSupportedFn()) {
		specs = append(specs, laneservice.Transport("", "", false))
	}
	// A Muse-only install is the same shape as a Codex-only one: the telemetry
	// unit with no activation-record lane, because Muse's pointer is its own
	// settings.json telemetry object, recorded in a prior-value file instead.
	if !codexOwnsTelemetry && !museOwnsTelemetry {
		specs = append(specs, laneservice.Telemetry("", "", false))
	}
	for _, spec := range specs {
		if laneInstalled(spec, home) {
			return true
		}
	}
	return len(activation.ResolveElection(gatewayservice.SettingsPath(home)).Routed) > 0
}

// hookFailure separates the two residues, which have opposite consequences: a
// surface we could not edit keeps firing, while one we could not PARSE applies
// no hooks at all.
type hookFailure struct {
	path       string
	unparsable bool
	// restoreFailure marks a failure from restoreProviderSettings rather than
	// from removing a hook registration. It needs its own consequence text:
	// by the time that restore runs, this surface's hooks are already gone
	// (RemoveProviderHooks above it succeeded), so "applies NO hooks" would be
	// false here even when path names a file that failed to parse. path can
	// be this surface's own settings file or the internal prior-settings
	// record RestoreProviderSettings reads first -- whichever one actually
	// blocked the restore -- and settingsPath is always the settings surface
	// the restore targeted, for a message that can name both.
	restoreFailure bool
	settingsPath   string
}

type hookSurface struct {
	provider string
	path     string
	present  bool
	// restoreSettings marks the surfaces where `openbox init` also forces a
	// bare settings key: Claude Code's showThinkingSummaries in the user-scope
	// file, and Muse's telemetry object in its one settings file. The
	// project-scope file and Codex's hooks file never had one, so restoring
	// against either would look for a key that was never forced there.
	restoreSettings bool
}

type spoolState struct {
	dir       string
	backlog   int
	discarded int
}

func (inv uninstallInventory) empty() bool {
	// A home that cannot be wiped still counts: uninstall then says it is
	// kept and why, rather than calling the machine clean.
	if inv.homeHasRemovable() {
		return false
	}
	for _, s := range inv.hookSurfaces {
		if s.present {
			return false
		}
	}
	return inv.pluginDir == "" && len(inv.lanes) == 0 && !inv.unrecordedLane && inv.traceDir == "" &&
		len(inv.posture) == 0 && len(inv.ownedDirs) == 0 && len(inv.envFiles) == 0 &&
		len(inv.envResidue) == 0 && len(inv.tokenCaches) == 0 && len(inv.spools) == 0 && !inv.codexOtelPresent &&
		inv.scannerUnit == "" && inv.resourcesUnit == "" && inv.finopsDir == "" && len(inv.desktopDirs) == 0 && len(inv.configOwned) == 0
}

// homeHasRemovable reports whether the OpenBox home holds anything the wipe
// would delete: anything at all, or with --keep-data anything but the store.
func (inv uninstallInventory) homeHasRemovable() bool {
	entries, err := os.ReadDir(inv.openboxHome)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	for _, e := range entries {
		if !inv.keepData || e.Name() != devconfig.StoreDirName {
			return true
		}
	}
	return false
}

func (a *app) uninstallInventory(home string) uninstallInventory {
	inv := uninstallInventory{home: home}
	if d, err := devconfig.CurrentDeployment(); err == nil {
		if _, refresh, err := devconfig.LoginFor(d.Backend, d.Organization); err == nil && refresh != "" {
			inv.loginBackendURL = d.Backend
			inv.loginDigest = sha256.Sum256([]byte(refresh))
		}
	}

	// Every surface unconditionally, rather than branching on a detected
	// provider: a surface skipped because "this machine looks like Codex" is a
	// hook that keeps firing after the command reports success.
	for _, s := range []hookSurface{
		{provider: string(provider.ClaudeCode), path: gatewayservice.SettingsPath(home), restoreSettings: true},
		{provider: string(provider.ClaudeCode), path: filepath.Join(".claude", "settings.local.json")},
		{provider: string(provider.Codex), path: providers.CodexHooksPath()},
		{provider: string(provider.Muse), path: providers.MuseSettingsPath(), restoreSettings: true},
	} {
		project := !filepath.IsAbs(s.path)
		if abs, err := filepath.Abs(s.path); err == nil {
			s.path = abs
		}
		// The desktop app runs from the filesystem root, which is no project.
		if root := filepath.Dir(filepath.Dir(s.path)); project && root == filepath.Dir(root) {
			continue
		}
		s.present = carriesHookRegistration(s.provider, s.path)
		inv.hookSurfaces = append(inv.hookSurfaces, s)
	}
	if dir := providers.ClaudePluginDir(); dirExists(dir) {
		inv.pluginDir = dir
	}
	// Additive, and swept unconditionally like the hookSurfaces above: an
	// OpenBox-owned [otel] block is its own ownership-aware surface (parsed
	// marker, like hooks.json), not a row in the generic activation record.
	inv.codexOtelPath = providers.CodexConfigTOMLPath()
	inv.codexOtelPresent = providers.HasOwnedCodexOtel(inv.codexOtelPath)
	// The cache an older doctor kept of Codex's hook trust; the probe is gone
	// (managed Codex handlers skip trust), and its file goes with the rest.
	if openboxHome, err := devconfig.Home(); err == nil {
		if p := filepath.Join(openboxHome, "codex", "hook-trust.json"); fileExists(p) {
			inv.posture = appendUnique(inv.posture, p)
		}
	}
	inv.lanes = activation.ActiveLanes(home)
	// The activation record is not the only evidence a lane exists. A previous
	// run that failed part-way, or an install from an older binary, can leave a
	// unit file or a routed env key with no record at all -- and treating that
	// machine as clean is how "nothing to remove" gets printed at a daemon that
	// is still intercepting model calls.
	if len(inv.lanes) == 0 && laneResidue(home, inv.codexOtelPresent, providers.HasOwnedMuseTelemetry(providers.MuseSettingsPath(), home)) {
		inv.unrecordedLane = true
	}
	for _, resolve := range []func() (string, error){devconfig.DevConfigPath, devconfig.DevConfigWritePath} {
		if p, err := resolve(); err == nil && fileExists(p) {
			inv.posture = appendUnique(inv.posture, p)
		}
	}
	// And each tool's own config. These are posture, not credentials, so they
	// are swept with the rest of posture -- but they live under ~/.openbox/<tool>/,
	// which is never removed recursively, so they have to be named.
	for _, name := range provider.Supported() {
		if p, err := devconfig.DevConfigPathFor(name); err == nil && fileExists(p) {
			inv.posture = appendUnique(inv.posture, p)
		}
	}
	// The machine-wide retention setting is posture too.
	if p, err := devconfig.RetentionPath(); err == nil && fileExists(p) {
		inv.posture = appendUnique(inv.posture, p)
	}
	// Every segment of the enforcement log and the advisories: they are
	// written as dated segments beside the configured path, which may sit
	// outside the home (OPENBOX_ENFORCEMENT_FILE), and the undated path is
	// only a legacy segment.
	for _, base := range []string{hookflow.DefaultEnforcementPath(), hookflow.DefaultAdvisoryPath()} {
		if base == "" {
			continue
		}
		for _, path := range hookflow.Segments(base) {
			if fileExists(path) {
				inv.posture = appendUnique(inv.posture, path)
			}
		}
	}
	// Each lane daemon's persisted DeliverPool status (hookflow.StatusPersister):
	// swept with the rest of posture so a stale drop count from a since-removed
	// daemon does not linger and mislead a later `doctor` run into reporting on
	// a lane that no longer exists.
	if openboxHome, err := devconfig.Home(); err == nil {
		for _, lane := range []string{"telemetry", "transport"} {
			if p := hookflow.DeliverStatusPath(openboxHome, lane); fileExists(p) {
				inv.posture = appendUnique(inv.posture, p)
			}
		}
	}
	// The showThinkingSummaries prior-value record: `~/.openbox` is never
	// removed recursively (safeToRemoveAll below refuses it), so this has to
	// be swept by name like the rest of posture, and only after
	// removeHookSurfaces has had a chance to restore from it.
	for _, name := range []string{string(provider.ClaudeCode), string(provider.Muse)} {
		if p, _ := priorRecordFor(name, home); fileExists(p) {
			inv.posture = appendUnique(inv.posture, p)
		}
	}
	for _, dir := range append(providers.OwnedSpoolDirs(),
		obgit.DefaultSessionDir(), hookflow.PendingApprovalDir(), hookflow.DefaultHaltDir()) {
		if dirExists(dir) {
			inv.ownedDirs = appendUnique(inv.ownedDirs, filepath.Clean(dir))
		}
	}
	if contexts, err := launchcontext.DefaultStore(); err == nil && dirExists(contexts.Dir) {
		inv.ownedDirs = appendUnique(inv.ownedDirs, filepath.Clean(contexts.Dir))
	}
	for _, dir := range providers.OwnedSpoolDirs() {
		spool := hookflow.Spool{Dir: dir}
		if b, d := spool.BacklogCount(), spool.DiscardedCount(); b > 0 || d > 0 {
			inv.spools = append(inv.spools, spoolState{dir: dir, backlog: b, discarded: d})
		}
	}
	// Explicit accessors, never a bind: this is a loop, and a bind held across
	// it would make every iteration read the first tool's store.
	if p, err := devconfig.OrgEnvFilePath(); err == nil && fileExists(p) {
		inv.envFiles = appendUnique(inv.envFiles, p)
	}
	for _, name := range provider.Supported() {
		if p, err := devconfig.EnvFilePathFor(name); err == nil && fileExists(p) {
			inv.envFiles = appendUnique(inv.envFiles, p)
		}
	}
	// The interrupted-write residue of every store, the org's included. The org
	// one matters most and is the one a per-tool loop would miss: its directory
	// is Home() itself, which this command never removes, so nothing sweeps it
	// as a side effect -- and the credential it holds can create and rotate
	// agents across the whole organization.
	for _, tool := range append([]string{""}, provider.Supported()...) {
		for _, p := range interruptedCredentialWrites(tool) {
			inv.envResidue = appendUnique(inv.envResidue, p)
		}
	}
	// Each tool's cached workload bearer, independent of whether its .env
	// still exists: an interrupted removal, or a hand-deleted .env, can leave
	// a live token in the store directory with nothing else there to trigger
	// the credential step at all.
	for _, name := range provider.Supported() {
		if p, err := devconfig.WorkloadTokenCachePathFor(name); err == nil {
			for _, path := range []string{p, p + devconfig.CICacheSuffix} {
				if fileExists(path) {
					inv.tokenCaches = appendUnique(inv.tokenCaches, path)
				}
			}
		}
	}
	lmsPosture, sessionDirs := lmsInventory(home)
	for _, p := range lmsPosture {
		inv.posture = appendUnique(inv.posture, p)
	}
	for _, dir := range sessionDirs {
		inv.ownedDirs = appendUnique(inv.ownedDirs, filepath.Clean(dir))
	}
	standaloneInventory(&inv)
	if dir := trace.Dir(); dir != "" && dirExists(dir) {
		inv.traceDir = dir
	}
	for _, dir := range desktopDataDirs(home, runtime.GOOS, a.getenv) {
		if runtime.GOOS != "darwin" {
			if _, err := os.Lstat(dir); err != nil {
				continue
			}
		} else if !dirExists(dir) {
			continue
		}
		inv.desktopDirs = append(inv.desktopDirs, dir)
	}
	if len(inv.desktopDirs) > 0 {
		inv.desktopRunning, _ = desktopAppRunningFn(context.Background())
	}
	inv.configDir = devconfig.ConfigDir()
	inv.configOwned = configDirOwnedEntries(inv.configDir)
	inv.backupExclusions, inv.backupErr = activation.LoadBackupExclusions(home)
	// The org's, not ours: removing either silently downgrades a governed
	// machine, and a root-owned file is not writable here anyway.
	for _, p := range []string{devconfig.ManagedConfigPath(), claudeManagedSettingsPath()} {
		if p != "" && fileExists(p) {
			inv.managed = appendUnique(inv.managed, p)
		}
	}
	return inv
}

// residueTmpPrefixes are the literal os.CreateTemp prefixes every atomic
// writer that can leave residue in an identity directory is handed, each
// paired with the same ".tmp" suffix:
//   - ".env-": devconfig's WriteEnvFile (envfile.go), the API key and the
//     workload signing key.
//   - ".workload-token-": workloadauth.FileCache.Store (cache.go), the cached
//     bearer token.
//   - ".openbox-": internal/cli/atomicfile's Windows Write
//     (write_windows.go), used wherever this repo writes a file atomically on
//     that OS.
//
// Nothing else writes any of these three shapes into a tool's identity
// directory.
var residueTmpPrefixes = []string{".env-", ".workload-token-", ".openbox-"}

// interruptedCredentialWrites finds the residue of a credential or cache write
// that was killed between its temp file and its rename.
//
// Each of residueTmpPrefixes' writers is atomic the same way: the whole body
// goes into a 0600 temp file beside the target, then a rename, and the
// deferred cleanup that would remove the temp file does not run if the
// process dies first. So a lid closing, an OOM or a Ctrl-C at the wrong
// microsecond leaves a readable copy of a secret -- an API key, a signing key,
// or a live bearer token -- in the store directory, under a name nothing else
// looks for. `uninstall` printing that those values "cannot be re-retrieved"
// while one of them is still on disk is the one failure this command cannot
// have.
//
// The pattern is matched, not guessed: each prefix is the literal string its
// writer hands os.CreateTemp. An empty tool names the org-level directory,
// whose residue holds the saved login.
//
// Read and filter rather than filepath.Glob, because a directory path is not a
// pattern and matching it as one fails silently. A home holding `[`, `*` or `?`
// -- which OPENBOX_HOME accepts and $HOME can legally contain -- makes Glob
// return zero matches and no error, so this would have reported success having
// looked nowhere. What it would lose is a readable signing seed.
func interruptedCredentialWrites(tool string) []string {
	dir, err := devconfig.IdentityDirFor(tool)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var found []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".tmp") {
			continue
		}
		owned := false
		for _, prefix := range residueTmpPrefixes {
			if strings.HasPrefix(name, prefix) {
				owned = true
				break
			}
		}
		if !owned {
			continue
		}
		found = append(found, filepath.Join(dir, name))
	}
	return found
}

func (a *app) printInventory(inv uninstallInventory) {
	fmt.Fprintf(a.stdout, "\nOpenBox uninstall; what is installed on this machine\n")
	for _, s := range inv.hookSurfaces {
		state := "absent"
		if s.present {
			state = "present"
		} else if a.uninstallItems != nil {
			a.uninstallItems.skipNext = true // nothing there to remove
		}
		a.row("hooks", "%s (%s, %s)", s.path, s.provider, state)
	}
	if inv.codexOtelPresent {
		a.row("telemetry", "%s (codex, present; an OpenBox-owned [otel] block)", inv.codexOtelPath)
	}
	if inv.pluginDir != "" {
		a.row("plugin", "%s (a bundle including a copy of the openbox binary)", inv.pluginDir)
	}
	for _, lane := range inv.lanes {
		a.row("lane", "%s (unit stopped and removed, env keys restored)", lane)
	}
	if inv.unrecordedLane {
		a.wrapRow("lane", "a unit or a routed env key with no activation record behind it, left by an interrupted removal or an older install. "+
			"The unit can be removed. Restoring the routed key requires the missing record of its previous value.")
	}
	for _, p := range inv.posture {
		a.row("posture", "%s", p)
	}
	for _, d := range inv.ownedDirs {
		a.row("directory", "%s", d)
	}
	for _, s := range inv.spools {
		a.row("spool", "%s (%d undelivered event(s), %d already given up on)",
			s.dir, s.backlog, s.discarded)
	}
	for _, p := range inv.envFiles {
		a.row("credentials", "%s (deleted last, and its workload private key cannot be re-retrieved)", p)
	}
	for _, p := range inv.envResidue {
		a.row("credentials", "%s (an interrupted write; same secrets, deleted with them)", p)
	}
	for _, p := range inv.tokenCaches {
		a.row("credentials", "%s (a cached bearer token, live for up to 5 minutes)", p)
	}
	for _, p := range inv.managed {
		a.row("kept", "%s (your organization's, not OpenBox's)", p)
	}
	a.printStandaloneInventory(inv)
	if inv.traceDir != "" {
		a.row("history", "%s (the local trace, deleted last)", inv.traceDir)
	}
	if len(inv.configOwned) > 0 {
		a.row("directory", "%s (OpenBox's files in it; anything else stays)", inv.configDir)
	}
	for _, dir := range inv.desktopDirs {
		a.row("app data", "%s (the OpenBox app's own data)", dir)
	}
	if inv.desktopRunning {
		a.note("The OpenBox app is running: quit it before you confirm, or its data folders are kept.")
	}
	switch {
	case !dirExists(inv.openboxHome):
	case !inv.wipeHome:
		a.row("kept", "%s (it cannot be deleted as a whole: %s; the files above are deleted one by one)",
			inv.openboxHome, inv.wipeRefused)
	case inv.keepData:
		a.row("home", "%s (every file except the local store; --keep-data keeps %s)",
			inv.openboxHome, devconfig.StoreDir(inv.openboxHome))
	default:
		a.row("home", "%s (every remaining file, the local store included, deleted last; "+
			"`openbox uninstall --keep-data` keeps the store)", inv.openboxHome)
	}
}

// flushSpools tries to deliver what is queued before the purge destroys it.
// It runs while .env still exists, because the adapters resolve their own
// credentials and a flush without them delivers nothing.
//
// A missing credential downgrades this to reported loss rather than refusing
// the command: removal must not require the thing being removed to still work.
func (a *app) flushSpools(st *uninstallState, inv uninstallInventory) {
	if len(inv.spools) == 0 {
		return
	}
	queued := sumBacklog(inv)
	st.backlog += queued
	if !a.haveCredentials(inv) {
		fmt.Fprintf(a.stdout, "\nflushing SKIPPED: no credentials on this machine, so nothing can be delivered.\n")
		a.note(fmt.Sprintf("%d undelivered event(s) will be DESTROYED with the spool below. Run", st.backlog),
			"`openbox init --provider <tool>` and `openbox hook <tool> flush` first if that",
			"evidence matters.")
		traceUninstallStep("spool-flush", nil, map[string]any{"skipped": true, "queued": queued})
		return
	}
	for _, name := range provider.Supported() {
		engine, err := providers.Engine(name)
		if err != nil {
			continue
		}
		// Announced before it runs: an in-process call has no session id, so the
		// engine sweeps every session and then retires, and the two budgets are
		// granted separately.
		fmt.Fprintf(a.stdout, "\nflushing the %s spool (up to ~65s: 60s flush, then a separate 5s retire)…\n", name)
		engine.RunHook("flush", strings.NewReader(""), io.Discard, log.New(a.stderr, "openbox uninstall: ", 0))
	}
	remaining := 0
	for _, dir := range providers.OwnedSpoolDirs() {
		remaining += (hookflow.Spool{Dir: dir}).BacklogCount()
	}
	st.backlog = remaining
	// Reported as "cleared", not "delivered": the same call retires events past
	// their attempt limit or retention age, and a retired event left the spool
	// without reaching the control plane.
	a.note(fmt.Sprintf("spool went from %d to %d event(s); some of that may be retirement, not delivery",
		queued, remaining))
	if remaining > 0 {
		a.note(fmt.Sprintf("those %d event(s) could not be delivered and will be DESTROYED with the spool.", remaining))
	}
	traceUninstallStep("spool-flush", nil, map[string]any{"queued": queued, "remaining": remaining})
}

func sumBacklog(inv uninstallInventory) int {
	total := 0
	for _, s := range inv.spools {
		total += s.backlog
	}
	return total
}

// haveCredentials is requireCredentials' check without its refusal:
// `uninstall` must never gate on a credential it is about to delete.
//
// Any store, not the bound one: the flush delivers each tool's spool with that
// tool's own identity, so one usable store is enough to make flushing worth
// attempting. Asking only about a single store would print "flushing SKIPPED"
// and destroy a backlog that could have been delivered.
func (a *app) haveCredentials(inv uninstallInventory) bool {
	// The environment first, and unconditionally: an exported identity is
	// complete on its own and is the documented CI route, so a machine with no
	// credential file anywhere still has something to flush with. Asking only
	// about inventoried files meant a machine with none never asked at all, and
	// this command destroyed a deliverable backlog while printing that it had
	// no credentials to deliver it with.
	if a.credentialsPresent(nil) {
		return true
	}
	for _, path := range inv.envFiles {
		kv, err := devconfig.ParseEnvFile(path)
		if err != nil {
			continue
		}
		if a.credentialsPresent(kv) {
			return true
		}
	}
	return false
}

// removeHookSurfaces takes the gate out first, mirroring an install that
// writes activation last. A failure here is recorded rather than fatal: the
// remaining steps still run, and the final report names the surface that is
// still firing.
func (a *app) removeHookSurfaces(st *uninstallState, inv uninstallInventory) {
	fmt.Fprintf(a.stdout, "\nRemoving hook registrations\n")
	for _, s := range inv.hookSurfaces {
		removed, err := providers.RemoveProviderHooks(s.provider, s.path)
		traceUninstallStep("hook-remove", err, map[string]any{"provider": s.provider, "path": s.path})
		if err != nil {
			fmt.Fprintf(a.stderr, "warning: could not clean %s: %v\n", s.path, err)
			st.hookFailed = append(st.hookFailed, hookFailure{
				path:       s.path,
				unparsable: strings.Contains(err.Error(), "not valid JSON"),
			})
			st.failed = true
			// This surface never reaches the restore call below: the
			// prior-value record it would have restored from must survive
			// this run, or the developer's original value is unrecoverable
			// once this file is deleted unconditionally further down.
			if s.restoreSettings {
				st.keepPriorRecord(s.provider, inv.home, s.path)
			}
			continue
		}
		for _, r := range removed {
			a.row("removed", "%s from %s", r, s.path)
			st.deleted++
		}
		if s.restoreSettings {
			a.restoreProviderSettings(st, inv.home, s)
		}
	}
	if inv.codexOtelPresent {
		removed, err := providers.RemoveCodexOtel(inv.codexOtelPath)
		traceUninstallStep("hook-remove", err, map[string]any{"provider": string(provider.Codex), "path": inv.codexOtelPath, "kind": "otel"})
		if err != nil {
			fmt.Fprintf(a.stderr, "warning: could not clean %s: %v\n", inv.codexOtelPath, err)
			st.hookFailed = append(st.hookFailed, hookFailure{path: inv.codexOtelPath})
			st.failed = true
		} else if removed {
			a.row("removed", "the OpenBox [otel] block from %s", inv.codexOtelPath)
			st.deleted++
		}
	}
	if inv.pluginDir != "" {
		// After the settings files, so nothing still references the bin/openbox
		// copy inside it. Older installs also left a plugin manifest and a second
		// copy of the hook config in there, which no longer ship: a plugin's
		// handlers do not de-duplicate against the settings-level ones.
		if err := os.RemoveAll(inv.pluginDir); err != nil {
			fmt.Fprintf(a.stderr, "warning: could not delete %s: %v\n", inv.pluginDir, err)
			st.hookFailed = append(st.hookFailed, hookFailure{path: inv.pluginDir})
			st.failed = true
		} else {
			a.row("deleted", "%s", inv.pluginDir)
			st.deleted++
		}
	}
}

// restoreProviderSettings puts a bare settings key (Claude Code's
// showThinkingSummaries, Muse's telemetry) back to whatever it held before
// `openbox init` forced it. A restore failure is recorded the same way a
// hook-removal failure is, immediately above: reported, not fatal, so the
// remaining uninstall steps still run. Drift -- the developer changed the value
// after `init` -- is reported too, but is not a failure: it is not this
// command's place to overwrite a value someone deliberately changed.
func (a *app) restoreProviderSettings(st *uninstallState, home string, s hookSurface) {
	res, err := providers.RestoreProviderSettings(s.provider, s.path, home)
	defer func() {
		traceUninstallStep("settings-restore", err, map[string]any{"provider": s.provider, "path": s.path})
	}()
	recPath, key := priorRecordFor(s.provider, home)
	if err != nil {
		// The failure can be s.path itself, or the internal prior-settings
		// record RestoreProviderSettings reads before ever touching s.path --
		// a file the developer never opens. Blaming s.path unconditionally
		// would send them to inspect a file that is perfectly fine while the
		// actual blocker, a different file, goes unnamed. Both adapter errors
		// name the file they came from in their own text, so pick whichever
		// one the message actually mentions rather than assuming s.path.
		failedPath := s.path
		if recPath != "" && strings.Contains(err.Error(), recPath) {
			failedPath = recPath
		}
		fmt.Fprintf(a.stderr, "warning: %s: could not restore %s: %v\n", failedPath, key, err)
		st.hookFailed = append(st.hookFailed, hookFailure{
			path:           failedPath,
			unparsable:     strings.Contains(err.Error(), "not valid JSON"),
			restoreFailure: true,
			settingsPath:   s.path,
		})
		st.failed = true
		// The restore did not complete -- e.g. the prior-value record itself
		// is corrupt -- so it must survive this run for a later `uninstall`
		// to finish the job. Unlike drift below, nothing here is finished.
		st.keepPriorRecord(s.provider, home, s.path)
		return
	}
	if res.RemovedFile {
		// Reported whether or not a key was recorded: the file is gone either way.
		a.row("removed", "%s (a settings file which `init` created and nothing else was in)", s.path)
		st.deleted++
	}
	switch {
	case !res.Recorded:
		return // the ordinary case: never installed here, or already uninstalled
	case res.Drifted && provider.Name(s.provider) == provider.Muse:
		a.row("left alone", "%s in %s (now %s; changed since `init` set it)", key, s.path, res.Current)
	case res.Drifted:
		a.row("left alone", "%s in %s (now %s; changed since `init` set it to true)", key, s.path, res.Current)
	case res.Present:
		a.row("restored", "%s in %s to %s", key, s.path, res.Value)
	default:
		a.row("removed", "%s from %s", key, s.path)
	}
}

// removeLanes backs the three server lanes out, purges their data, and then
// removes the local model service.
func (a *app) removeLanes(st *uninstallState, home string) {
	a.removeServerLanes(st, home, true, false)
	a.removeLMS(st, home)
}

// removeServerLanes backs out the gateway, telemetry and transport lanes and
// purges their data. It is shared by `uninstall` and by the switch of an
// install to standalone, which keeps the scanner and the model service.
// Gateway is included unconditionally: a machine that once ran `--gateway`
// still has a unit to unload, and leaving it loaded leaves a daemon
// intercepting model calls. uninstalling is false for the switch, whose
// undelivered spool is kept and reported rather than deleted later in the run.
//
// force stays false. A value that changed after OpenBox set it belongs to
// whoever changed it, and a conflicted lane is reported rather than overwritten
// — it is also still routed and still running, which the report has to say.
//
// keepTransport leaves the transport lane, its CA and the system proxy in
// place; runRemovals then skips the purge that would break the relay.
func (a *app) removeServerLanes(st *uninstallState, home string, uninstalling, keepTransport bool) {
	// The telemetry unit is one daemon shared by Claude Code (an activation
	// lane), Codex ([otel] block) and Muse (a settings.json pointer). Muse's
	// pointer is reversed before the unit goes, as install wrote it after the
	// unit; while that restore is owed, Muse still exports to the unit's port
	// and removing the unit would leave it pointed at nothing. Claude Code's
	// lane is deactivated either way, since its keys are not what is owed.
	keepTelemetry := st.museTelemetryOwed(home)
	purge := true
	if keepTelemetry {
		fmt.Fprintf(a.stdout, "\nKeeping the telemetry daemon\n")
		if err := a.reportDeactivation("telemetry", home, claudeSettingsPath(home), activation.LaneTelemetry, false); err != nil {
			fmt.Fprintf(a.stderr, "warning: telemetry removal did not complete: %v\n", err)
			st.failed = true
			if isActivationConflict(err) {
				st.laneConflicts = append(st.laneConflicts, activation.LaneTelemetry)
			}
			// The activation record is what a retry restores that lane from.
			purge = false
		}
		st.telemetryKept = true
	}
	res := a.runRemovals(home, removalRequest{
		gateway: true, telemetry: !keepTelemetry, transport: !keepTransport, keepTransport: keepTransport,
		purge: purge, force: false, uninstall: uninstalling, tasks: st.tasks,
	})
	if !res.ok() {
		st.failed = true
	}
	// A unit that could not be deleted, or a Relay whose cleanup is unfinished,
	// is residue, not an interception. Saying "still routed" about either
	// without checking would send an operator hunting for traffic that is not
	// flowing.
	st.laneConflicts = append(st.laneConflicts, res.conflicts...)
	st.relay = res.relay
}

// museTelemetryOwed reports whether Muse's telemetry pointer is still in place
// because its removal or restore did not complete this run. A drifted value is
// not owed: it was changed by its owner and no longer points at the lane.
func (st *uninstallState) museTelemetryOwed(home string) bool {
	_, ok := st.keepPriorRecords[providers.MusePriorSettingsPath(home)]
	return ok
}

func (a *app) removeArtifacts(st *uninstallState, inv uninstallInventory) {
	fmt.Fprintf(a.stdout, "\nRemoving posture and owned directories\n")
	// Posture after hooks: a hook without posture fails open, so posture must not
	// outlive the hooks that read it.
	//
	// One exception: the showThinkingSummaries prior-value record. When
	// removeHookSurfaces set keepPriorRecord, the restore above did not run
	// to completion, and purging this file anyway would strand the
	// developer's original value forever -- a later `uninstall`, once the
	// blocker named above is fixed, is the only way it is ever recovered.
	// Drift (the developer changed the value after `init`) does NOT set this
	// flag: there the restore ran, found the current value authoritative,
	// and is genuinely finished, so the record purges as normal.
	for _, p := range inv.posture {
		if kept, isKept := st.keepPriorRecords[p]; isKept {
			a.row("kept", "%s (the %s restore against %s did not complete). Fix the reported error, then run `openbox uninstall` again to finish the restore and remove this record.", p, kept.key, kept.settingsPath)
			st.kept = appendUnique(st.kept, p)
			continue
		}
		if pathListed(st.undeleted, p) {
			a.row("kept", "%s (its persistent service did not stop; retry uninstall)", p)
			st.kept = appendUnique(st.kept, p)
			continue
		}
		a.deletePath(st, p, os.Remove)
	}
	for _, dir := range inv.ownedDirs {
		if pathListed(st.undeleted, dir) {
			a.row("kept", "%s (its persistent service did not stop; retry uninstall)", dir)
			continue
		}
		if !safeToRemoveAll(dir, inv.home) {
			a.row("kept", "%s (refusing to delete this recursively; delete it by hand)", dir)
			st.kept = appendUnique(st.kept, dir)
			continue
		}
		a.deletePath(st, dir, os.RemoveAll)
	}
}

// safeToRemoveAll guards every recursive delete. Each target already came from
// an owned-path accessor, so this is the second line rather than the first: it
// refuses the shapes where a coordinate went wrong instead of where it named
// somewhere unexpected. OPENBOX_SPOOL_DIR legitimately points anywhere, so a
// basename allowlist would refuse the very directory the operator named.
//
// This repo's stated direction of error for this shape is over-keep, never
// over-delete.
func safeToRemoveAll(dir, home string) bool {
	if !filepath.IsAbs(dir) {
		return false // would resolve against the current directory
	}
	clean := filepath.Clean(dir)
	if clean == filepath.Dir(clean) {
		return false // a filesystem root
	}
	if clean == filepath.Clean(home) {
		return false
	}
	if openboxHome, err := devconfig.Home(); err == nil && clean == filepath.Clean(openboxHome) {
		return false // holds .env, which is deleted last and by name
	}
	return true
}

// validatePurgeHome resolves existing symlinks before comparing containment.
// A missing final directory is allowed so an explicit purge is idempotent, but
// an existing final symlink is never accepted as a recursive-delete target.
func validatePurgeHome(target, userHome string, managedPaths []string) error {
	target = filepath.Clean(target)
	if !filepath.IsAbs(target) {
		return errors.New("the OpenBox home is not an absolute path")
	}
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("the OpenBox home is a symlink")
		}
		if !info.IsDir() {
			return errors.New("the OpenBox home is not a directory")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot inspect the OpenBox home: %w", err)
	}

	physicalTarget, err := physicalPath(target)
	if err != nil {
		return fmt.Errorf("cannot resolve the OpenBox home physically: %w", err)
	}
	if physicalTarget == filepath.Dir(physicalTarget) {
		return errors.New("the OpenBox home resolves to a filesystem root")
	}
	physicalUserHome, err := physicalPath(userHome)
	if err != nil {
		return fmt.Errorf("cannot resolve the user home physically: %w", err)
	}
	if pathContains(physicalTarget, physicalUserHome) {
		if physicalTarget == physicalUserHome {
			return errors.New("the OpenBox home resolves to the user home")
		}
		return errors.New("the OpenBox home resolves to an ancestor containing the user home")
	}

	for _, managedPath := range managedPaths {
		if managedPath == "" {
			continue
		}
		managedPath = filepath.Clean(managedPath)
		physicalManaged, err := physicalPath(managedPath)
		if err != nil {
			return fmt.Errorf("cannot resolve the managed configuration %s physically: %w", managedPath, err)
		}
		if pathContains(physicalTarget, physicalManaged) || pathContains(target, managedPath) {
			return fmt.Errorf("the managed configuration %s is inside the purge target", managedPath)
		}
	}
	return nil
}

// purgeProtectedPaths lists every coordinate reserved for organization policy,
// whether or not it exists yet. The drop-in directory is protected separately
// because it can be redirected through a symlink independently of the main
// Claude managed-settings file.
func purgeProtectedPaths() []string {
	paths := []string{devconfig.ManagedConfigPath()}
	if main := claudeManagedSettingsPath(); main != "" {
		paths = append(paths, main, filepath.Join(filepath.Dir(main), "managed-settings.d"))
	}
	return paths
}

// physicalPath resolves every existing path component, then appends a missing
// suffix without guessing through a dangling or unreadable symlink.
func physicalPath(path string) (string, error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s is not absolute", path)
	}
	current := path
	var missing []string
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", fmt.Errorf("no existing ancestor for %s", path)
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func pathContains(root, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func pathListed(paths []string, path string) bool {
	for _, candidate := range paths {
		if candidate == path {
			return true
		}
	}
	return false
}

// removeOpenBoxHome is the destructive finalizer: the whole OpenBox home, or
// with --keep-data everything in it but the store. Earlier steps retain their
// best-effort semantics; a failed step or pending administrator plan simply
// withholds this last recursive delete so a retry still has its records.
func (a *app) removeOpenBoxHome(st *uninstallState, inv uninstallInventory) {
	if _, err := os.Lstat(inv.openboxHome); errors.Is(err, fs.ErrNotExist) {
		return
	}
	if !inv.wipeHome {
		a.row("kept", "%s (it cannot be deleted as a whole: %s); delete what is left in it by hand",
			inv.openboxHome, inv.wipeRefused)
		st.kept = appendUnique(st.kept, inv.openboxHome)
		st.failed = true
		return
	}
	if st.failed {
		a.row("kept", "%s (deleting the OpenBox home waits until every uninstall step succeeds; "+
			"fix what the warnings above name, then run `openbox uninstall` again)", inv.openboxHome)
		st.kept = appendUnique(st.kept, inv.openboxHome)
		return
	}
	if a.adminPending {
		a.row("kept", "%s (deleting the OpenBox home waits for the pending administrator step)", inv.openboxHome)
		st.kept = appendUnique(st.kept, inv.openboxHome)
		return
	}
	if err := validatePurgeHome(inv.openboxHome, inv.home, purgeProtectedPaths()); err != nil {
		fmt.Fprintf(a.stderr, "warning: refusing to delete the OpenBox home %s: %v\n", inv.openboxHome, err)
		st.failed = true
		st.kept = appendUnique(st.kept, inv.openboxHome)
		return
	}
	store := devconfig.StoreDir(inv.openboxHome)
	keepStore := inv.keepData && dirExists(store)
	if runtime.GOOS == "windows" && (len(a.uninstallLocks) > 0 || st.finopsRelease != nil) {
		var keep []string
		if keepStore {
			keep = append(keep, store)
		}
		if err := a.removeLockedWindowsHome(st, inv.openboxHome, keep...); err != nil {
			st.failed = true
			a.lastError = fmt.Sprintf("Could not finish removing %s: %v", inv.openboxHome, err)
			fmt.Fprintln(a.stderr, a.lastError)
			return
		}
		st.deleted++
		if keepStore {
			a.row("kept", "%s (the local store; --keep-data)", store)
			st.kept = appendUnique(st.kept, store)
		} else {
			a.row("deleted", "%s", inv.openboxHome)
		}
		return
	}
	if !keepStore {
		a.deletePath(st, inv.openboxHome, os.RemoveAll)
		return
	}
	if err := removeAllExcept(inv.openboxHome, store); err != nil {
		fmt.Fprintf(a.stderr, "warning: could not delete everything in %s: %v\n", inv.openboxHome, err)
		st.failed = true
		st.undeleted = appendUnique(st.undeleted, inv.openboxHome)
		traceUninstallStep("artifact-remove", err, map[string]any{"path": inv.openboxHome})
		return
	}
	st.deleted++
	traceUninstallStep("artifact-remove", nil, map[string]any{"path": inv.openboxHome, "kept": store})
	a.row("deleted", "everything in %s except the local store", inv.openboxHome)
	a.row("kept", "%s (the local store; --keep-data)", store)
	st.kept = appendUnique(st.kept, store)
}

// removeAllExcept deletes everything under dir except keep and the folders
// leading to it. A symlink is removed as a link, never followed.
func removeAllExcept(dir string, keep ...string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		switch {
		case slices.Contains(keep, p):
		case e.IsDir() && slices.ContainsFunc(keep, func(child string) bool { return pathContains(p, child) }):
			if err := removeAllExcept(p, keep...); err != nil {
				errs = append(errs, err)
			}
		default:
			if err := os.RemoveAll(p); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// removeDesktopData deletes the OpenBox app's data folders. An app still
// running would write them back or fail on them, so while it is open they are
// kept and reported, and the rest of the uninstall carries on.
func (a *app) removeDesktopData(st *uninstallState, inv uninstallInventory) {
	if len(inv.desktopDirs) == 0 {
		return
	}
	if running, _ := desktopAppRunningFn(context.Background()); running {
		for _, dir := range inv.desktopDirs {
			a.row("kept", "%s (the OpenBox app is still running; quit it, then run `openbox uninstall` again)", dir)
			st.kept = appendUnique(st.kept, dir)
		}
		return
	}
	for _, dir := range inv.desktopDirs {
		if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			a.row("kept", "%s (a symlink; refusing to delete through it, delete it by hand)", dir)
			st.kept = appendUnique(st.kept, dir)
			continue
		}
		if !safeToRemoveAll(dir, inv.home) {
			a.row("kept", "%s (refusing to delete this recursively; delete it by hand)", dir)
			st.kept = appendUnique(st.kept, dir)
			continue
		}
		a.deletePath(st, dir, os.RemoveAll)
	}
}

// restoreBackupExclusions puts each folder `init` kept out of Time Machine
// back the way it was, from the entries read before the lane step deleted
// activation.json. A folder the final wipe deletes is skipped: its exclusion
// is an attribute on the folder and goes with it. So in practice this
// restores the store kept by --keep-data, a trace folder that holds other
// files, and the folders of a home that cannot be wiped. What is still owed
// (skipped, or failed) is written back before the home goes, so a run whose
// wipe is withheld leaves its retry the record.
func (a *app) restoreBackupExclusions(st *uninstallState, inv uninstallInventory) {
	if inv.backupErr != nil {
		fmt.Fprintf(a.stderr, "warning: could not read which folders `openbox init` kept out of Time Machine: %v\n", inv.backupErr)
		st.failed = true
		return
	}
	if len(inv.backupExclusions) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), backupTimeout)
	defer cancel()
	var owed []activation.BackupExclusion
	for _, e := range inv.backupExclusions {
		if inv.wipeIncludes(e.Path) {
			owed = append(owed, e)
			continue
		}
		outcome, err := activation.RestoreBackupFolder(ctx, backupRunner, e)
		if err != nil {
			fmt.Fprintf(a.stderr, "warning: could not put %s back the way Time Machine had it: %v\n", e.Path, err)
			st.failed = true
			owed = append(owed, e)
			traceUninstallStep("backup-restore", err, map[string]any{"path": e.Path})
			continue
		}
		traceUninstallStep("backup-restore", nil, map[string]any{"path": e.Path, "outcome": string(outcome)})
		if text := describeBackupRestore(e.Path, outcome); text != "" {
			a.row("restored", "%s", text)
		}
	}
	if err := activation.SaveBackupExclusions(inv.home, owed); err != nil {
		fmt.Fprintf(a.stderr, "warning: could not record which folders still need their Time Machine setting restored: %v\n", err)
		st.failed = true
	}
}

// wipeIncludes reports whether path is in what the final wipe deletes. A
// wipe withheld by a failed step still counts: the folder is OpenBox's data
// until the retry deletes it, so it stays out of backups until then.
func (inv uninstallInventory) wipeIncludes(path string) bool {
	if !inv.wipeHome || !pathContains(inv.openboxHome, path) {
		return false
	}
	return !inv.keepData || !pathContains(devconfig.StoreDir(inv.openboxHome), path)
}

// configDirOwnedName is every name OpenBox writes directly under its config
// folder: the trace, the spools, the session registry, pending approvals,
// halted-run latches, the enforcement and advisory logs and their rotated
// segments, the findings cursors, and the legacy dev.json and secrets.json.
var configDirOwnedName = regexp.MustCompile(`^(?:trace|sessions|pending-approvals|halted-sessions|[a-z]+-spool|` +
	`(?:enforcements|advisories)[A-Za-z0-9._-]*|findings(?:-[A-Za-z0-9_-]+)?\.cursor|dev\.json|secrets\.json)$`)

// configDirOwnedEntries lists the entries of dir that OpenBox writes.
func configDirOwnedEntries(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var owned []string
	for _, e := range entries {
		if configDirOwnedName.MatchString(e.Name()) {
			owned = append(owned, filepath.Join(dir, e.Name()))
		}
	}
	return owned
}

// sweepConfigDir removes what OpenBox left in its config folder once every
// other step succeeded, then the folder when nothing else is in it. The
// folder's name is not OpenBox's alone, so anything else stays and is named.
func (a *app) sweepConfigDir(st *uninstallState, inv uninstallInventory) {
	owned := configDirOwnedEntries(inv.configDir)
	if inv.configDir == "" || (len(owned) == 0 && !dirExists(inv.configDir)) {
		return
	}
	if len(owned) > 0 && (st.failed || a.adminPending) {
		a.row("kept", "%s (OpenBox's files in it wait until every uninstall step succeeds)", inv.configDir)
		st.kept = appendUnique(st.kept, inv.configDir)
		return
	}
	for _, p := range owned {
		a.deletePath(st, p, os.RemoveAll)
	}
	entries, err := os.ReadDir(inv.configDir)
	switch {
	case err != nil || len(inv.configOwned) == 0:
		// Nothing of OpenBox's was in it: not ours to remove or report.
	case len(entries) == 0:
		a.deletePath(st, inv.configDir, os.Remove)
	default:
		a.row("kept", "%s (%d item(s) OpenBox did not put there, so the folder stays)", inv.configDir, len(entries))
		st.kept = appendUnique(st.kept, inv.configDir)
	}
}

// forgetActivationRecord deletes activation.json once nothing in it is owed a
// restore, and its folder once empty. It matters where the record does not
// live in the OpenBox home (OPENBOX_HOME points elsewhere), or the wipe did
// not run: a record still owing something stays for the retry. A backup
// exclusion whose folder the wipe deleted owes nothing any more.
func (a *app) forgetActivationRecord(inv uninstallInventory) {
	if entries, err := activation.LoadBackupExclusions(inv.home); err == nil && len(entries) > 0 {
		var owed []activation.BackupExclusion
		for _, e := range entries {
			if _, err := os.Lstat(e.Path); !errors.Is(err, fs.ErrNotExist) {
				owed = append(owed, e)
			}
		}
		if len(owed) != len(entries) {
			if err := activation.SaveBackupExclusions(inv.home, owed); err != nil {
				fmt.Fprintf(a.stderr, "warning: %v\n", err)
				return
			}
		}
	}
	removed, err := activation.RemoveRecordIfEmpty(inv.home)
	if err != nil {
		fmt.Fprintf(a.stderr, "warning: %v\n", err)
		return
	}
	if removed {
		_ = os.Remove(filepath.Dir(activation.RecordPath(inv.home))) // only when empty
	}
}

func (a *app) deletePath(st *uninstallState, path string, remove func(string) error) {
	if err := remove(path); err != nil {
		if os.IsNotExist(err) {
			return
		}
		fmt.Fprintf(a.stderr, "warning: could not delete %s: %v\n", path, err)
		st.failed = true
		st.undeleted = appendUnique(st.undeleted, path)
		traceUninstallStep("artifact-remove", err, map[string]any{"path": path})
		return
	}
	a.row("deleted", "%s", path)
	st.deleted++
	traceUninstallStep("artifact-remove", nil, map[string]any{"path": path})
}

// removeCredentials is last, and unconditional even after a partial failure.
// Keeping .env alone would preserve nothing retryable, because the spool is
// already gone; so there is one rule, reported precisely.
func (a *app) removeCredentials(st *uninstallState, inv uninstallInventory) {
	if len(inv.envFiles) == 0 && len(inv.envResidue) == 0 && len(inv.tokenCaches) == 0 {
		return
	}
	fmt.Fprintf(a.stdout, "\nRemoving credentials\n")
	a.revokeStoredLogin(inv)
	// The login's lock file holds nothing, but it is ours and sits beside the
	// login; best-effort, like the revocation.
	if lock, err := devconfig.LoginLockPath(); err == nil {
		_ = os.Remove(lock)
	}
	if record, err := devconfig.ConfigFolderRecordPath(); err == nil {
		_ = os.Remove(record)
	}
	for _, path := range append(append(append([]string{}, inv.envFiles...), inv.envResidue...), inv.tokenCaches...) {
		a.deletePath(st, path, os.Remove)
	}
	// The directories follow, from runUninstall: by name first and the
	// directory after, because a directory delete racing the credential delete
	// is how a store survives an uninstall that reported success.
	a.note("The obx_ keys and workload private keys in those files cannot be re-retrieved; the backend never held the private key.",
		"`openbox init --provider <tool>` registers a NEW agent; it does not recover",
		"these. The org-level files (URLs, organization, and your saved login) went with",
		"them; `openbox auth` recreates them. This is an unlink, not a secure erase: the",
		"blocks are freed, not overwritten.")
}

// revokeStoredLogin ends the saved login at the identity provider before the
// file holding it is deleted, against the org's own backend. Best-effort and
// never blocking: an unrevoked login still expires on its own, and uninstall
// must work offline.
func (a *app) revokeStoredLogin(inv uninstallInventory) {
	// Posture and approval keys may already be gone. Only revoke the
	// exact token verified before teardown, never a concurrent replacement.
	refresh, err := devconfig.ReadLoginRefreshToken()
	if err != nil || refresh == "" || inv.loginBackendURL == "" || a.newRevoke == nil || sha256.Sum256([]byte(refresh)) != inv.loginDigest {
		return
	}
	backendURL := inv.loginBackendURL
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.newRevoke(ctx, strings.TrimSpace(backendURL), refresh); err != nil {
		fmt.Fprintf(a.stderr, "warning: could not revoke the saved login (it expires on its own): %v\n", err)
		traceUninstallStep("login-revoke", err, nil)
		return
	}
	fmt.Fprintf(a.stdout, "  revoked the saved login\n")
	traceUninstallStep("login-revoke", nil, nil)
}

// removeEmptyIdentityDirs takes each ~/.openbox/<tool>/ away once nothing is
// left in it. Only when empty, and never recursively: the direction of error
// in this command is over-keep, and a directory still holding something is
// something this run did not account for.
//
// Which is exactly why a kept one is named. Every other residue this command
// cannot clear says so -- the org's managed config, a directory it refuses to
// recurse into, a lane it could not unroute -- and a store directory surviving
// silently after "Done" reads as a finished uninstall to the only person who
// could deal with it.
func (a *app) removeEmptyIdentityDirs(st *uninstallState, keepOpenBoxHome bool) {
	for _, name := range provider.Supported() {
		dir, err := devconfig.IdentityDirFor(name)
		if err != nil || !dirExists(dir) {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			a.row("kept", "%s (could not read it: %v)", dir, err)
			st.kept = appendUnique(st.kept, dir)
			continue
		}
		if len(entries) > 0 {
			a.row("kept", "%s (%s)", dir, keptDirReason(st, dir, entries))
			st.kept = appendUnique(st.kept, dir)
			continue
		}
		a.deletePath(st, dir, os.Remove)
	}
	// And the OpenBox home itself, once nothing is left in it.
	if home, err := devconfig.Home(); !keepOpenBoxHome && err == nil && dirExists(home) {
		if entries, err := os.ReadDir(home); err == nil && len(entries) == 0 {
			a.deletePath(st, home, os.Remove)
		}
	}
}

// keptDirReason says why a store directory survived, and the distinction
// matters: "files OpenBox did not put there" tells the operator to look for
// contamination, which is the wrong thing to do when what actually happened is
// that this run tried to delete its own file and could not. That failure is
// already a warning on stderr; saying something different about it on stdout
// would leave two accounts of one cause, one of them false.
func keptDirReason(st *uninstallState, dir string, entries []os.DirEntry) string {
	failed := 0
	for _, e := range entries {
		for _, p := range st.undeleted {
			if p == filepath.Join(dir, e.Name()) {
				failed++
				break
			}
		}
	}
	switch {
	case failed == len(entries):
		return fmt.Sprintf("%d file(s) could not be deleted; see the warnings above", failed)
	case failed > 0:
		return fmt.Sprintf("%d of %d file(s) could not be deleted; see the warnings above, then delete the rest by hand",
			failed, len(entries))
	default:
		return fmt.Sprintf("%d file(s) OpenBox did not put there; delete it by hand", len(entries))
	}
}

// reportUnrestorableRouting is the one residue this command cannot clear.
//
// A lane env key with no activation record behind it has no "before" value to
// put back: Deactivate finds no entry, returns nil, and the key survives. The
// direction of error is right -- a value we have no record of writing is not
// ours to delete or guess at -- but reporting success over it would tell the
// operator their model calls are no longer being routed when they are, at a
// daemon that is gone.
func (a *app) reportUnrestorableRouting(st *uninstallState, home string) {
	// A conflicted lane still has its record and its daemon, and is reported
	// with the consequences.
	routed := slices.DeleteFunc(activation.ResolveElection(gatewayservice.SettingsPath(home)).Routed, func(lane activation.Lane) bool {
		return slices.Contains(st.laneConflicts, lane)
	})
	if len(routed) == 0 {
		return
	}
	settings := gatewayservice.SettingsPath(home)
	fmt.Fprintf(a.stdout, "\nLEFT IN PLACE; and this machine is NOT clean\n")
	a.note(fmt.Sprintf("%s still routes model calls through %v.", settings, routed),
		"There is no activation record for it, so nothing here knows what those keys",
		"held before OpenBox set them -- and a proxy or base-URL value belongs to",
		"whoever put it there. Deleting it blind could take a corporate proxy down",
		"with it. The daemon those keys point at is gone, so model calls will fail",
		"until you edit that file by hand.")
	st.failed = true
}

func (a *app) printUninstallReport(st *uninstallState, inv uninstallInventory) {
	unfinished := ""
	if st.failed {
		unfinished = " Some items remain, so removal is not finished."
	}
	fmt.Fprintf(a.stdout, "\nDone. %d item(s) removed.%s\n", st.deleted, unfinished)
	for _, p := range inv.managed {
		a.row("kept", "%s; your organization's mandate, not OpenBox's state.", p)
	}
	// Everything the steps above decided to keep, repeated here. Each was named
	// as it happened, but this block is what an operator reads to decide the
	// machine is clean -- and a store directory reaching it unmentioned is the
	// same silence the residue sweep exists to end, one level up.
	for _, p := range st.kept {
		a.row("kept", "%s; see the reason above.", p)
	}
	// Not OpenBox's to take back: they are part of each repository's history,
	// and removing them would rewrite it.
	a.wrapRow("not removed", "the git notes and commit trailers OpenBox wrote in your repositories. They remain part of each repository's history.")
	// Two residues, opposite severities. Conflating them would tell an operator
	// to ignore the one that breaks every tool call.
	//
	// A project hook file left in another directory is NOT inert: its entries
	// name the engine copy inside the plugin bundle this command just deleted,
	// so the tool reports a failed hook on every call there. No registry of
	// initialized projects exists to find them, but the remedy is free.
	a.wrapRow("not reached", "a .claude/settings.local.json in any project other than this one. "+
		"OpenBox entries that point to a removed engine cause a FAILED HOOK on every tool call. "+
		"Run `openbox uninstall` from each affected project to remove those entries.")
	// Inert, by contrast: the hook script guards on the engine being reachable
	// and exits 0, so a commit in a repo that still carries it proceeds.
	a.wrapRow("not reached", "a per-repo .git/hooks/prepare-commit-msg installed by `openbox hook git install`. "+
		"The hook skips stamping when the engine is unavailable, so commits still work. Removing it is optional.")

	if len(st.hookFailed) == 0 && len(st.laneConflicts) == 0 && st.relay == nil && !st.telemetryKept {
		return
	}
	fmt.Fprintf(a.stdout, "\nCONSEQUENCES; this machine is NOT clean\n")
	for _, f := range st.hookFailed {
		if f.restoreFailure {
			// Not the unparsable-hooks case below: this surface's hooks were
			// already removed (RemoveProviderHooks succeeded) before the
			// restore ran, so "applies NO hooks" would be false here even
			// when f.path is itself unparsable. f.path names whichever file
			// actually blocked the restore -- f.settingsPath, or the internal
			// prior-settings record.
			fmt.Fprintf(a.stdout, "  %s could not be read, so %s could not be restored in %s.\n",
				f.path, providers.ClaudeThinkingSummariesKey, f.settingsPath)
			fmt.Fprintf(a.stdout, "    %s is unchanged there. Fix or remove %s, then run `openbox uninstall`\n",
				providers.ClaudeThinkingSummariesKey, f.path)
			fmt.Fprintf(a.stdout, "    again to finish the restore.\n")
			continue
		}
		if f.unparsable {
			// Not "still firing": a tool applies no hooks at all from a file it
			// cannot parse, including the developer's own.
			fmt.Fprintf(a.stdout, "  %s could not be parsed, so it was left untouched.\n", f.path)
			fmt.Fprintf(a.stdout, "    While it stays malformed the tool applies NO hooks from it -- neither ours\n")
			fmt.Fprintf(a.stdout, "    nor the developer's own. Fix the JSON, then run `openbox uninstall` again to\n")
			fmt.Fprintf(a.stdout, "    take our entries out.\n")
			continue
		}
		fmt.Fprintf(a.stdout, "  %s still carries an OpenBox hook, and it keeps firing IMMEDIATELY:\n", f.path)
		fmt.Fprintf(a.stdout, "    settings edits are picked up by the tool's own file watcher, so there is no\n")
		fmt.Fprintf(a.stdout, "    restart to wait for. With the credentials now gone it fails open on every tool\n")
		fmt.Fprintf(a.stdout, "    call, logging that it has no identity. Remove the entry by hand.\n")
	}
	if st.telemetryKept {
		fmt.Fprintf(a.stdout, "  the telemetry daemon was kept running: Muse's telemetry pointer could not be\n")
		fmt.Fprintf(a.stdout, "    restored, so it still exports to that daemon and removing it would leave Muse\n")
		fmt.Fprintf(a.stdout, "    pointed at a dead port. Fix what the warning above names, then run\n")
		fmt.Fprintf(a.stdout, "    `openbox uninstall` again to restore Muse and remove the daemon.\n")
	}
	a.reportLaneConflicts(st, inv.home)
	if st.relay != nil {
		fmt.Fprintf(a.stdout, "  Relay cleanup did not finish. The error above names what stopped it.\n")
		if st.relay.trust {
			fmt.Fprintf(a.stdout, "    Certificate trust is unresolved. An administrator must review each entry named\n")
			fmt.Fprintf(a.stdout, "    there; OpenBox does not remove trust it cannot prove is its own. Follow\n")
			fmt.Fprintf(a.stdout, "    \"Resolve orphaned Relay trust\" in docs/operations.md.\n")
		}
		fmt.Fprintf(a.stdout, "    %s\n", st.relay.routingText())
		fmt.Fprintf(a.stdout, "    The other steps ran on their own: the lines above list what was removed and\n")
		fmt.Fprintf(a.stdout, "    what was kept. Then run `openbox uninstall` again with the same options.\n")
	}
}

// reportLaneConflicts says what a changed environment key means now. The change
// alone does not show where model calls go, so the settings are read again.
func (a *app) reportLaneConflicts(st *uninstallState, home string) {
	if len(st.laneConflicts) == 0 {
		return
	}
	settings := gatewayservice.SettingsPath(home)
	election := activation.ResolveElection(settings)
	for _, lane := range st.laneConflicts {
		fmt.Fprintf(a.stdout, "  the %s lane did not come down: its environment key changed after OpenBox set\n", lane)
		fmt.Fprintf(a.stdout, "    it, so the value was left alone and this run did not stop the lane's service.\n")
		switch {
		case !election.Usable():
			fmt.Fprintf(a.stdout, "    Routing is UNKNOWN: %s.\n", election.SettingsProblem)
		case slices.Contains(election.Routed, lane):
			fmt.Fprintf(a.stdout, "    It is STILL ROUTED: %s sends model calls to an address on this computer.\n", settings)
		default:
			fmt.Fprintf(a.stdout, "    It is no longer routed: %s does not send model calls to this computer.\n", settings)
		}
		fmt.Fprintf(a.stdout, "    The warning above names the key; resolve it and run `openbox uninstall` again.\n")
	}
}

// carriesHookRegistration reports whether a hook file holds anything of ours.
// File presence is not ownership: these documents belong to the developer and
// their org, they survive the removal, and a second uninstall on a clean
// machine has to be able to report nothing to do. Markers come from the
// adapters, so a renamed event cannot silently escape detection.
func carriesHookRegistration(providerName, path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, marker := range providers.HookMarkers(providerName) {
		if strings.Contains(string(raw), marker) {
			return true
		}
	}
	return false
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func appendUnique(list []string, v string) []string {
	for _, existing := range list {
		if existing == v {
			return list
		}
	}
	return append(list, v)
}

// removeAdminPlans deletes the admin plan directory, unless this run just
// wrote a plan the app still has to apply and finalize, or Relay cleanup
// stopped and an earlier plan is part of what a retry recovers from.
func (a *app) removeAdminPlans(home string) {
	dir := activation.AdminDir(home)
	if a.adminPending || a.relayCleanupErr != nil || !dirExists(dir) {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(a.stderr, "warning: could not delete %s: %v\n", dir, err)
		return
	}
	a.row("deleted", "%s", dir)
}
