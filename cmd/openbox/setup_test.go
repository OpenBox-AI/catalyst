package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func setupTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		b, e := os.ReadFile(path)
		out[path] = string(b)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSetupRollbackRecoversJournalLeftBeforeInstallation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	t.Setenv(setuptransaction.Env, "")
	id := strings.Repeat("a", 32)
	dir, err := setuptransaction.Path(home, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// The old build renamed this first journal into place before the directory
	// flush failed, so it never returned the transaction ID to the desktop.
	journal := fmt.Sprintf(`{"schema_version":1,"transaction":%q,"owner_pid":%d,"status":"active","entries":[]}`, id, os.Getpid())
	if err := os.WriteFile(filepath.Join(dir, "journal.json"), []byte(journal), 0600); err != nil {
		t.Fatal(err)
	}
	if pending, err := setupPending(); err != nil || pending["transaction"] != id {
		t.Fatalf("previous setup was not found: %v, %v", pending, err)
	}

	for i := 0; i < 2; i++ {
		a, out, errb := testApp(nil)
		if code := a.run([]string{"setup", "rollback", "--transaction", id, "--json"}); code != exitOK {
			t.Fatalf("rollback %d: exit %d, %s%s", i+1, code, out, errb)
		}
	}
	if pending, err := setupPending(); err != nil || pending["recovery_required"] != false {
		t.Fatalf("rollback did not clear recovery: %v, %v", pending, err)
	}
}

func TestSetupWindowsRecoveryResumesTasksWhenRecoveryCannotProceed(t *testing.T) {
	for _, partial := range []bool{true, false} {
		t.Run(fmt.Sprintf("quiesce_conflict_%t", partial), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("OPENBOX_HOME", home)
			id, err := setuptransaction.Begin(home, os.Getpid(), nil)
			if err != nil {
				t.Fatal(err)
			}
			dir, _ := setuptransaction.Path(home, id)
			t.Setenv(setuptransaction.Env, dir)
			for _, name := range []string{"scanner", "telemetry"} {
				if err := setuptransaction.CaptureService(setuptransaction.Service{
					Path: filepath.Join(home, name+".json"), Label: "ai.openbox." + name, Unit: "openbox-" + name,
					Windows: &setuptransaction.WindowsTask{Name: name},
				}); err != nil {
					t.Fatal(err)
				}
			}
			descriptor := filepath.Join(home, "scanner.json")
			if err := setuptransaction.Record(dir, descriptor, []byte("attempt descriptor"), 0600, false); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(descriptor, []byte("attempt descriptor"), 0600); err != nil {
				t.Fatal(err)
			}
			settings := filepath.Join(home, "settings.json")
			if err := setuptransaction.Record(dir, settings, []byte("attempt settings"), 0600, false); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(settings, []byte("independent edit"), 0600); err != nil {
				t.Fatal(err)
			}
			var resumed []string
			original := quiesceSetupWindowsLane
			t.Cleanup(func() { quiesceSetupWindowsLane = original })
			quiesceSetupWindowsLane = func(_ string, s setuptransaction.Service) (func() error, error) {
				if partial && s.Windows.Name == "telemetry" {
					return nil, errors.New("task changed concurrently")
				}
				return func() error { resumed = append(resumed, s.Windows.Name); return nil }, nil
			}
			a, _, _ := testApp(nil)
			if err := a.rollbackSetup(dir); err == nil {
				t.Fatal("recovery should report the conflict")
			}
			want := []string{"telemetry", "scanner"}
			if partial {
				want = []string{"scanner"}
			}
			if !reflect.DeepEqual(resumed, want) {
				t.Fatalf("quiesced task state was not restored: got %v, want %v", resumed, want)
			}
			for p, want := range map[string]string{descriptor: "attempt descriptor", settings: "independent edit"} {
				if got, err := os.ReadFile(p); err != nil || string(got) != want {
					t.Fatalf("recovery discarded a file needed for retry: %s: %v", p, err)
				}
			}
		})
	}
}

func TestSetupSecondProviderFailureRestoresClaudeInstallation(t *testing.T) {
	home := isolateStandaloneHome(t)
	settings := providers.ClaudeUserSettingsPath()
	before := []byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"user-hook"}]}]},"env":{"HTTPS_PROXY":"corporate"},"user_setting":true}`)
	if err := os.MkdirAll(filepath.Dir(settings), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, before, 0640); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(os.Getenv("HOME"), ".local", "bin", "openbox")
	if err := os.MkdirAll(filepath.Dir(stable), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stable, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	runStep := func(input string) (int, string) {
		a, out, errb := testApp(nil)
		a.stdin = strings.NewReader(input)
		code := a.run([]string{"setup", "run", "--transaction", id, "--json"})
		return code, out.String() + errb.String()
	}
	if code, out := runStep(`{"args":["init","--provider","claude-code","--standalone"]}`); code != 0 {
		t.Fatalf("first install: %d %s", code, out)
	}
	after, _ := os.ReadFile(settings)
	if bytes.Equal(before, after) || !hooksInstalled("claude-code") {
		t.Fatal("first provider did not install real hooks")
	}
	if code, _ := runStep(`{"args":["init","--provider","unknown","--standalone"]}`); code == 0 {
		t.Fatal("second provider unexpectedly succeeded")
	}
	restored, err := os.ReadFile(settings)
	if err != nil || !bytes.Equal(before, restored) {
		t.Fatalf("Claude settings not restored: %v %s", err, restored)
	}
	if hooksInstalled("claude-code") {
		t.Fatal("attempt-owned hooks survived")
	}
	if info, err := os.Stat(settings); err != nil || info.Mode().Perm() != 0640 {
		t.Fatal("settings mode lost", err)
	}
	if _, err := os.Stat(stable); err != nil {
		t.Fatal("pre-existing stable CLI removed", err)
	}
}

// Dotfiles managers link an agent's settings file, or the whole folder it is in.
func TestSetupKeepsLinkedSettingsFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		for _, folder := range []bool{false, true} {
			for _, mode := range []os.FileMode{0o600, 0o644} {
				t.Run(fmt.Sprintf("%s folder=%t %o", tool, folder, mode), func(t *testing.T) {
					home := isolateStandaloneHome(t)
					withMuseRunner(t, museVersion("1.4.0"))
					stable := filepath.Join(os.Getenv("HOME"), ".local", "bin", "openbox")
					doctorWrite(t, stable, "#!/bin/sh\nexit 0\n")
					if err := os.Chmod(stable, 0o755); err != nil {
						t.Fatal(err)
					}
					file := providers.SettingsFiles(tool)[0]
					before := map[string]string{
						"claude-code": "{\n  \"zebra\": \"a && b\",\n  \"apple\": 12345678901234567890\n}\n",
						"codex":       "# mine\nmodel = \"first\"\n",
						"muse":        "{\n  \"schema_version\": 1\n}\n",
					}[tool]
					link, target := file, filepath.Join(os.Getenv("HOME"), "dotfiles", tool, filepath.Base(file))
					if folder {
						link = filepath.Dir(file)
					}
					if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(target, []byte(before), mode); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(target, mode); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
						t.Fatal(err)
					}
					leads := target
					if folder {
						leads = filepath.Dir(target)
					}
					if err := os.Symlink(leads, link); err != nil {
						t.Fatal(err)
					}
					check := func(when string, unchanged bool) {
						t.Helper()
						if got, err := os.Readlink(link); err != nil || got != leads {
							t.Fatalf("%s: the link is gone: %q %v", when, got, err)
						}
						raw, err := os.ReadFile(target)
						if err != nil || (string(raw) == before) != unchanged {
							t.Fatalf("%s: dotfiles copy is %q, %v", when, raw, err)
						}
						if info, err := os.Stat(target); err != nil || info.Mode().Perm() != mode {
							t.Fatalf("%s: mode %v, want %v", when, info.Mode().Perm(), mode)
						}
					}
					id, err := setuptransaction.Begin(home, os.Getpid(), nil)
					if err != nil {
						t.Fatal(err)
					}
					runStep := func(provider string) (int, string) {
						a, out, errb := testApp(nil)
						a.stdin = strings.NewReader(`{"args":["init","--provider","` + provider + `","--standalone"]}`)
						code := a.run([]string{"setup", "run", "--transaction", id, "--json"})
						return code, out.String() + errb.String()
					}
					if code, out := runStep(tool); code != 0 {
						t.Fatalf("setup: %d %s", code, out)
					}
					check("after setup", tool == "codex" && runtime.GOOS != "darwin" && !providers.HasOwnedCodexOtel(file))
					if code, _ := runStep("unknown"); code == 0 {
						t.Fatal("second provider unexpectedly succeeded")
					}
					check("after the failed setup", true)
				})
			}
		}
	}
}

func TestSetupNamesALinkThatLeadsNowhere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		for _, loop := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s loop=%t", tool, loop), func(t *testing.T) {
				home := isolateStandaloneHome(t)
				withMuseRunner(t, museVersion("1.4.0"))
				file := providers.SettingsFiles(tool)[0]
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				before := setupTree(t, home)
				leads := filepath.Join(os.Getenv("HOME"), "missing")
				if loop {
					leads = file
				}
				if err := os.Symlink(leads, file); err != nil {
					t.Fatal(err)
				}
				a, out, errb := testApp(nil)
				if code := a.run([]string{"init", "--provider", tool, "--standalone"}); code == 0 {
					t.Fatal("setup wrote through a broken link")
				}
				said := out.String() + errb.String()
				if !strings.Contains(said, setuptransaction.DisplayPath(file)) || !strings.Contains(said, "Fix or remove the link") {
					t.Fatalf("message: %s", said)
				}
				if got, err := os.Readlink(file); err != nil || got != leads {
					t.Fatalf("the link changed: %q %v", got, err)
				}
				if left, err := os.ReadDir(filepath.Dir(file)); err != nil || len(left) != 1 {
					t.Fatalf("files were written: %v %v", left, err)
				}
				if after := setupTree(t, home); !reflect.DeepEqual(before, after) {
					t.Fatalf("Catalyst wrote its own state: %v", after)
				}
			})
		}
	}
}

func TestSetupRequiredLaneFailureCannotBorrowAnExistingListenersHealth(t *testing.T) {
	home := isolateStandaloneHome(t)
	stable := filepath.Join(os.Getenv("HOME"), ".local", "bin", "openbox")
	if err := os.MkdirAll(filepath.Dir(stable), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stable, []byte("runtime"), 0755); err != nil {
		t.Fatal(err)
	}
	// Install another provider's working shared receiver before attempting Claude.
	initStandalone(t, "codex")
	priorListen := waitForListenerFn
	t.Cleanup(func() { waitForListenerFn = priorListen })
	waitForListenerFn = func(string, time.Duration) bool { return false }
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	a.stdin = strings.NewReader(`{"args":["init","--provider","claude-code","--standalone"]}`)
	if code := a.run([]string{"setup", "run", "--transaction", id, "--json"}); code == 0 {
		t.Fatalf("failed required lane reported success: %s %s", out, errb)
	}
	if hooksInstalled("claude-code") {
		t.Fatal("failed setup left installed hooks")
	}
	if !hooksInstalled("codex") {
		t.Fatal("failed setup removed the existing provider's hooks")
	}
	dir, _ := setuptransaction.Path(home, id)
	s, err := setuptransaction.Read(dir)
	if err != nil || s.Status != "rolled_back" {
		t.Fatal(s.Status, err)
	}
}

func TestSetupRejectsCrossOperationFieldsAndExtraFlags(t *testing.T) {
	for _, input := range []string{`{"args":["analytics","enable"],"input":null}`, `{"args":["analytics","enable"]}`} {
		if err := validateSetupInput("run", []byte(input)); err != nil {
			t.Fatalf("rejected native no-input request: %v", err)
		}
	}
	for _, tc := range []struct{ op, input string }{
		{"commit", `{"owner_pid":42}`}, {"begin", `{"args":["init"]}`},
		{"run", `{"input":[]}`}, {"run", `null`},
	} {
		if err := validateSetupInput(tc.op, []byte(tc.input)); err == nil {
			t.Fatalf("accepted %s %s", tc.op, tc.input)
		}
	}
	for _, args := range [][]string{{"auth", "--logout"}, {"init", "--provider", "claude-code", "--all"}, {"config", "set", "extra"}} {
		if allowedSetupCommand(args) {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestSetupOrgLinkOnlyTouchesSelectedProviders(t *testing.T) {
	home := isolateHomeUnbound(t)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := setuptransaction.Path(home, id)
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error { s.Providers = []string{"claude-code"}; return nil }); err != nil {
		t.Fatal(err)
	}
	t.Setenv(setuptransaction.Env, dir)
	var claimed []string
	a, _, _ := testApp(nil)
	code := a.claimAgents(context.Background(), loginDeps{agents: func() []registeredAgent {
		return []registeredAgent{{tool: "claude-code", agentID: "selected"}, {tool: "codex", agentID: "unselected"}}
	}, login: func(context.Context) (string, error) { return "transient", nil }, nonce: func(context.Context, string) (string, error) { return "nonce", nil }, claim: func(_ context.Context, _ string, id, _ string) error { claimed = append(claimed, id); return nil }})
	if code != 0 || !reflect.DeepEqual(claimed, []string{"selected"}) {
		t.Fatal(code, claimed)
	}
}
func TestSetupPrerequisitesNeverWriteFreshOrExistingHome(t *testing.T) {
	previousFetch := fetchInitialJev
	t.Cleanup(func() { fetchInitialJev = previousFetch })
	fetchInitialJev = func(string, lms.JevWeight) error { t.Fatal("prerequisites attempted a Jev download"); return nil }
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "expired-existing"}[existing], func(t *testing.T) {
			home := isolateHomeUnbound(t)
			fakeCheckers(t, lms.Claude)
			previous := trace.Dir()
			traceDir := t.TempDir()
			trace.SetDir(traceDir)
			t.Cleanup(func() { trace.SetDir(previous) })
			if existing {
				p := filepath.Join(home, "alignment", "expired.json")
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(`{"expires_at":"2000-01-01T00:00:00Z","user_data":"retain"}`), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				home = filepath.Join(home, "fresh")
				t.Setenv(devconfig.EnvHome, home)
			}
			roots := []string{home, os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME"), os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("CODEX_HOME")}
			before := map[string]map[string]string{}
			for _, root := range roots {
				before[root] = setupTree(t, root)
			}
			a, out, errb := testApp(nil)
			if code := a.run([]string{"setup", "prerequisites", "--json"}); code != 0 {
				t.Fatalf("%d %s", code, errb)
			}
			doc := requireMachineLines(t, out.String())[0]
			if doc["tools"] == nil || doc["checker_options"] == nil {
				t.Fatal(doc)
			}
			for _, root := range roots {
				if !reflect.DeepEqual(before[root], setupTree(t, root)) {
					t.Fatalf("prerequisites mutated %s", root)
				}
			}
			if len(setupTree(t, traceDir)) != 0 {
				t.Fatal("prerequisites wrote trace")
			}
			if !existing {
				if _, e := os.Stat(home); !os.IsNotExist(e) {
					t.Fatal("created fresh home")
				}
			}
		})
	}
}

func TestSetupPendingRemainsReadableWithCorruptConfiguration(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprint(pending), func(t *testing.T) {
			home := isolateHomeUnbound(t)
			for _, path := range []string{filepath.Join(home, "inference.json"), filepath.Join(home, "claude-code", "dev.json")} {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("broken config"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var id string
			if pending {
				var err error
				id, err = setuptransaction.Begin(home, os.Getpid(), nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			before := setupTree(t, home)
			a, out, errb := testApp(nil)
			if code := a.run([]string{"setup", "pending", "--json"}); code != 0 {
				t.Fatalf("pending %d: %s %s", code, out, errb)
			}
			doc := requireMachineLines(t, out.String())[0]
			if doc["recovery_required"] != pending || pending && doc["transaction"] != id {
				t.Fatal(doc)
			}
			if !reflect.DeepEqual(before, setupTree(t, home)) {
				t.Fatal("journal discovery wrote configuration")
			}
		})
	}
}

func TestSetupMigrationRollbackRestoresLegacyServiceAndFiles(t *testing.T) {
	home := isolateHomeUnbound(t)
	f := newLMSFixture(t, true)
	stableDir := filepath.Join(os.Getenv("HOME"), ".local", "bin")
	if err := os.MkdirAll(stableDir, 0755); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(stableDir, "openbox"), filepath.Join(stableDir, laneservice.LMSBinary), f.unitPath(), filepath.Join(home, "lms-state.json")}
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("legacy-content"), 0640); err != nil {
			t.Fatal(err)
		}
	}
	before := setupTree(t, stableDir)
	oldVerify := verifyHelper
	t.Cleanup(func() { verifyHelper = oldVerify })
	verifyHelper = func(context.Context, string) error { return nil }
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := setuptransaction.Path(home, id)
	t.Setenv(setuptransaction.Env, dir)
	a, _, errb := testApp(nil)
	if code := a.runLMSMigrate(nil); code != 0 {
		t.Fatal(code, errb)
	}
	if fileExists(f.unitPath()) || fileExists(paths[1]) {
		t.Fatal("legacy migration did not remove unit/binary")
	}
	if err := a.rollbackSetup(dir); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, setupTree(t, stableDir)) {
		t.Fatal("legacy runtime not restored")
	}
	for _, p := range paths {
		raw, e := os.ReadFile(p)
		if e != nil || string(raw) != "legacy-content" {
			t.Fatalf("%s: %v", p, e)
		}
	}
	// The legacy service exists only on macOS. The file migration fixture is
	// portable; native service restoration is covered separately below.
	if runtime.GOOS == "darwin" && f.called("launchctl bootstrap") == 0 {
		t.Fatal("previous legacy service was not reloaded")
	}
}

func TestSetupRollbackRestoresRunningNativeService(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires a supported service supervisor")
	}
	home := isolateHomeUnbound(t)
	spec := laneservice.Telemetry("127.0.0.1:4318", "", false)
	service := identityOf(spec, os.Getenv("HOME"))
	if err := os.MkdirAll(filepath.Dir(service.unitPath), 0700); err != nil {
		t.Fatal(err)
	}
	const contents = "existing service configuration"
	if err := os.WriteFile(service.unitPath, []byte(contents), 0640); err != nil {
		t.Fatal(err)
	}
	previousRun := run
	t.Cleanup(func() { run = previousRun })
	var calls []string
	run = func(name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil
	}
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := setuptransaction.Path(home, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(setuptransaction.Env, dir)
	if err := captureSetupService(service); err != nil {
		t.Fatal(err)
	}
	state, err := setuptransaction.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Services) != 1 || !state.Services[0].Running {
		t.Fatalf("running service was not captured: %+v", state.Services)
	}
	if err := setuptransaction.Remove(service.unitPath); err != nil {
		t.Fatal(err)
	}
	if fileExists(service.unitPath) {
		t.Fatal("service was not removed")
	}
	calls = nil
	a, _, _ := testApp(nil)
	if err := a.rollbackSetup(dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(service.unitPath)
	if err != nil || string(raw) != contents {
		t.Fatalf("service contents not restored: %q %v", raw, err)
	}
	if info, err := os.Stat(service.unitPath); err != nil || info.Mode().Perm() != 0640 {
		t.Fatal("service mode not restored", err)
	}
	want := []string{"launchctl bootstrap gui/" + currentUID() + " " + service.unitPath}
	if runtime.GOOS == "linux" {
		want = []string{"systemctl --user daemon-reload", "systemctl --user enable --now " + service.systemdUnit}
	}
	if len(calls) < len(want) || !reflect.DeepEqual(calls[len(calls)-len(want):], want) {
		t.Fatalf("restored service was not reloaded and started: want final calls %q, calls %q", want, calls)
	}
}

func TestSetupWatchdogPreservesCompletedWorkerChanges(t *testing.T) {
	home := isolateHomeUnbound(t)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := setuptransaction.Path(home, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(setuptransaction.Env, dir)
	consent := filepath.Join(home, analyticsConsentFile)
	contents := []byte(`{"enabled":true}`)
	if err := setuptransaction.BeforeWrite(consent, contents, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(consent, contents, 0600); err != nil {
		t.Fatal(err)
	}
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error {
		s.OwnerIdentity = setupProcessIdentity(os.Getpid())
		s.WorkerPID = os.Getpid()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	observed, err := setuptransaction.Read(dir)
	if err != nil || observed.WorkerPID == 0 {
		t.Fatal("worker was not observed", err)
	}
	// A successful worker clears its journal entry before exiting. The
	// watchdog can still be evaluating the nonzero PID it read earlier.
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error {
		s.WorkerPID = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(nil)
	recovered, err := a.rollbackAbandonedSetup(dir)
	if err != nil || recovered {
		t.Fatalf("live setup was recovered from a stale worker observation: %v %v", recovered, err)
	}
	state, err := setuptransaction.Read(dir)
	if err != nil || state.Status != "active" {
		t.Fatal("live setup status changed", state.Status, err)
	}
	if raw, err := os.ReadFile(consent); err != nil || !bytes.Equal(raw, contents) {
		t.Fatal("successful worker's change was lost", err)
	}
}

type lostSetupReply struct{}

func (lostSetupReply) Write([]byte) (int, error) { return 0, errors.New("desktop connection lost") }
func TestSetupOutcomeReconcilesLostCommitReply(t *testing.T) {
	home := isolateHomeUnbound(t)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := setuptransaction.Path(home, id)
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error { s.Verified = true; return nil }); err != nil {
		t.Fatal(err)
	}
	// No index fetch may escape this test after commit.
	a, _, _ := testApp(nil)
	a.stdout = lostSetupReply{}
	a.stdin = strings.NewReader("")
	if code := a.run([]string{"setup", "commit", "--transaction", id, "--json"}); code == 0 {
		t.Fatal("lost reply was not reported")
	}
	b, out, errb := testApp(nil)
	if code := b.run([]string{"setup", "outcome", "--transaction", id, "--json"}); code != 0 {
		t.Fatal(code, errb)
	}
	if got := requireMachineLines(t, out.String())[0]["status"]; got != "committed" {
		t.Fatal(got)
	}
}
func TestSetupRunFailureRestoresEarlierSelection(t *testing.T) {
	home := isolateHomeUnbound(t)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := setuptransaction.Path(home, id)
	run := func(input string) int {
		a, _, _ := testApp(nil)
		a.stdin = strings.NewReader(input)
		return a.run([]string{"setup", "run", "--transaction", id, "--json"})
	}
	if code := run(`{"args":["analytics","enable"]}`); code != 0 {
		t.Fatal(code)
	}
	if readAnalyticsConsent() != analyticsGranted {
		t.Fatal("first choice was not applied")
	}
	usageanalytics.DecisionResolved()
	if len(usageCounters(t, home)) != 1 {
		t.Fatal("setup grant did not record its counter")
	}
	if code := run(`{"args":["init","--provider","unknown","--standalone"]}`); code == 0 {
		t.Fatal("bad second provider succeeded")
	}
	if readAnalyticsConsent() != analyticsNotAsked {
		t.Fatal("first choice survived failed second provider")
	}
	if _, err := os.Stat(filepath.Join(home, usageanalytics.QueueDir)); !os.IsNotExist(err) {
		t.Fatal("rolled back grant kept its counters")
	}
	s, err := setuptransaction.Read(dir)
	if err != nil || s.Status != "rolled_back" {
		t.Fatal(s.Status, err)
	}
}
func TestSetupCommitRequiresReadiness(t *testing.T) {
	home := isolateHomeUnbound(t)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(nil)
	a.stdin = bytes.NewReader(nil)
	if code := a.run([]string{"setup", "commit", "--transaction", id, "--json"}); code == 0 {
		t.Fatal("unverified setup committed")
	}
}
func TestSetupRunWritesOneNormalResult(t *testing.T) {
	home := isolateHomeUnbound(t)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	a.stdin = strings.NewReader(`{"args":["analytics","disable"]}`)
	if code := a.run([]string{"setup", "run", "--transaction", id, "--json"}); code != 0 {
		t.Fatal(code, errb)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var last map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatal(err)
	}
	if last["event"] != "result" || last["ok"] != true {
		t.Fatal(last)
	}
}
