package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/protectionpause"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// useProtectionGenerations gives the test its own seal generation store.
func useProtectionGenerations(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), weakening.FileName)
	t.Cleanup(weakening.SetStore(weakening.FileStore{Path: func() (string, error) { return path, nil }}))
}

// sealedPause is a standalone OpenBox home with a pause record in phase,
// sealed as a confirmed Pause seals it.
func sealedPause(t *testing.T, phase string) (string, *protectionRecord) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	useProtectionGenerations(t)
	doctorWrite(t, filepath.Join(home, "codex", "dev.json"), `{"mode":"standalone"}`)
	s, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	approvalsigtest.Confirmed(t, false)
	if s.PauseSeal, err = protectionpause.Seal(home, s.Transaction); err != nil {
		t.Fatal(err)
	}
	s.Phase, s.InventorySaved, s.FilesDetached = phase, true, true
	if err := s.save(home); err != nil {
		t.Fatal(err)
	}
	return home, s
}

// sealPauseForBuiltCLI seals s as a confirmed Pause would, with the key and
// the generations file a test-built CLI (testBuildX) reads from home, so that
// binary's hooks verify it.
func sealPauseForBuiltCLI(t *testing.T, home string, s *protectionRecord) {
	t.Helper()
	t.Setenv(devconfig.EnvHome, home)
	orig := keyStoreFn
	keyStoreFn = testFileStore
	t.Cleanup(func() { keyStoreFn = orig })
	if err := provisionLocal(testFileStore(), testLocalPin()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(approvalsig.SetSigner(storeSigner(testLocalPin().Read)))
	approvalsigtest.Confirmed(t, false)
	var err error
	if s.PauseSeal, err = protectionpause.Seal(home, s.Transaction); err != nil {
		t.Fatal(err)
	}
}

func pauseGeneration(t *testing.T, home string) uint64 {
	t.Helper()
	canonical, err := protectionpause.CanonicalHome(home)
	if err != nil {
		t.Fatal(err)
	}
	g, err := weakening.ReadScope(protectionpause.Scope(canonical))
	if err != nil {
		t.Fatal(err)
	}
	return g.Gens[protectionpause.Key]
}

func copyProtectionTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// signEvents counts the protection.pause records signed while the test runs.
func signEvents(t *testing.T) *int {
	t.Helper()
	n := new(int)
	approvalsig.SetObserver(func(e approvalsig.Event) {
		if e.Sign && e.Kind == protectionpause.Kind && e.Outcome == "ok" {
			*n++
		}
	})
	t.Cleanup(func() { approvalsig.SetObserver(nil) })
	return n
}

// OpenBox's own setup writes the administrator-owned hook files, so they are
// no reason to refuse a pause. An organization's configuration still is.
func TestProtectionEligibilityAllowsOpenBoxManagedHooksButNotOrganizations(t *testing.T) {
	if !protectionSupported() {
		t.Skip("desktop protection")
	}
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	for _, tool := range []string{"claude-code", "codex"} {
		mf := devconfig.ManagedHooksFileHere(tool)
		if !mf.HasLane() {
			t.Fatalf("%s has no administrator-owned hooks file here", tool)
		}
		doctorWrite(t, mf.Path, "openbox hook "+tool)
	}
	home := t.TempDir()
	doctorWrite(t, filepath.Join(home, "codex", "dev.json"), `{"mode":"standalone"}`)
	if ok, reason := protectionEligibility(home); !ok {
		t.Fatalf("refused with OpenBox's managed hook files present: %s", reason)
	}

	org := filepath.Join(home, "claude-code", "dev.json")
	doctorWrite(t, org, `{"mode":"cloud","agent_id":"test-registered"}`)
	if ok, reason := protectionEligibility(home); ok || !strings.Contains(reason, "organization") {
		t.Fatalf("organization mode: eligible=%v, %q", ok, reason)
	}
	if err := os.Remove(org); err != nil {
		t.Fatal(err)
	}

	managed := filepath.Join(t.TempDir(), "dev.json")
	doctorWrite(t, managed, `{"mode":"standalone"}`)
	t.Setenv(devconfig.EnvManagedConfig, managed)
	if ok, reason := protectionEligibility(home); ok || reason != "This device has managed OpenBox settings." {
		t.Fatalf("managed dev.json: eligible=%v, %q", ok, reason)
	}
}

// A hook stands down only on the live, confirmed seal of this home's pause.
func TestProtectionSuspendsHooksOnlyOnTheLiveConfirmedPause(t *testing.T) {
	if !protectionSupported() {
		t.Skip("desktop protection")
	}
	for _, phase := range []string{"pausing", "paused", "resuming"} {
		t.Run("sealed "+phase, func(t *testing.T) {
			home, _ := sealedPause(t, phase)
			if !protectionSuspendsHooks(home) {
				t.Fatalf("a freshly sealed %s record did not suspend hooks", phase)
			}
		})
	}

	save := func(t *testing.T, home string, s *protectionRecord) string {
		t.Helper()
		if err := s.save(home); err != nil {
			t.Fatal(err)
		}
		return home
	}
	refused := []struct {
		name   string
		change func(t *testing.T, home string, s *protectionRecord) string
	}{
		{"no record", func(t *testing.T, home string, _ *protectionRecord) string {
			if err := os.Remove(protectionStatePath(home)); err != nil {
				t.Fatal(err)
			}
			return home
		}},
		{"unsigned", func(t *testing.T, home string, s *protectionRecord) string {
			s.PauseSeal = ""
			return save(t, home, s)
		}},
		{"edited seal", func(t *testing.T, home string, s *protectionRecord) string {
			b := []byte(s.PauseSeal)
			if i := len(b) / 2; b[i] == 'A' {
				b[i] = 'B'
			} else {
				b[i] = 'A'
			}
			s.PauseSeal = string(b)
			return save(t, home, s)
		}},
		{"wrong transaction", func(t *testing.T, home string, s *protectionRecord) string {
			var err error
			if s.PauseSeal, err = protectionpause.Seal(home, strings.Repeat("ab", 16)); err != nil {
				t.Fatal(err)
			}
			return save(t, home, s)
		}},
		{"wrong home", func(t *testing.T, home string, _ *protectionRecord) string {
			other := t.TempDir()
			doctorWrite(t, filepath.Join(other, "codex", "dev.json"), `{"mode":"standalone"}`)
			copyProtectionTree(t, protectionRoot(home), protectionRoot(other))
			return other
		}},
		{"stale generation after resume", func(t *testing.T, home string, _ *protectionRecord) string {
			if err := protectionpause.Retire(home); err != nil {
				t.Fatal(err)
			}
			return home
		}},
		{"an earlier pause's seal", func(t *testing.T, home string, s *protectionRecord) string {
			if _, err := protectionpause.Seal(home, s.Transaction); err != nil {
				t.Fatal(err)
			}
			return home
		}},
		{"unreachable signer", func(t *testing.T, home string, _ *protectionRecord) string {
			t.Cleanup(approvalsigtest.Unavailable())
			return home
		}},
		{"unreachable generations", func(t *testing.T, home string, _ *protectionRecord) string {
			t.Cleanup(weakening.SetStore(weakening.FileStore{Path: func() (string, error) {
				return "", errors.New("store unavailable")
			}}))
			return home
		}},
		{"organization configuration", func(t *testing.T, home string, _ *protectionRecord) string {
			doctorWrite(t, filepath.Join(home, "codex", "dev.json"), `{"mode":"cloud","agent_id":"test-registered"}`)
			return home
		}},
		{"managed OpenBox settings", func(t *testing.T, home string, _ *protectionRecord) string {
			managed := filepath.Join(t.TempDir(), "dev.json")
			doctorWrite(t, managed, `{"mode":"standalone"}`)
			t.Setenv(devconfig.EnvManagedConfig, managed)
			return home
		}},
		{"paused with hooks still attached", func(t *testing.T, home string, s *protectionRecord) string {
			s.FilesDetached = false
			return save(t, home, s)
		}},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			home, s := sealedPause(t, "paused")
			if !protectionSuspendsHooks(home) {
				t.Fatal("the sealed fixture did not suspend hooks")
			}
			target := tc.change(t, home, s)
			if protectionSuspendsHooks(target) {
				t.Fatalf("%s suspended hooks", tc.name)
			}
		})
	}
}

// On Windows the pause's one confirmation is the consent window that signs
// its record: it names everything Pause changes, and no other window shows.
func TestProtectionPauseSignsInTheWindowsConsentWindowOnly(t *testing.T) {
	orig := lmsGOOS
	lmsGOOS = "windows"
	t.Cleanup(func() { lmsGOOS = orig })
	reasons := fakeConfirm(t, nil)
	yes := true
	windows := serviceSigner(t, &yes)

	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	useProtectionGenerations(t)
	s, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	app, _, _ := testApp(nil)
	if err := app.sealPause(home, s); err != nil {
		t.Fatal(err)
	}
	if len(*windows) != 1 || len(*reasons) != 0 {
		t.Fatalf("windows %d, other confirmations %v", len(*windows), *reasons)
	}
	for _, want := range []string{protectionPauseReason, protectionpause.Summary + ": " + protectionpause.Effects} {
		if !strings.Contains((*windows)[0], want) {
			t.Fatalf("consent window lacks %q:\n%s", want, (*windows)[0])
		}
	}
	if !s.pauseSealed(home) {
		t.Fatal("the signed pause record does not verify")
	}

	yes = false
	declined := t.TempDir()
	t.Setenv(devconfig.EnvHome, declined)
	if s, err = beginProtection(declined); err != nil {
		t.Fatal(err)
	}
	var e *machineInputError
	if err := app.sealPause(declined, s); !errors.As(err, &e) || e.code != "not_confirmed" {
		t.Fatalf("declined window = %v", err)
	}
	if len(*windows) != 2 || s.PauseSeal != "" || pauseGeneration(t, declined) != 0 {
		t.Fatalf("a declined window sealed: windows %d, seal %q", len(*windows), s.PauseSeal)
	}
}

func pauseLifecycle(t *testing.T) (string, func(op string, want int) []byte) {
	t.Helper()
	_, home, command := pauseLifecycleHarness(t)
	return home, command
}

// pauseLifecycleHarness is pauseLifecycle with the developer's home the
// commands run in.
func pauseLifecycleHarness(t *testing.T) (*laneHarness, string, func(op string, want int) []byte) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("macOS LaunchAgents")
	}
	h := newLaneHarness(t)
	// No OpenBox background service is installed: launchd knows none.
	run = func(name string, args ...string) error {
		if name == "launchctl" && len(args) > 0 && args[0] == "print" {
			return errors.New("Could not find service")
		}
		t.Fatalf("unexpected command %s %v", name, args)
		return nil
	}
	config, err := devconfig.DevConfigPathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, config, `{"mode":"standalone"}`)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	return h, home, func(op string, want int) []byte {
		t.Helper()
		a, out, stderr := testApp(map[string]string{"HOME": h.home})
		if got := a.run([]string{protectionCommand, op, "--json"}); got != want {
			t.Fatalf("%s exit %d, want %d\n%s\n%s", op, got, want, out, stderr)
		}
		return out.Bytes()
	}
}

func managedHookSums(t *testing.T) map[string][sha256.Size]byte {
	t.Helper()
	sums := map[string][sha256.Size]byte{}
	for _, tool := range []string{"claude-code", "codex"} {
		path := devconfig.ManagedHooksFileHere(tool).Path
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sums[path] = sha256.Sum256(raw)
	}
	return sums
}

// With OpenBox's hooks in the administrator-owned files, Pause asks once,
// seals one record and leaves those files as they are; Resume retires the
// seal, so a copy of the paused record written back suspends nothing.
func TestProtectionPauseWithManagedHooksSealsOnceAndResumeRetiresIt(t *testing.T) {
	home, command := pauseLifecycle(t)
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	doctorWrite(t, devconfig.ManagedHooksFileHere("claude-code").Path,
		`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"/engine/openbox hook claude-code PreToolUse"}]}]}}`)
	doctorWrite(t, devconfig.ManagedHooksFileHere("codex").Path, "[hooks]\n# openbox hook codex\n")
	before := managedHookSums(t)
	reasons := fakeConfirm(t, nil)
	signed := signEvents(t)

	command("pause", exitOK)
	if len(*reasons) != 1 || *signed != 1 {
		t.Fatalf("pause asked %d times and signed %d records", len(*reasons), *signed)
	}
	status := string(command("status", exitOK))
	for _, want := range []string{`"phase":"paused"`, `"eligible":true`, `"reason":""`, `"pending_admin":false`} {
		if !strings.Contains(status, want) {
			t.Fatalf("status lacks %s: %s", want, status)
		}
	}
	if !protectionSuspendsHooks(home) {
		t.Fatal("the confirmed pause did not suspend hooks")
	}
	command("pause-for-quit", exitOK)
	if len(*reasons) != 1 || *signed != 1 {
		t.Fatalf("an already paused pause-for-quit asked again: %d, %d", len(*reasons), *signed)
	}

	replay := t.TempDir()
	copyProtectionTree(t, protectionRoot(home), replay)
	paused := pauseGeneration(t, home)
	if resumed := string(command("resume", exitOK)); !strings.Contains(resumed, `"pending_admin":false`) ||
		!strings.Contains(resumed, `"phase":"active"`) {
		t.Fatalf("resume result: %s", resumed)
	}
	if got := pauseGeneration(t, home); got != paused+1 {
		t.Fatalf("resume left the pause generation at %d, want %d", got, paused+1)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("hooks still suspended after resume")
	}
	if err := os.RemoveAll(protectionRoot(home)); err != nil {
		t.Fatal(err)
	}
	copyProtectionTree(t, replay, protectionRoot(home))
	if protectionSuspendsHooks(home) {
		t.Fatal("a replayed copy of the paused record suspended hooks")
	}
	for path, sum := range managedHookSums(t) {
		if sum != before[path] {
			t.Fatalf("Pause or Resume changed the administrator-owned %s", path)
		}
	}
}

// A declined confirmation changes nothing: no record, no seal, no generation.
func TestProtectionPauseDeclinedWritesNothing(t *testing.T) {
	home, command := pauseLifecycle(t)
	fakeConfirm(t, errNotConfirmed)
	signed := signEvents(t)
	out := command("pause", exitError)
	if res := terminalEvent(t, requireMachineLines(t, string(out))); res["code"] != "not_confirmed" {
		t.Fatalf("declined pause = %v", res)
	}
	if _, err := os.Stat(protectionStatePath(home)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a declined pause left a record: %v", err)
	}
	if *signed != 0 || pauseGeneration(t, home) != 0 {
		t.Fatalf("a declined pause signed %d records or moved the generation", *signed)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("a declined pause suspended hooks")
	}
}

// A check that refuses the pause after its confirmation ends the begun pause
// and retires its seal, so nothing is left that could stand the hooks down.
func TestProtectionPauseRefusedAfterConfirmationRetiresTheSeal(t *testing.T) {
	home, command := pauseLifecycle(t)
	reasons := fakeConfirm(t, nil)
	signed := signEvents(t)
	run = func(string, ...string) error { return errors.New("launchd did not answer") }
	out := string(command("pause", exitError))
	if !strings.Contains(out, "Could not verify the OpenBox background services") || len(*reasons) != 1 || *signed != 1 {
		t.Fatalf("pause = %s (confirmations %d, signed %d)", out, len(*reasons), *signed)
	}
	if _, err := os.Stat(protectionStatePath(home)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a refused pause left a record: %v", err)
	}
	if gen := pauseGeneration(t, home); gen == 0 || gen%2 != 0 {
		t.Fatalf("the refused pause's seal is still live (generation %d)", gen)
	}
}

// A record an earlier build wrote carries no seal: it suspends nothing,
// Pause confirms and seals it again, and Resume clears it.
func TestProtectionPauseResealsAnEarlierBuildsRecord(t *testing.T) {
	home, command := pauseLifecycle(t)
	reasons := fakeConfirm(t, nil)
	command("pause", exitOK)
	s, err := readProtection(home)
	if err != nil || s == nil {
		t.Fatalf("paused record = %v, %v", s, err)
	}
	s.PauseSeal = ""
	if err := s.save(home); err != nil {
		t.Fatal(err)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("an unsigned record suspended hooks")
	}
	command("status", exitError)
	command("pause", exitOK)
	if len(*reasons) != 2 || !protectionSuspendsHooks(home) {
		t.Fatalf("pause did not confirm and seal the earlier record again: %d confirmations", len(*reasons))
	}
	if s, err = readProtection(home); err != nil {
		t.Fatal(err)
	}
	s.PauseSeal = ""
	if err := s.save(home); err != nil {
		t.Fatal(err)
	}
	command("resume", exitOK)
	if s, err := readProtection(home); s != nil || err != nil {
		t.Fatalf("resume left %v, %v", s, err)
	}
}

// failPauseAt stops every pause at the named step, after running before.
func failPauseAt(t *testing.T, at string, before func()) {
	t.Helper()
	orig := runPauseStep
	runPauseStep = func(name string, step func() error) error {
		if name != at {
			return orig(name, step)
		}
		if before != nil {
			before()
		}
		return errors.New("injected " + at + " failure")
	}
	t.Cleanup(func() { runPauseStep = orig })
}

// routedPauseLifecycle is pauseLifecycle on a developer whose Claude Code
// settings route to OpenBox's gateway, so a test sees Pause detach the route
// and Resume put it back.
func routedPauseLifecycle(t *testing.T) (home, settings string, command func(op string, want int) []byte) {
	t.Helper()
	_, home, settings, command = routedPauseHarness(t)
	return home, settings, command
}

// routedPauseHarness is routedPauseLifecycle with the developer's home.
func routedPauseHarness(t *testing.T) (h *laneHarness, home, settings string, command func(op string, want int) []byte) {
	t.Helper()
	h, home, command = pauseLifecycleHarness(t)
	settings = claudeSettingsPath(h.home)
	doctorWrite(t, settings, `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}`)
	if _, err := activation.Activate(h.home, settings, activation.LaneGateway, map[string]string{"ANTHROPIC_BASE_URL": pauseTestRoute}); err != nil {
		t.Fatal(err)
	}
	return h, home, settings, command
}

// unfinishedPause leaves a confirmed pause pausing with its settings
// detached, as a pause whose administrator step was cancelled, or that was
// interrupted, leaves it.
func unfinishedPause(t *testing.T, userHome, home string) {
	t.Helper()
	s, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	approvalsigtest.Confirmed(t, false)
	if s.PauseSeal, err = protectionpause.Seal(home, s.Transaction); err != nil {
		t.Fatal(err)
	}
	s.InventorySaved = true
	if err := s.save(home); err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(map[string]string{"HOME": userHome})
	if err := a.detachProtectionFiles(userHome, home, s); err != nil {
		t.Fatal(err)
	}
	s.FilesDetached = true
	if err := s.save(home); err != nil {
		t.Fatal(err)
	}
	if !protectionSuspendsHooks(home) {
		t.Fatal("the unfinished pause does not suspend hooks")
	}
}

// Resume of a pause left pausing (the desktop runs it when a pause's
// administrator step is cancelled or fails) rolls it back as a failed pause
// is: protection comes back on, or the record is left paused for Resume.
func TestProtectionResumeRollsBackAnUnfinishedPause(t *testing.T) {
	t.Run("protection back on", func(t *testing.T) {
		h, home, settings, command := routedPauseHarness(t)
		unfinishedPause(t, h.home, home)
		if resumed := string(command("resume", exitOK)); !strings.Contains(resumed, `"phase":"active"`) {
			t.Fatalf("resume = %s", resumed)
		}
		if protectionSuspendsHooks(home) || protectionStatusPhase(home) != "" {
			t.Fatalf("after resume: suspended %v, status %q", protectionSuspendsHooks(home), protectionStatusPhase(home))
		}
		if gen := pauseGeneration(t, home); gen%2 != 0 {
			t.Fatalf("resume left the pause generation live (%d)", gen)
		}
		if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != pauseTestRoute {
			t.Fatalf("resume left the route at %q", got)
		}
	})
	t.Run("left paused", func(t *testing.T) {
		h, home, settings, command := routedPauseHarness(t)
		unfinishedPause(t, h.home, home)
		doctorWrite(t, settings, `{"env":{"ANTHROPIC_BASE_URL":"https://edited.invalid"}}`)
		if out := string(command("resume", exitError)); !strings.Contains(out, "Choose Resume OpenBox to finish") {
			t.Fatalf("resume = %s", out)
		}
		if phase := protectionStatusPhase(home); phase != "paused" {
			t.Fatalf("status reports %q, want paused", phase)
		}
		if protectionSuspendsHooks(home) {
			t.Fatal("the record left paused still suspends hooks")
		}
		doctorWrite(t, settings, `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}`)
		command("resume", exitOK)
		if s, err := readProtection(home); s != nil || err != nil {
			t.Fatalf("resume left %v, %v", s, err)
		}
	})
}

const pauseTestRoute = "http://127.0.0.1:8788"

// A confirmed pause that stops at any step after its confirmation rolls back
// through Resume: the seal is retired, the route is back, nothing reads as
// paused, and Pause can be run again.
func TestProtectionPauseThatStopsPartWayRollsBack(t *testing.T) {
	for _, step := range []string{"relay", "detach", "pac", "services", "verify"} {
		t.Run(step, func(t *testing.T) {
			home, settings, command := routedPauseLifecycle(t)
			fakeConfirm(t, nil)
			failPauseAt(t, step, nil)

			out := string(command("pause", exitError))
			if !strings.Contains(out, "Pause did not finish; protection is on") || !strings.Contains(out, "injected "+step) {
				t.Fatalf("pause = %s", out)
			}
			if protectionSuspendsHooks(home) {
				t.Fatal("hooks are suspended after a pause that rolled back")
			}
			if phase := protectionStatusPhase(home); phase != "" {
				t.Fatalf("status reports protection %q after the rollback", phase)
			}
			if status := string(command("status", exitOK)); !strings.Contains(status, `"phase":"active"`) {
				t.Fatalf("lifecycle status after the rollback: %s", status)
			}
			if gen := pauseGeneration(t, home); gen == 0 || gen%2 != 0 {
				t.Fatalf("the rolled-back pause's seal is still live (generation %d)", gen)
			}
			if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != pauseTestRoute {
				t.Fatalf("the rollback left the route at %q", got)
			}

			runPauseStep = func(_ string, run func() error) error { return run() }
			command("pause", exitOK)
			if !protectionSuspendsHooks(home) || protectionStatusPhase(home) != "paused" {
				t.Fatal("Pause did not run again after the rollback")
			}
			command("resume", exitOK)
		})
	}
}

// A rollback that cannot finish leaves the record paused, so status never
// reads as protected, and says to resume; Resume then finishes it.
func TestProtectionPauseRollbackThatFailsStaysPaused(t *testing.T) {
	home, settings, command := routedPauseLifecycle(t)
	fakeConfirm(t, nil)
	// The developer edits the route Pause removed, so Resume keeps their
	// settings and stops.
	failPauseAt(t, "services", func() {
		doctorWrite(t, settings, `{"env":{"ANTHROPIC_BASE_URL":"https://edited.invalid"}}`)
	})

	out := string(command("pause", exitError))
	if !strings.Contains(out, "could not turn protection back on") || !strings.Contains(out, "Resume OpenBox") {
		t.Fatalf("pause = %s", out)
	}
	if phase := protectionStatusPhase(home); phase != "paused" {
		t.Fatalf("status reports %q after a failed rollback, want paused", phase)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("the failed rollback left the retired seal suspending hooks")
	}

	runPauseStep = func(_ string, run func() error) error { return run() }
	doctorWrite(t, settings, `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}`)
	command("resume", exitOK)
	if s, err := readProtection(home); s != nil || err != nil {
		t.Fatalf("resume left %v, %v", s, err)
	}
	if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != pauseTestRoute {
		t.Fatalf("resume left the route at %q", got)
	}
}

// When the seal of an abandoned pause cannot be retired, abandonProtection
// says so and keeps the record and its journal; a later Resume retires the
// live generation, with the record or without it.
func TestProtectionAbandonSurfacesARetireFailure(t *testing.T) {
	for _, recordLost := range []bool{false, true} {
		t.Run(fmt.Sprintf("record lost %v", recordLost), func(t *testing.T) {
			home, command := pauseLifecycle(t)
			useProtectionGenerations(t)
			s, err := beginProtection(home)
			if err != nil {
				t.Fatal(err)
			}
			approvalsigtest.Confirmed(t, false)
			if s.PauseSeal, err = protectionpause.Seal(home, s.Transaction); err != nil {
				t.Fatal(err)
			}
			if err := s.save(home); err != nil {
				t.Fatal(err)
			}

			restore := weakening.SetStore(weakening.FileStore{Path: func() (string, error) {
				return "", errors.New("store unavailable")
			}})
			err = abandonProtection(home, s)
			restore()
			if err == nil {
				t.Fatal("abandonProtection hid the Retire failure")
			}
			if kept, err := readProtection(home); err != nil || kept == nil || kept.Transaction != s.Transaction {
				t.Fatalf("the record was not kept for recovery: %v, %v", kept, err)
			}
			dir, err := setuptransaction.Path(protectionRoot(home), s.Transaction)
			if err != nil {
				t.Fatal(err)
			}
			if journal, err := setuptransaction.Read(dir); err != nil || journal.Status != "active" {
				t.Fatalf("the journal was not kept for recovery: %+v, %v", journal, err)
			}
			if gen := pauseGeneration(t, home); gen%2 != 1 {
				t.Fatalf("generation %d is not the live pause", gen)
			}

			if recordLost {
				if err := os.Remove(protectionStatePath(home)); err != nil {
					t.Fatal(err)
				}
			}
			command("resume", exitOK)
			if gen := pauseGeneration(t, home); gen%2 != 0 {
				t.Fatalf("resume left the pause generation live (%d)", gen)
			}
			if kept, err := readProtection(home); kept != nil || err != nil {
				t.Fatalf("resume left %v, %v", kept, err)
			}
		})
	}
}
