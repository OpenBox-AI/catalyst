package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// init refuses the real tmutil and the real process table for every test in
// this package, the way TestMain refuses the real supervisor: `init` runs the
// backup-exclusion step and `uninstall` checks whether the OpenBox app is
// open, and neither may reach this machine from a test. A test that is about
// either opts in with withTMUtil or by setting desktopAppRunningFn.
func init() {
	backupExclusionSupportedFn = func() bool { return false }
	backupRunner = func(_ context.Context, name string, args ...string) ([]byte, error) {
		panic("reached the real tmutil from a test: use withTMUtil (ran " + name + " " + strings.Join(args, " ") + ")")
	}
	desktopAppRunningFn = func(context.Context) (running, known bool) { return false, true }
}

// tmutilFake is Time Machine's exclusion table for one test.
type tmutilFake struct {
	mu       sync.Mutex
	excluded map[string]bool
	calls    []string
}

func (f *tmutilFake) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name != "tmutil" || len(args) != 2 {
		panic("unexpected command from the backup-exclusion step: " + name + " " + strings.Join(args, " "))
	}
	verb, path := args[0], args[1]
	f.calls = append(f.calls, verb+" "+path)
	switch verb {
	case "isexcluded":
		if f.excluded[path] {
			return []byte("[Excluded]    " + path + "\n"), nil
		}
		return []byte("[Included]    " + path + "\n"), nil
	case "addexclusion":
		f.excluded[path] = true
	case "removeexclusion":
		delete(f.excluded, path)
	default:
		panic("unexpected tmutil verb " + verb)
	}
	return nil, nil
}

func (f *tmutilFake) isExcluded(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.excluded[path]
}

func (f *tmutilFake) called(verb, path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == verb+" "+path {
			return true
		}
	}
	return false
}

// withTMUtil makes this a macOS host whose Time Machine is the returned fake.
func withTMUtil(t *testing.T) *tmutilFake {
	t.Helper()
	prevSupported, prevRunner := backupExclusionSupportedFn, backupRunner
	t.Cleanup(func() { backupExclusionSupportedFn, backupRunner = prevSupported, prevRunner })
	f := &tmutilFake{excluded: map[string]bool{}}
	backupExclusionSupportedFn = func() bool { return true }
	backupRunner = f.run
	return f
}

// withTraceDir points the trace at a fresh directory for one test.
func withTraceDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "trace")
	restore := trace.SetDefault(&trace.Writer{Dir: dir})
	t.Cleanup(restore)
	return dir
}

func backupApp(t *testing.T, env map[string]string) (*app, *strings.Builder) {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	env["HOME"] = os.Getenv("HOME")
	a, _, _ := testApp(env)
	var out strings.Builder
	a.stdout, a.stderr = &out, &out
	return a, &out
}

func TestInitExcludesTheStoreAndTheTraceFromBackups(t *testing.T) {
	requireTimeMachine(t)
	home := isolateHomeUnbound(t)
	traceDir := withTraceDir(t)
	tm := withTMUtil(t)
	a, out := backupApp(t, nil)

	a.excludeFromBackups()

	store := devconfig.StoreDir(home)
	for _, dir := range []string{store, traceDir} {
		if !tm.isExcluded(dir) {
			t.Errorf("%s is not excluded from Time Machine:\n%s", dir, out)
		}
		if !strings.Contains(out.String(), dir+": excluded from Time Machine") {
			t.Errorf("init did not report %s:\n%s", dir, out)
		}
	}
	if info, err := os.Stat(store); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the store folder was not created owner-only: %v, %v", info, err)
	}
	entries, err := activation.LoadBackupExclusions(os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].PriorExcluded || entries[1].PriorExcluded {
		t.Fatalf("activation.json holds %+v, want both folders recorded as previously included", entries)
	}
}

func TestInitRecordsAFolderTheDeveloperHadExcluded(t *testing.T) {
	requireTimeMachine(t)
	home := isolateHomeUnbound(t)
	withTraceDir(t)
	tm := withTMUtil(t)
	store := devconfig.StoreDir(home)
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	tm.excluded[store] = true
	a, out := backupApp(t, nil)

	a.excludeFromBackups()

	if tm.called("addexclusion", store) {
		t.Errorf("excluded a folder that already was: %v", tm.calls)
	}
	entries, _ := activation.LoadBackupExclusions(os.Getenv("HOME"))
	found := false
	for _, e := range entries {
		if e.Path == store {
			found = e.PriorExcluded
		}
	}
	if !found {
		t.Fatalf("the developer's own exclusion was not recorded: %+v", entries)
	}
	if !strings.Contains(out.String(), "it already was") {
		t.Errorf("init did not say the folder was already excluded:\n%s", out)
	}
}

func TestInitLeavesATraceFolderTheDeveloperChoseAlone(t *testing.T) {
	isolateHomeUnbound(t)
	traceDir := withTraceDir(t)
	tm := withTMUtil(t)
	a, out := backupApp(t, map[string]string{trace.EnvDir: traceDir})

	a.excludeFromBackups()

	if tm.called("addexclusion", traceDir) || tm.called("isexcluded", traceDir) {
		t.Errorf("init excluded a folder %s chose: %v", trace.EnvDir, tm.calls)
	}
	if !strings.Contains(out.String(), trace.EnvDir) {
		t.Errorf("init did not say why the trace folder was left alone:\n%s", out)
	}
}

// Linux and Windows: no exclusion, no record, nothing run.
func TestInitExcludesNothingOffMacOS(t *testing.T) {
	isolateHomeUnbound(t)
	withTraceDir(t)
	a, out := backupApp(t, nil)

	a.excludeFromBackups() // the package default refuses tmutil, so reaching it panics

	if _, err := os.Stat(activation.RecordPath(os.Getenv("HOME"))); !os.IsNotExist(err) {
		t.Errorf("an activation record was written off macOS: %v", err)
	}
	if strings.Contains(out.String(), "Time Machine") {
		t.Errorf("init talked about Time Machine off macOS:\n%s", out)
	}
}

// The step is part of `openbox init` itself, in standalone mode as in cloud.
func TestStandaloneInitExcludesTheStoreFromBackups(t *testing.T) {
	requireTimeMachine(t)
	tm := withTMUtil(t)
	home, _ := runStandaloneInit(t, "claude-code")
	if store := devconfig.StoreDir(home); !tm.isExcluded(store) {
		t.Fatalf("init did not exclude %s from Time Machine; calls %v", store, tm.calls)
	}
}

func requireTimeMachine(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("Time Machine exclusions are a macOS integration")
	}
}
