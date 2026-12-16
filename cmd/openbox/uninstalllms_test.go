package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
)

// TestUninstall_RemovesLMSAndSessions: on a machine where the helper is the
// only thing installed, uninstall still finds it, boots the job out, removes
// its unit, socket, recorded state and signature cache, and every tool's
// session store.
func TestUninstall_RemovesLMSAndSessions(t *testing.T) {
	isolateHome(t)
	f := newLMSFixture(t, true)
	sock := filepath.Join(t.TempDir(), "lms.sock")
	lmsSocketPathFn = func() (string, error) { return sock, nil }

	unit := f.unitPath()
	if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{unit, sock} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	statePath, _ := legacyModelPath("lms-state.json")
	if err := os.WriteFile(statePath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	cache, _ := legacyModelPath("lms-verified.json")
	traceConfig, _ := lmstrace.ConfigPath()
	if err := os.WriteFile(traceConfig, []byte(`{"enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte(`{"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var sessionDirs []string
	for _, tool := range []string{"claude-code", "codex"} {
		if _, err := constraints.Update(goalScopeOf(t, "sess-1"), func(s *constraints.State) error {
			s.Extracted.Goal.Text = "rework the login page"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		dir, _ := constraints.SessionsDir(tool)
		sessionDirs = append(sessionDirs, dir)
	}

	a, out, errb := testApp(nil)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("uninstall exit = %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	if strings.Contains(out.String(), "nothing to remove") {
		t.Fatalf("an LMS-only machine was reported clean:\n%s", out.String())
	}
	for _, p := range append([]string{unit, sock, statePath, cache, traceConfig}, sessionDirs...) {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived uninstall (stat %v)", p, err)
		}
	}
	if f.called("launchctl bootout gui/501/ai.openbox.lms") == 0 {
		t.Errorf("the helper job was not booted out: %v", f.calls)
	}
}

func TestUninstallLMSStopFailureKeepsItsUnitAndFails(t *testing.T) {
	isolateHome(t)
	f := newLMSFixture(t, true)
	sock := filepath.Join(t.TempDir(), "lms.sock")
	lmsSocketPathFn = func() (string, error) { return sock, nil }
	unit := f.unitPath()
	for _, path := range []string{unit, sock} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run = func(string, ...string) error { return errors.New("supervisor refused to stop LMS") }

	a, out, _ := testApp(nil)
	st := &uninstallState{}
	a.removeLMS(st, f.home)

	if !st.failed {
		t.Fatal("LMS removal reported success after its supervisor stop failed")
	}
	if !fileExists(unit) {
		t.Fatalf("LMS unit was deleted after the supervisor failed to stop it:\n%s", out.String())
	}
	if !fileExists(sock) {
		t.Fatal("LMS socket was deleted while the helper may still be running")
	}
}

func TestNarrowMigrationVerifiesReplacementAndPreservesStateTwice(t *testing.T) {
	isolateHome(t)
	f := newLMSFixture(t, true)
	a, _, _ := testApp(nil)
	prior := verifyHelper
	t.Cleanup(func() { verifyHelper = prior })
	verifyHelper = func(context.Context, string) error { return errors.New("mismatched signature") }
	obsolete := []string{f.unitPath(), filepath.Join(f.binDir, "openbox-lms")}
	for _, name := range []string{"lms.sock", "lms-state.json", "lms-verified.json", "lms-availability.json"} {
		p, _ := legacyModelPath(name)
		obsolete = append(obsolete, p)
	}
	sentinel := map[string]string{"sessions/s.json": "saved goal, mode, ack and exceptions", "rules.lock": "compiled rule", "inference.json": "saved model", "developer.json": "enforcement mode", "rule-grants.json": "matching grant"}
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range obsolete {
		write(path, "old")
	}
	for name, data := range sentinel {
		p, _ := legacyModelPath(name)
		write(p, data)
	}
	if a.runLMSMigrate(nil) == exitOK {
		t.Fatal("unverified upgrade accepted")
	}
	for _, path := range obsolete {
		if !fileExists(path) {
			t.Fatalf("deleted before verification: %s", path)
		}
	}
	binDir, _ := filepath.EvalSymlinks(f.binDir)
	verifyHelper = func(_ context.Context, path string) error {
		if path != filepath.Join(binDir, confirm.Binary) {
			return errors.New("wrong binary")
		}
		return nil
	}
	for range 2 {
		a, out, _ := testApp(nil)
		if code := a.run([]string{"lms", "migrate", "--json"}); code != exitOK {
			t.Fatalf("migration exit %d", code)
		}
		docs := requireMachineLines(t, out.String())
		if last := docs[len(docs)-1]; last["event"] != "result" || last["ok"] != true {
			t.Fatalf("migration outcome = %v", last)
		}
	}
	for _, path := range obsolete {
		if fileExists(path) {
			t.Errorf("legacy artifact remains: %s", path)
		}
	}
	for name, data := range sentinel {
		p, _ := legacyModelPath(name)
		got, err := os.ReadFile(p)
		if err != nil || string(got) != data {
			t.Errorf("changed %s (%v)", name, err)
		}
	}
}
