package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func providerFixture(t *testing.T, statuses ...lms.ProviderStatus) {
	t.Helper()
	prev := modelProviders
	t.Cleanup(func() { modelProviders = prev })
	modelProviders = func() []lms.ProviderStatus { return statuses }
}
func modelState(provider, state, reason string) lms.ProviderStatus {
	return lms.ProviderStatus{Selection: lms.BuiltinPair(provider), State: state, Reason: reason}
}

type lmsFixture struct {
	home, binDir string
	calls        []string
}

func newLMSFixture(t *testing.T, withHelper bool) *lmsFixture {
	t.Helper()
	f := &lmsFixture{home: os.Getenv("HOME"), binDir: t.TempDir()}
	prevExe, prevSock, prevUID, prevRun, prevOS := executableFn, lmsSocketPathFn, currentUID, run, lmsGOOS
	t.Cleanup(func() {
		executableFn, lmsSocketPathFn, currentUID, run, lmsGOOS = prevExe, prevSock, prevUID, prevRun, prevOS
	})
	exe := filepath.Join(f.binDir, "openbox")
	if err := os.WriteFile(exe, nil, 0755); err != nil {
		t.Fatal(err)
	}
	if withHelper {
		if err := os.WriteFile(filepath.Join(f.binDir, laneservice.LMSBinary), nil, 0755); err != nil {
			t.Fatal(err)
		}
	}
	executableFn = func() (string, error) { return exe, nil }
	currentUID = func() string { return "501" }
	lmsGOOS = "darwin"
	run = func(name string, args ...string) error {
		f.calls = append(f.calls, name+" "+strings.Join(args, " "))
		return nil
	}
	return f
}
func (f *lmsFixture) unitPath() string {
	return laneservice.LegacyLMS().LaunchdPath(f.home)
}
func (f *lmsFixture) called(prefix string) int {
	count := 0
	for _, s := range f.calls {
		if strings.HasPrefix(s, prefix) {
			count++
		}
	}
	return count
}
func TestSetupReportsEachProvider(t *testing.T) {
	isolateHome(t)
	providerFixture(t, modelState(lms.Claude, lms.StateAvailable, ""), modelState(lms.Codex, lms.CodeModelNotReady, "run codex login"))
	a, out, _ := testApp(nil)
	a.setupLMS(os.Getenv("HOME"))
	for _, want := range []string{"claude-sonnet-5-5 (low)", "gpt-6-luna", "run codex login"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}
