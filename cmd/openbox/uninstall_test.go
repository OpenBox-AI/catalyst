package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// installedMachine is a fake machine carrying everything `init` writes, so a
// removal test asserts against the real surfaces rather than a subset one
// author remembered. Every path is under a temp HOME or a temp cwd.
type installedMachine struct {
	home        string
	projectDir  string
	userHooks   string
	localHooks  string
	codexHooks  string
	pluginDir   string
	envFile     string
	devJSON     string
	spoolDirs   []string
	sessionDir  string
	pendingDir  string
	managedFile string
}

func newInstalledMachine(t *testing.T) *installedMachine {
	t.Helper()
	h := newLaneHarness(t)
	nothingIsListening(t)

	openboxHome := filepath.Join(h.home, ".openbox")
	spool := filepath.Join(h.home, "spool")
	sessions := filepath.Join(h.home, "sessions")
	pending := filepath.Join(h.home, "pending-approvals")
	t.Setenv(devconfig.EnvSpoolDir, spool)
	t.Setenv(obgit.EnvSessionDir, sessions)
	t.Setenv(devconfig.EnvPendingApprovalDir, pending)
	t.Setenv("HOME", h.home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(h.home, ".config"))
	t.Setenv("CODEX_HOME", filepath.Join(h.home, ".codex"))
	// The org's own file, relocated under the fixture: the real one lives in
	// /etc and a test must neither write nor delete it. Outside the OpenBox
	// home, as the real one is: uninstall deletes that home as a whole.
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(h.home, "org-policy", "managed-dev.json"))
	// The flush reaches the data plane when credentials resolve, and this
	// fixture supplies them. Pinned at a dead loopback port so no test can post
	// fixture events at the hosted core.
	t.Setenv(devconfig.EnvBaseURL, "http://127.0.0.1:1")

	projectDir := t.TempDir()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(projectDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	m := &installedMachine{
		home:        h.home,
		projectDir:  projectDir,
		userHooks:   gatewayservice.SettingsPath(h.home),
		localHooks:  filepath.Join(projectDir, ".claude", "settings.local.json"),
		codexHooks:  providers.CodexHooksPath(),
		pluginDir:   providers.ClaudePluginDir(),
		envFile:     filepath.Join(openboxHome, ".env"),
		devJSON:     filepath.Join(openboxHome, "dev.json"),
		spoolDirs:   providers.OwnedSpoolDirs(),
		sessionDir:  sessions,
		pendingDir:  pending,
		managedFile: devconfig.ManagedConfigPath(),
	}

	const claudeHooks = `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[` +
		`{"type":"command","command":"\"/o/openbox\" hook claude-code PreToolUse","timeout":60}]}],` +
		`"SessionStart":[{"hooks":[{"type":"command","command":"\"/o/openbox\" hook claude-code SessionStart"}]}]}}`
	const codexHooksBody = `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[` +
		`{"type":"command","command":"\"/o/openbox\" hook codex PreToolUse","timeout":60}]}]}}`

	writeFile(t, m.userHooks, claudeHooks)
	writeFile(t, m.localHooks, claudeHooks)
	writeFile(t, m.codexHooks, codexHooksBody)
	writeFile(t, filepath.Join(m.pluginDir, "bin", "openbox"), "#!/bin/sh\n")
	writeFile(t, filepath.Join(m.pluginDir, "hooks", "hooks.json"), claudeHooks)
	writeFile(t, m.envFile, fixtureEnvFile())
	writeFile(t, m.devJSON, `{"did":"did:openbox:x"}`)
	writeFile(t, m.managedFile, "[policy]\n")
	for _, dir := range m.spoolDirs {
		writeFile(t, filepath.Join(dir, "pending-1.jsonl"), `{"event":"x"}`+"\n")
		// The Muse session-journal reconciler keeps its cursors and gate
		// ledger in a subdirectory of the spool; removing the spool removes it.
		writeFile(t, filepath.Join(dir, "reconcile", "s-1.gates"), `{"tool_name":"Bash"}`+"\n")
	}
	writeFile(t, filepath.Join(sessions, "s1.json"), "{}")
	writeFile(t, filepath.Join(pending, "p1.json"), "{}")
	return m
}

// fixtureEnvFile assembles the credential file at run time. A literal secret
// assignment in a source file is rewritten by this repo's own redactor, which
// would leave the fixture asserting against a placeholder. The values are also
// chosen not to collide with ordinary prose, so the INV-1 test cannot pass or
// fail on a word like "seed" appearing in a sentence.
func fixtureEnvFile() string {
	return strings.Join([]string{
		devconfig.EnvAPIKeyDirect + "=" + fixtureAPIKey,
		devconfig.EnvAgentPrivateKey + "=" + fixtureSeed,
		"",
	}, "\n")
}

const (
	fixtureAPIKey = "obx" + "_" + "notarealkey" + "ZZQQ"
	fixtureSeed   = "notarealsigning" + "seedvalue" + "ZZQQ"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (m *installedMachine) app(t *testing.T) (*app, *strings.Builder) {
	t.Helper()
	a, out, errb := testApp(map[string]string{
		"HOME":                m.home,
		devconfig.EnvHome:     filepath.Join(m.home, ".openbox"),
		devconfig.EnvSpoolDir: m.spoolDirs[0],
	})
	var combined strings.Builder
	a.stdout, a.stderr = &combined, &combined
	_, _ = out, errb
	return a, &combined
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func purgeHomeAttempt(t *testing.T, args ...string) (int, string) {
	t.Helper()
	a, out, errb := testApp(nil)
	a.getenv = os.Getenv
	code := uninstallAtTerminal(a, args...)
	return code, out.String() + errb.String()
}

// prepareUnsafeHome isolates every coordinate around an OpenBox home the
// recursive delete must refuse, with a sentinel file in it that proves the
// refusal held.
func prepareUnsafeHome(t *testing.T, target, userHome string) string {
	t.Helper()
	isolateHomeUnbound(t)
	if err := os.MkdirAll(userHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvHome, target)
	t.Setenv("HOME", userHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(userHome, ".config"))
	t.Setenv("CODEX_HOME", filepath.Join(userHome, ".codex"))
	// Keep the default managed-config coordinate outside the target. The
	// dedicated containment test below moves an existing managed file inside.
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "managed-dev.json"))
	sentinel := filepath.Join(target, "must-survive-refusal")
	writeFile(t, sentinel, "keep")
	return sentinel
}

func TestPurgeHomeSafetyGuardRejectsFilesystemRoot(t *testing.T) {
	if safeToRemoveAll(string(filepath.Separator), filepath.Join(t.TempDir(), "user")) {
		t.Fatal("the recursive-delete guard accepted a filesystem root")
	}
}

func TestUninstallKeepsAHomeInTheUserHomeHierarchyOrASymlink(t *testing.T) {
	for _, name := range []string{"user home", "ancestor of user home", "symlink", "symlinked ancestor into user home"} {
		t.Run(name, func(t *testing.T) {
			var target, userHome string
			var identifiesReason func(string) bool
			switch name {
			case "user home":
				target = t.TempDir()
				userHome = target
				identifiesReason = func(s string) bool { return strings.Contains(s, "user") }
			case "ancestor of user home":
				target = t.TempDir()
				userHome = filepath.Join(target, "developer")
				identifiesReason = func(s string) bool {
					return strings.Contains(s, "ancestor") || strings.Contains(s, "contains") || strings.Contains(s, "user")
				}
			case "symlink":
				realHome := t.TempDir()
				target = filepath.Join(t.TempDir(), "openbox-link")
				if err := os.Symlink(realHome, target); err != nil {
					t.Fatal(err)
				}
				userHome = t.TempDir()
				identifiesReason = func(s string) bool { return strings.Contains(s, "symlink") }
			case "symlinked ancestor into user home":
				realParent := t.TempDir()
				userHome = filepath.Join(realParent, "developer")
				alias := filepath.Join(t.TempDir(), "home-alias")
				if err := os.Symlink(realParent, alias); err != nil {
					t.Fatal(err)
				}
				target = filepath.Join(alias, "developer")
				identifiesReason = func(s string) bool {
					return strings.Contains(s, "user") || strings.Contains(s, "resolves") || strings.Contains(s, "contains")
				}
			}

			sentinel := prepareUnsafeHome(t, target, userHome)
			// The old flag changes nothing: the wipe is the default either way.
			for _, args := range [][]string{nil, {"--purge-home"}} {
				code, output := purgeHomeAttempt(t, args...)
				if code == exitOK {
					t.Fatalf("uninstall %v reported success with an unsafe %s home kept:\n%s", args, name, output)
				}
				if lower := strings.ToLower(output); !identifiesReason(lower) || strings.Contains(lower, "not defined") {
					t.Errorf("the kept %s home does not name its safety reason:\n%s", name, output)
				}
				if !strings.Contains(output, "kept") {
					t.Errorf("the unsafe %s home is not reported kept:\n%s", name, output)
				}
				if !fileExists(sentinel) {
					t.Fatalf("uninstall deleted %s from an unsafe %s home", sentinel, name)
				}
				if name == "symlink" {
					if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink == 0 {
						t.Errorf("the symlinked home was changed (info=%v, err=%v)", info, err)
					}
				}
			}
		})
	}
}

func TestUninstallKeepsAHomeHoldingManagedConfiguration(t *testing.T) {
	target := filepath.Join(t.TempDir(), "openbox-home")
	sentinel := prepareUnsafeHome(t, target, t.TempDir())
	managed := filepath.Join(target, "policy", "managed-dev.json")
	t.Setenv(devconfig.EnvManagedConfig, managed)
	writeFile(t, managed, "[policy]\n")

	code, output := purgeHomeAttempt(t)
	if code == exitOK {
		t.Fatalf("uninstall reported success with a home holding managed configuration kept:\n%s", output)
	}
	if !strings.Contains(strings.ToLower(output), "managed") {
		t.Errorf("the kept home does not name the managed file inside it:\n%s", output)
	}
	for _, path := range []string{sentinel, managed} {
		if !fileExists(path) {
			t.Errorf("uninstall deleted %s from a home holding managed configuration", path)
		}
	}
}

func TestUninstallKeepsAHomeHoldingTheClaudeManagedCoordinate(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "missing"
		if existing {
			name = "existing"
		}
		t.Run(name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "openbox-home")
			sentinel := prepareUnsafeHome(t, target, t.TempDir())
			t.Cleanup(devconfig.SetManagedRootForTest(filepath.Join(target, "policy")))
			managed := devconfig.ManagedHooksFileHere("claude-code").Path
			if existing {
				writeFile(t, managed, `{"disableAllHooks":true}`)
			}

			code, output := purgeHomeAttempt(t)
			if code == exitOK {
				t.Fatalf("uninstall reported success with a home holding the Claude managed coordinate kept:\n%s", output)
			}
			if !strings.Contains(strings.ToLower(output), "managed") {
				t.Errorf("the kept home does not name the managed coordinate inside it:\n%s", output)
			}
			if !fileExists(sentinel) {
				t.Errorf("uninstall deleted %s", sentinel)
			}
			if existing && !fileExists(managed) {
				t.Errorf("uninstall deleted %s", managed)
			}
		})
	}
}

func TestPurgeHomeFinalizerWaitsForPendingAdministratorStepThenRetries(t *testing.T) {
	isolateHomeUnbound(t)
	root := t.TempDir()
	userHome := filepath.Join(root, "user")
	target := filepath.Join(userHome, ".openbox")
	t.Setenv("HOME", userHome)
	t.Setenv(devconfig.EnvHome, target)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(root, "managed-dev.json"))
	isolateManaged(t)
	sentinel := filepath.Join(target, "admin-retry-record")
	writeFile(t, sentinel, "keep until the administrator step finishes")
	archive := trace.Archive{Dir: filepath.Join(target, "preserved-evidence")}
	saved, err := archive.Save(context.Background(), timelineTestRef, trace.ArchivePayload{
		SessionRef: timelineTestRef, SourceKind: "activity", SourceID: "purge-fixture",
		Completeness: "complete", Missing: []string{}, Data: []byte(`{"recorded":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	a, _, _ := testApp(nil)
	a.adminPending = true
	st := &uninstallState{}
	inv := uninstallInventory{home: userHome, openboxHome: target, wipeHome: true}
	a.removeOpenBoxHome(st, inv)
	if !fileExists(sentinel) {
		t.Fatal("pending administrator work did not preserve the purge target")
	}
	if st.failed {
		t.Fatal("pending administrator work was reported as an uninstall failure")
	}
	if _, err := archive.Read(timelineTestRef, saved.ID); err != nil {
		t.Fatalf("pending administrator work removed saved evidence: %v", err)
	}

	a.adminPending = false
	a.removeOpenBoxHome(st, inv)
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("purge retry left the OpenBox home after administrator work completed: %v", err)
	}
}

func TestPurgeHomeAbortsBeforeTeardownWhenHookGuardCannotDisarm(t *testing.T) {
	isolateHomeUnbound(t)
	root := t.TempDir()
	userHome := filepath.Join(root, "user")
	target := filepath.Join(userHome, ".openbox")
	t.Setenv("HOME", userHome)
	t.Setenv(devconfig.EnvHome, target)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(root, "managed-dev.json"))
	isolateManaged(t)
	sentinel := filepath.Join(target, "must-survive-disarm-failure")
	writeFile(t, sentinel, "no teardown may begin")
	guardRecord := hookGuardPath(store.Dir(target))
	blocker := filepath.Join(guardRecord, "non-empty")
	writeFile(t, blocker, "force os.Remove to fail")

	previousRun := run
	supervisorCalled := false
	run = func(_ string, args ...string) error {
		supervisorCalled = true
		// No job is loaded, which every supervisor reports as absent; systemd's
		// daemon-reload still succeeds, as it does on a real Linux host.
		if slices.Contains(args, "daemon-reload") {
			return nil
		}
		return errors.New("could not find specified service")
	}
	t.Cleanup(func() { run = previousRun })

	a, _, errb := testApp(nil)
	if code := uninstallAtTerminal(a, "--purge-home"); code == exitOK {
		t.Fatalf("purge succeeded after hook-guard disarm failed:\n%s", errb.String())
	}
	if supervisorCalled {
		t.Fatal("purge reached service teardown after hook-guard disarm failed")
	}
	for _, path := range []string{sentinel, blocker} {
		if !fileExists(path) {
			t.Errorf("purge removed %s after hook-guard disarm failed", path)
		}
	}

	if err := os.RemoveAll(guardRecord); err != nil {
		t.Fatal(err)
	}
	supervisorCalled = false
	b, _, retryErr := testApp(nil)
	if code := uninstallAtTerminal(b, "--purge-home"); code != exitOK {
		t.Fatalf("purge retry: exit = %d; stderr=%s", code, retryErr.String())
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("purge retry left the OpenBox home: %v", err)
	}
}

// TestUninstallOnACleanMachineIsSuccess. Uninstall detects rather than being
// told, so "nothing here" is an ordinary outcome and must not read as failure.
func TestUninstallOnACleanMachineIsSuccess(t *testing.T) {
	skipUnlessSupervised(t)
	h := newLaneHarness(t)
	nothingIsListening(t)
	t.Setenv("HOME", h.home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(h.home, ".config"))
	t.Setenv("CODEX_HOME", filepath.Join(h.home, ".codex"))
	t.Setenv(devconfig.EnvSpoolDir, filepath.Join(h.home, "spool"))

	a, _, _ := testApp(map[string]string{"HOME": h.home, devconfig.EnvHome: filepath.Join(h.home, ".openbox")})
	var out strings.Builder
	a.stdout, a.stderr = &out, &out
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d on a clean machine:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "nothing to remove") {
		t.Errorf("a clean machine was not reported as such:\n%s", out.String())
	}
}

// TestUninstallRemovesEverySurface is the whole promise. Every surface is
// walked unconditionally rather than branched on a detected provider: a missed
// one leaves a hook that keeps firing after the command reported success.
func TestUninstallRemovesEverySurface(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	a, out := m.app(t)

	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	for name, path := range map[string]string{
		"plugin bundle":  m.pluginDir,
		"credentials":    m.envFile,
		"posture":        m.devJSON,
		"session record": m.sessionDir,
		"pending approv": m.pendingDir,
	} {
		if exists(path) {
			t.Errorf("%s survived at %s:\n%s", name, path, out.String())
		}
	}
	for _, dir := range m.spoolDirs {
		if exists(dir) || exists(filepath.Join(dir, "reconcile")) {
			t.Errorf("spool (or its reconcile state) survived at %s", dir)
		}
	}
	for _, path := range []string{m.userHooks, m.localHooks, m.codexHooks} {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue // removed with the file is also removed
		}
		for _, gone := range []string{"hook claude-code", "hook codex", "rewake claude-code"} {
			if strings.Contains(string(raw), gone) {
				t.Errorf("%s still registers %q:\n%s", path, gone, raw)
			}
		}
	}
	// The org's file is a mandate, not ours; removing it silently downgrades a
	// governed machine.
	if !exists(m.managedFile) {
		t.Errorf("uninstall deleted the org-owned %s", m.managedFile)
	}
	if !strings.Contains(out.String(), m.managedFile) {
		t.Errorf("the report does not say the org-owned file was kept:\n%s", out.String())
	}
}

// TestUninstallPrintsTheBlastRadiusBeforeDeleting. The purge destroys an
// unrecoverable signing seed and any undelivered evidence, so the operator has
// to see the list before the first byte is lost.
func TestUninstallPrintsTheBlastRadiusBeforeDeleting(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	s := out.String()
	inventory := strings.Index(s, m.pluginDir)
	deletion := strings.Index(s, "deleted")
	if inventory < 0 || deletion < 0 || inventory > deletion {
		t.Errorf("the inventory does not precede the deletions:\n%s", s)
	}
	// The loss has to be named, not implied.
	for _, want := range []string{"cannot be re-retrieved", "openbox auth"} {
		if !strings.Contains(s, want) {
			t.Errorf("the report does not say %q:\n%s", want, s)
		}
	}
}

// TestUninstallKeepsForeignHookEntries. These files belong to the developer and
// their org; a corporate hook removed by an uninstall is an outage.
func TestUninstallKeepsForeignHookEntries(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	const foreign = `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[` +
		`{"type":"command","command":"/opt/team/guard --deny-rm","timeout":4}]},` +
		`{"matcher":"*","hooks":[{"type":"command","command":"\"/o/openbox\" hook claude-code PreToolUse"}]}]}}`
	writeFile(t, m.userHooks, foreign)
	writeFile(t, m.localHooks, foreign)

	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	for _, path := range []string{m.userHooks, m.localHooks} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("a file holding a foreign hook was deleted: %v", err)
		}
		if !strings.Contains(string(raw), "guard --deny-rm") {
			t.Errorf("%s lost its foreign hook:\n%s", path, raw)
		}
		if strings.Contains(string(raw), "hook claude-code") {
			t.Errorf("%s kept ours:\n%s", path, raw)
		}
	}
}

// TestUninstallRemovesAnOwnedCodexOtelBlock is the additive config.toml
// surface: the sweep must remove an OpenBox-owned [otel] block and report
// it, alongside the hook surfaces.
func TestUninstallRemovesAnOwnedCodexOtelBlock(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	configPath := providers.CodexConfigTOMLPath()
	if err := providers.WriteCodexOtel(configPath, "http://127.0.0.1:4318/v1/logs"); err != nil {
		t.Fatalf("seed WriteCodexOtel: %v", err)
	}

	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	if providers.HasOwnedCodexOtel(configPath) {
		t.Errorf("the owned [otel] block survived uninstall:\n%s", out.String())
	}
	if !strings.Contains(out.String(), configPath) {
		t.Errorf("the report does not name the config.toml surface it swept:\n%s", out.String())
	}
}

// TestUninstallLeavesAForeignCodexOtelBlockIntact mirrors
// TestUninstallKeepsForeignHookEntries for the config.toml surface: a
// developer's own OTel setup is not OpenBox's to delete.
func TestUninstallLeavesAForeignCodexOtelBlockIntact(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	configPath := providers.CodexConfigTOMLPath()
	const foreign = "[otel]\nenvironment = \"my-own-otel-setup\"\n"
	writeFile(t, configPath, foreign)

	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("a file holding a foreign [otel] block was deleted: %v", err)
	}
	if !strings.Contains(string(raw), "my-own-otel-setup") {
		t.Errorf("config.toml lost its foreign [otel] block:\n%s", raw)
	}
}

// TestUninstallSweepsAStaleDeliveryStatusFile is the completeness fix: a
// lane daemon's persisted DeliverPool status (hookflow.StatusPersister) must
// not survive uninstall, or a later `doctor` run reports a dropped-record
// count for a lane that no longer exists on this machine.
func TestUninstallSweepsAStaleDeliveryStatusFile(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	openboxHome := filepath.Join(m.home, ".openbox")
	statusPath := hookflow.DeliverStatusPath(openboxHome, "telemetry")
	writeFile(t, statusPath, `{"dropped":3,"since":"2026-09-20T00:00:00Z"}`)

	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	if fileExists(statusPath) {
		t.Errorf("a stale delivery-status file survived uninstall: %s", statusPath)
	}
}

// TestUninstallOnACodexOnlyTelemetryMachineReportsNoUnrecordedLane is the
// false-diagnostic fix: setupCodexTelemetry never calls activation.Activate
// (Codex's [otel] ownership lives in config.toml's own parsed marker, so a
// mixed CC+Codex machine's two telemetry installs never collide on one
// activation-record key), so activation.ActiveLanes reports zero lanes on a
// Codex-only machine even though the telemetry unit is genuinely, healthily
// running. laneResidue must not read that as an interrupted removal.
//
// This goes through the REAL install path (a.run(["init", ...])), not a
// hand-seeded fixture: newInstalledMachine's CC-activated fixture (used by
// the config.toml sweep tests elsewhere in this file) already carries a
// claude-code activation record, so inv.lanes is never empty there and this
// bug cannot surface in that fixture.
func TestUninstallOnACodexOnlyTelemetryMachineReportsNoUnrecordedLane(t *testing.T) {
	skipUnlessSupervised(t)
	isolateHome(t)
	seedCredentials(t, "codex")

	a, out, errb := testApp(nil)
	if code := a.run([]string{"init", "--provider", "codex"}); code != exitOK {
		t.Fatalf("codex init exit = %d; stderr=%q", code, errb.String())
	}
	t.Cleanup(func() {
		cleanup, _, cleanupErr := testApp(nil)
		if code := uninstallAtTerminal(cleanup); code != exitOK {
			t.Logf("cleanup uninstall exit = %d; stderr=%q", code, cleanupErr.String())
		}
	})

	// The same home runUninstall itself resolves (a.gatewayHome(), which is
	// $HOME -- an OS-level convention for LaunchAgents/systemd user units --
	// never devconfig.Home()/OPENBOX_HOME, which is a different directory in
	// this fixture). Calling uninstallInventory with any other path would
	// prove nothing about the real command.
	home, code := a.gatewayHome()
	if home == "" {
		t.Fatalf("could not resolve $HOME: exit %d", code)
	}
	inv := a.uninstallInventory(home)
	if !inv.codexOtelPresent {
		t.Fatal("fixture drift: codex init did not write an owned [otel] block; the rest of this test proves nothing")
	}
	if len(inv.lanes) != 0 {
		t.Fatalf("fixture drift: codex's telemetry install registered an activation-record lane (%v); "+
			"setupCodexTelemetry is supposed to own its state entirely through config.toml's marker instead", inv.lanes)
	}
	if inv.unrecordedLane {
		t.Error("a healthy Codex-only telemetry install must not report an unrecorded lane; " +
			"the telemetry unit existing with no activation record is that install's normal, healthy shape")
	}

	out.Reset()
	a.printInventory(inv)
	if strings.Contains(out.String(), "with no activation record behind it") {
		t.Errorf("the inventory report still claims interrupted-removal residue on a healthy machine:\n%s", out.String())
	}
}

// TestUninstallDeletesCredentialsEvenOnPartialFailure: credentials go even
// when removal partly fails, and the loss is reported: keeping .env alone preserves nothing retryable, because
// the spool is deleted unconditionally. One rule, reported precisely.
func TestUninstallDeletesCredentialsEvenOnPartialFailure(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	writeFile(t, m.codexHooks, `{"hooks": {"PreToolUse": [`) // unparsable

	a, out := m.app(t)
	code := uninstallAtTerminal(a)
	if code == exitOK {
		t.Errorf("a surface that could not be cleaned reported success:\n%s", out.String())
	}
	if exists(m.envFile) {
		t.Errorf("credentials survived a partial failure at %s", m.envFile)
	}
	s := out.String()
	// The consequence has to be the accurate one. A file the tool cannot parse
	// is not a hook that keeps firing -- the tool applies NO hooks from it,
	// including the developer's own -- and saying "still firing" would send the
	// operator looking for governance that is not happening.
	for _, want := range []string{m.codexHooks, "applies NO hooks", "uninstall` again"} {
		if !strings.Contains(s, want) {
			t.Errorf("the report does not name the consequence %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "keeps firing") {
		t.Errorf("an unparsable file was described as still firing:\n%s", s)
	}
}

// TestUninstallWithoutCredentialsStillCompletes. The ordering rule: removal
// runs before the credential gate, so a missing credential downgrades
// the flush to reported loss rather than refusing the whole command.
func TestUninstallWithoutCredentialsStillCompletes(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	if err := os.Remove(m.envFile); err != nil {
		t.Fatal(err)
	}
	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d without credentials:\n%s", code, out.String())
	}
	s := out.String()
	if !strings.Contains(s, "flush") {
		t.Errorf("the report says nothing about the flush it could not do:\n%s", s)
	}
	// The backlog it could not deliver is loss, and has to read as loss.
	if !strings.Contains(s, "undelivered") && !strings.Contains(s, "DESTROYED") {
		t.Errorf("undelivered evidence was destroyed without being reported:\n%s", s)
	}
}

// TestUninstallDeDuplicatesASharedSpool. OPENBOX_SPOOL_DIR overrides the whole
// path, so both adapters resolve to one directory and a report that took the
// list at face value would claim two deletions.
func TestUninstallDeDuplicatesASharedSpool(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	if len(m.spoolDirs) != 1 {
		t.Fatalf("the override should collapse the spools, got %v", m.spoolDirs)
	}
	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	// Counted by row rather than by a padded literal: the column width is a
	// layout choice, and pinning it here fails the next time it changes without
	// saying anything about de-duplication.
	n := 0
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "deleted ") && strings.Contains(line, m.spoolDirs[0]) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the shared spool was reported %d times, want 1:\n%s", n, out.String())
	}
}

// TestUninstallIsIdempotent. A one-shot test passes on state a re-run corrupts,
// which is why the second invocation is asserted rather than assumed.
func TestUninstallIsIdempotent(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	a, first := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("first exit = %d:\n%s", code, first.String())
	}
	b, second := m.app(t)
	if code := uninstallAtTerminal(b); code != exitOK {
		t.Fatalf("second exit = %d:\n%s", code, second.String())
	}
	if strings.Contains(second.String(), "deleted        ") {
		t.Errorf("the second run deleted something:\n%s", second.String())
	}
	if !strings.Contains(second.String(), "nothing to remove") {
		t.Errorf("the second run did not report a clean machine:\n%s", second.String())
	}
}

// TestUninstallPromisesNoWaitForHookRemoval. Claude Code's file
// watcher picks up settings edits at once, so a successful removal ends
// governance of live sessions immediately: telling an operator to restart
// implies a window that does not exist. Lane env keys are the opposite, and
// that caveat must be the only one.
func TestUninstallPromisesNoWaitForHookRemoval(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	for _, line := range strings.Split(out.String(), "\n") {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "restart") && !strings.Contains(lower, "new session") {
			continue
		}
		if !strings.Contains(lower, "env") && !strings.Contains(lower, "lane") && !strings.Contains(lower, "daemon") {
			t.Errorf("a restart instruction that is not about lane env keys: %q", line)
		}
	}
}

// TestUninstallRejectsFlagsAndArguments. It detects what is installed; a flag
// that looks accepted and does nothing is worse than a refusal.
func TestUninstallRejectsFlagsAndArguments(t *testing.T) {
	a, _, _ := testApp(map[string]string{"HOME": t.TempDir()})
	var out strings.Builder
	a.stdout, a.stderr = &out, &out
	for _, args := range [][]string{{"--provider", "claude-code"}, {"claude-code"}, {"--remove-all"}} {
		if code := a.runUninstall(args); code == exitOK {
			t.Errorf("uninstall %v was accepted:\n%s", args, out.String())
		}
	}
}

// TestUninstallIsListedInUsage. A command nobody can find is a command that
// does not exist.
func TestUninstallIsListedInUsage(t *testing.T) {
	a, _, errb := testApp(nil)
	a.usage()
	if !strings.Contains(errb.String(), "openbox uninstall") {
		t.Errorf("usage does not list uninstall:\n%s", errb.String())
	}
}

// TestUninstallNeverPrintsASecret holds INV-1 on the one path that reads the
// credential file in order to delete it.
func TestUninstallNeverPrintsASecret(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	for _, secret := range []string{fixtureAPIKey, fixtureSeed} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("a credential value reached the output (%q):\n%s", secret, out.String())
		}
	}
}

// TestUninstallReportsTheSpoolBacklogItIsAboutToDestroy. A full purge
// destroys the backlog, so the loss is reported, not silent.
func TestUninstallReportsTheSpoolBacklogItIsAboutToDestroy(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	if n := (hookflow.Spool{Dir: m.spoolDirs[0]}).BacklogCount(); n == 0 {
		t.Fatalf("the fixture seeded no backlog, so this test would assert nothing")
	}
	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "flushing") {
		t.Errorf("no flush was announced before the spool was destroyed:\n%s", out.String())
	}
}

// TestUninstallSweepsALegacyProjectOnARerun is the remedy for the one residue
// this command cannot find on its own. A project initialized before hooks moved
// to user scope still carries entries naming the plugin-bundle engine, which
// the first uninstall deleted — so the tool reports a failed hook there on
// every call. Re-running from inside that project has to clean it, at whatever
// engine path it was registered with, and must not report a clean machine.
func TestUninstallSweepsALegacyProjectOnARerun(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	a, first := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("first uninstall exit = %d:\n%s", code, first.String())
	}

	// A second project, registered by an older install at a different engine.
	legacy := t.TempDir()
	legacyHooks := filepath.Join(legacy, ".claude", "settings.local.json")
	writeFile(t, legacyHooks, `{"permissions":{"allow":["Bash(ls:*)"]},`+
		`"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command",`+
		`"command":"\"/older/plugins/openbox-observe/bin/openbox\" hook claude-code PreToolUse"}]}]}}`)
	if err := os.Chdir(legacy); err != nil {
		t.Fatal(err)
	}

	b, second := m.app(t)
	if code := uninstallAtTerminal(b); code != exitOK {
		t.Fatalf("re-run exit = %d:\n%s", code, second.String())
	}
	raw, err := os.ReadFile(legacyHooks)
	if err != nil {
		t.Fatalf("the legacy project's settings file was deleted: %v", err)
	}
	if strings.Contains(string(raw), "hook claude-code") {
		t.Errorf("the legacy registration survived a re-run from its own project:\n%s", raw)
	}
	if !strings.Contains(string(raw), "Bash(ls:*)") {
		t.Errorf("the re-run took the developer's own settings with it:\n%s", raw)
	}
	if strings.Contains(second.String(), "nothing to remove") {
		t.Errorf("a project that still carried a firing hook was reported clean:\n%s", second.String())
	}
}

// TestUninstallReportsTheProjectFileItChecked. "Only partly cleaned" is only
// actionable if the operator can see which file this run actually swept.
func TestUninstallReportsTheProjectFileItChecked(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), m.localHooks) {
		t.Errorf("the report does not name the project file it swept (%s):\n%s", m.localHooks, out.String())
	}
	// And the residue for other projects must not be described as inert: those
	// entries name a deleted engine and fail loudly on every tool call.
	s := out.String()
	idx := strings.Index(s, "settings.local.json in any project other than")
	if idx < 0 {
		t.Fatalf("the report does not mention project residue at all:\n%s", s)
	}
	window := s[idx:min(len(s), idx+600)]
	if !strings.Contains(window, "FAILED HOOK") {
		t.Errorf("project residue is not described as failing loudly:\n%s", window)
	}
}

// TestUninstallKeepsWhatARetryNeedsWhenALaneRefuses is the case the report's
// own remedy depends on. A conflicted deactivate leaves the daemon loaded and
// its env keys routed, and the activation record is the only thing that can
// restore those keys — so purging it made "resolve it and run uninstall again"
// impossible, and the second run reported a clean machine at a daemon that was
// still intercepting model calls.
func TestUninstallKeepsWhatARetryNeedsWhenALaneRefuses(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)

	// A transport lane that is routed and whose env value changed after OpenBox
	// set it: deactivate refuses rather than overwriting somebody's edit.
	settings := gatewayservice.SettingsPath(m.home)
	writeFile(t, settings, `{"env":{"HTTPS_PROXY":"http://127.0.0.1:9999"},`+
		`"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"\"/o/openbox\" hook claude-code SessionStart"}]}]}}`)
	record := activation.RecordPath(m.home)
	writeFile(t, record, `{"schema":"openbox.dev-runtime.activation/v1","lanes":{"transport":{`+
		`"managed":{"HTTPS_PROXY":"http://127.0.0.1:8790"},`+
		`"original":{"HTTPS_PROXY":{"present":false}},`+
		`"settings_path":"`+settings+`"}}}`)

	a, out := m.app(t)
	code := uninstallAtTerminal(a)
	s := out.String()
	if code == exitOK {
		t.Errorf("a refused deactivate reported success:\n%s", s)
	}
	if _, err := os.Stat(record); err != nil {
		t.Errorf("the activation record was purged despite a routed lane, so nothing can restore "+
			"its env keys: %v\n%s", err, s)
	}
	if !strings.Contains(s, "HTTPS_PROXY") {
		t.Errorf("the report does not name the key that blocked the removal:\n%s", s)
	}
	if !strings.Contains(s, "still routed") && !strings.Contains(s, "STILL ROUTED") {
		t.Errorf("the report does not say the lane is still routed:\n%s", s)
	}

	if strings.Contains(s, "There is no activation record for it") {
		t.Errorf("the report denies the record it just kept:\n%s", s)
	}

	// And the re-run must not claim a clean machine while that lane is live.
	b, second := m.app(t)
	uninstallAtTerminal(b)
	if strings.Contains(second.String(), "nothing to remove") {
		t.Errorf("the re-run reported a clean machine with a lane still routed:\n%s", second.String())
	}
}

// A changed key is not proof of routing: the value may now name a proxy that is
// not on this computer, or the settings may not be readable afterwards.
func TestLaneConflictReportsOnlyVerifiedRouting(t *testing.T) {
	for _, tc := range []struct{ name, settings, want string }{
		{"live", `{"env":{"HTTPS_PROXY":"http://127.0.0.1:9999"}}`, "STILL ROUTED"},
		{"elsewhere", `{"env":{"HTTPS_PROXY":"http://proxy.example.invalid:80"}}`, "no longer routed"},
		{"unreadable", `{`, "Routing is UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeFile(t, gatewayservice.SettingsPath(home), tc.settings)
			a, out, _ := testApp(nil)
			a.printUninstallReport(&uninstallState{failed: true, laneConflicts: []activation.Lane{activation.LaneTransport}}, uninstallInventory{home: home})
			for _, text := range []string{"STILL ROUTED", "no longer routed", "Routing is UNKNOWN"} {
				if strings.Contains(out.String(), text) != (text == tc.want) {
					t.Errorf("%q reported = %v:\n%s", text, text != tc.want, out)
				}
			}
			if !strings.Contains(out.String(), "environment key changed") {
				t.Errorf("the conflict is not named:\n%s", out)
			}
		})
	}
}

// TestUninstallDoesNotClaimALaneIsRoutedOnAPlatformWithNoDaemons. The unit
// renderer refuses an OS it has no packaging for, and reading that refusal as a
// removal failure told an operator their lanes were still intercepting model
// calls on a machine that cannot run one.
func TestUninstallDoesNotClaimALaneIsRoutedOnAPlatformWithNoDaemons(t *testing.T) {
	if code := (removalResult{}); !code.ok() {
		t.Fatal("an empty result must read as success")
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"unsupported platform", laneservice.Telemetry("", "", false).UnsupportedPlatform("windows"), false},
		{"changed value", errors.New("activation: HTTPS_PROXY changed since OpenBox set it; refusing to overwrite"), true},
		{"unit write failed", errors.New("laneservice: removing /x: permission denied"), false},
	} {
		if got := isActivationConflict(tc.err); got != tc.want {
			t.Errorf("%s: isActivationConflict = %v, want %v (only a refused deactivate leaves a lane routed)",
				tc.name, got, tc.want)
		}
	}
	if !isUnsupportedPlatform(laneservice.Telemetry("", "", false).UnsupportedPlatform("windows")) {
		t.Error("the platform refusal is not recognised, so a Windows uninstall would always exit 1")
	}
}

// TestUninstallRemovesTokenCacheAndResidue: the token cache is a live
// bearer good for up to five minutes, and it has to go with the credentials
// even though nothing in provider.Supported()'s .env inventory names it
// directly. The three residue shapes beside it (one per atomic writer this
// repo has) must all go too, and a second run must report the tool as fully
// gone rather than finding anything left to remove.
func TestUninstallRemovesTokenCacheAndResidue(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	dir := filepath.Join(home, "claude-code")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cachePath, err := devconfig.WorkloadTokenCachePathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		filepath.Base(cachePath),
		filepath.Base(cachePath) + devconfig.CICacheSuffix,
		".workload-token-123.tmp",
		".openbox-456.tmp",
		".env-789.tmp",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	a, out, errb := testApp(nil)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("uninstall exit = %d; stderr=%q", code, errb.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("claude-code's identity directory survived (err=%v)", err)
	}
	if strings.Contains(out.String(), "kept") {
		t.Errorf("something survived and was reported kept:\n%s", out.String())
	}

	b, second, errb2 := testApp(nil)
	if code := uninstallAtTerminal(b); code != exitOK {
		t.Fatalf("second uninstall exit = %d; stderr=%q", code, errb2.String())
	}
	if !strings.Contains(second.String(), "nothing to remove") {
		t.Errorf("the second run did not report a clean machine:\n%s", second.String())
	}
}

// TestInterruptedWritesSurviveAGlobHostileHome extends
// TestResidueIsFoundUnderAHomeWithGlobMetacharacters to the two residue
// shapes the token cache and Windows atomic writes add: a home containing `[`, `*` or `?` must not make
// filepath.Glob-shaped matching silently look nowhere for any of the three
// atomic writers' temp files.
func TestInterruptedWritesSurviveAGlobHostileHome(t *testing.T) {
	requireUnbound(t)
	base := t.TempDir()
	home := filepath.Join(base, "ho[me]*")
	if err := os.MkdirAll(filepath.Join(home, "claude-code"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvConfigPath, "")

	want := map[string]bool{
		filepath.Join(home, "claude-code", ".env-1.tmp"):            false,
		filepath.Join(home, "claude-code", ".workload-token-2.tmp"): false,
		filepath.Join(home, "claude-code", ".openbox-3.tmp"):        false,
	}
	for path := range want {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	got := interruptedCredentialWrites("claude-code")
	if len(got) != len(want) {
		t.Fatalf("residue sweep returned %v, want exactly the 3 seeded files %v", got, want)
	}
	for _, p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("residue sweep returned an unexpected path %s", p)
		}
	}
}

// TestUninstallCleanCheckSeesACacheOnlyMachine is uninstall's other promise:
// the clean-machine check (uninstallInventory.empty()) must count a token cache
// even when nothing else on the machine looks installed, or an operator who
// deleted everything else by hand would be told there is nothing left to
// remove while a live bearer still sits on disk.
func TestUninstallCleanCheckSeesACacheOnlyMachine(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	cachePath, err := devconfig.WorkloadTokenCachePathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, []byte(`{"expires_at":"2026-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	a, out, errb := testApp(nil)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("uninstall exit = %d; stderr=%q", code, errb.String())
	}
	if strings.Contains(out.String(), "not installed on this machine") {
		t.Errorf("a machine with only a token cache was reported clean:\n%s", out.String())
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Errorf("the token cache survived (err=%v)", err)
	}
}

// museSettingsRow is the uninstall row that says a settings.json `init`
// created was taken away again.
const museSettingsRow = "which `init` created and nothing else was in"

func installMuseTelemetry(t *testing.T, m *installedMachine, existing string) string {
	t.Helper()
	t.Setenv("HOME", m.home)
	path := providers.MuseSettingsPath()
	if existing != "" {
		writeFile(t, path, existing)
	}
	withMuseRunner(t, healthyMuse())
	inst, err := providers.Lookup(string(provider.Muse))
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Install(provider.CredentialRef{AgentID: "3f2504e0-4f89-11d3-9a0c-0305e82c3301"}); err != nil {
		t.Fatal(err)
	}
	if _, err := providers.WriteMuseTelemetry(path, m.home, "http://127.0.0.1:8789"); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUninstallSaysItRemovedAMuseSettingsFileInitCreated(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	path := installMuseTelemetry(t, m, "")

	a, first := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("first exit = %d:\n%s", code, first.String())
	}
	if exists(path) {
		t.Fatalf("%s survived uninstall:\n%s", path, first.String())
	}
	if !strings.Contains(first.String(), museSettingsRow) || !strings.Contains(first.String(), path) {
		t.Errorf("uninstall removed %s without saying so:\n%s", path, first.String())
	}

	b, second := m.app(t)
	if code := uninstallAtTerminal(b); code != exitOK {
		t.Fatalf("second exit = %d:\n%s", code, second.String())
	}
	if strings.Contains(second.String(), museSettingsRow) {
		t.Errorf("the second run reported the file again:\n%s", second.String())
	}
}

func TestUninstallKeepsAndStaysQuietAboutAMuseSettingsFileWithOtherKeys(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	path := installMuseTelemetry(t, m, "{\"schema_version\": 1, \"theme\": \"dark\"}\n")

	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, out.String())
	}
	if !exists(path) {
		t.Fatalf("%s holds the developer's keys and was removed", path)
	}
	if strings.Contains(out.String(), museSettingsRow) {
		t.Errorf("a kept file produced a removal row:\n%s", out.String())
	}
}

// TestUninstallRevokesTheStoredLogin uninstall ends the saved login at the
// identity provider before it deletes the file holding it, against the org's
// own backend. Best-effort: a failed revocation is a warning, and uninstall
// still removes everything.
func TestUninstallRevokesTheStoredLogin(t *testing.T) {
	for _, failing := range []bool{false, true} {
		t.Run(map[bool]string{false: "revoked", true: "revocation fails"}[failing], func(t *testing.T) {
			isolateHomeUnbound(t)
			requireUnbound(t)
			seedStoredLogin(t)
			if err := devconfig.WriteConfig(orgConfigPathForTest(t), devconfig.Update{BackendURL: "https://api.internal.example"}); err != nil {
				t.Fatal(err)
			}
			// What a previous auth or init leaves beside the login.
			release, err := devconfig.LockLogin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			release()
			orgEnv, err := devconfig.OrgEnvFilePath()
			if err != nil {
				t.Fatal(err)
			}

			a, out, errb := testApp(nil)
			lf := installLoginFakes(a)
			var backends []string
			var presentAtRevoke bool
			a.newRevoke = func(_ context.Context, backendURL, refreshToken string) error {
				backends = append(backends, backendURL)
				lf.revokes = append(lf.revokes, refreshToken)
				_, serr := os.Stat(orgEnv)
				presentAtRevoke = serr == nil
				if failing {
					return errors.New("revocation endpoint unreachable")
				}
				return nil
			}
			if code := uninstallAtTerminal(a); code != exitOK {
				t.Fatalf("uninstall exit = %d; stderr=%q", code, errb.String())
			}
			if len(lf.revokes) != 1 || lf.revokes[0] != testRefresh1 {
				t.Fatalf("revokes = %v, want the saved login revoked once", lf.revokes)
			}
			if backends[0] != "https://api.internal.example" {
				t.Errorf("revoked against %q, want the org's backend", backends[0])
			}
			if !presentAtRevoke {
				t.Error("the login was revoked after its file was already deleted")
			}
			if _, err := os.Stat(orgEnv); !os.IsNotExist(err) {
				t.Errorf("the org credential file survived uninstall (err=%v)", err)
			}
			if lock, err := devconfig.LoginLockPath(); err != nil {
				t.Fatal(err)
			} else if _, err := os.Stat(lock); !os.IsNotExist(err) {
				t.Errorf("the login lock file survived uninstall (err=%v)", err)
			}
			if failing && !strings.Contains(errb.String(), "could not revoke the saved login") {
				t.Errorf("a failed revocation was not reported:\n%s", errb.String())
			}
			if strings.Contains(out.String()+errb.String(), testRefresh1) {
				t.Error("the saved login reached the output")
			}
			if strings.Contains(out.String(), "control token") {
				t.Errorf("uninstall still talks about an organization control token:\n%s", out.String())
			}
		})
	}
}

func TestUninstallSweepsTheRetentionSetting(t *testing.T) {
	home := isolateHome(t)
	if err := devconfig.SetRetentionDays(30); err != nil {
		t.Fatal(err)
	}
	path, err := devconfig.RetentionPath()
	if err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(nil)
	if inv := a.uninstallInventory(home); !slices.Contains(inv.posture, path) {
		t.Fatalf("retention.json is not swept as posture: %v", inv.posture)
	}
}

func TestUninstallDoesNotRevokeAReplacementLogin(t *testing.T) {
	home := isolateHomeUnbound(t)
	seedStoredLogin(t)
	a, _, _ := testApp(nil)
	lf := installLoginFakes(a)
	inv := a.uninstallInventory(home)
	if inv.loginBackendURL == "" {
		t.Fatal("no login inventoried")
	}
	p, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(p, map[string]string{devconfig.EnvLoginRefreshToken: "changed"}); err != nil {
		t.Fatal(err)
	}
	a.revokeStoredLogin(inv)
	if len(lf.revokes) != 0 {
		t.Fatal("replacement token was sent")
	}
}
