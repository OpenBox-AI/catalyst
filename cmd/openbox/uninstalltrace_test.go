package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// installedTrace points the trace at a fresh directory holding one day's
// file, as an installed machine has.
func installedTrace(t *testing.T) string {
	t.Helper()
	traceDir := filepath.Join(t.TempDir(), "trace")
	restore := trace.SetDefault(&trace.Writer{Dir: traceDir})
	t.Cleanup(restore)
	writeFile(t, filepath.Join(traceDir, "trace-2026-09-27.jsonl"), `{"stage":"log"}`+"\n")
	return traceDir
}

func TestDesktopVersionProbeLeavesPurgedTraceAbsent(t *testing.T) {
	bin := buildHookIntegrationCLI(t, "openbox.exe")
	traceDir := filepath.Join(t.TempDir(), "trace")
	t.Setenv(trace.EnvDir, traceDir)
	cmd := exec.Command(bin, "version", "--json")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var doc versionInfo
	if err := json.Unmarshal(out, &doc); err != nil || doc.Version == "" {
		t.Fatalf("version probe returned %q, err=%v", out, err)
	}
	if _, err := os.Stat(traceDir); !os.IsNotExist(err) {
		t.Fatalf("version probe recreated the trace: stat err=%v", err)
	}
}

// TestUninstallRemovesTheTraceLast: the local trace is the developer's
// history and goes with everything else, after every step that records
// itself, so nothing uninstall still does writes it back.
func TestUninstallRemovesTheTraceLast(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	traceDir := installedTrace(t)

	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("runUninstall = %d:\n%s", code, out)
	}
	if _, err := os.Stat(traceDir); !os.IsNotExist(err) {
		t.Fatalf("the trace survived uninstall: err=%v", err)
	}
	if !strings.Contains(out.String(), traceDir+" (the local trace, deleted last") ||
		!strings.Contains(out.String(), traceDir+" (the local trace)") {
		t.Errorf("uninstall did not list and report the trace:\n%s", out)
	}
	trace.Emit(trace.Record{Stage: trace.StageLog, Outcome: "after"})
	if _, err := os.Stat(traceDir); !os.IsNotExist(err) {
		t.Fatalf("a record after uninstall wrote the trace back: err=%v", err)
	}
}

// TestUninstallKeepTraceKeepsTheStoreNotTheTrace: --keep-trace is an alias of
// --keep-data, which keeps the local store, where the history now lives, and
// nothing else. The trace journals go with the rest.
func TestUninstallKeepTraceKeepsTheStoreNotTheTrace(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	openboxHome := filepath.Join(m.home, ".openbox")
	t.Setenv(devconfig.EnvHome, openboxHome)
	traceDir := installedTrace(t)
	realStore(t, openboxHome)

	a, out := m.app(t)
	if code := uninstallAtTerminal(a, "--keep-trace"); code != exitOK {
		t.Fatalf("runUninstall(--keep-trace) = %d:\n%s", code, out)
	}
	if _, err := os.Stat(traceDir); !os.IsNotExist(err) {
		t.Fatalf("--keep-trace kept the trace journals: err=%v", err)
	}
	if !fileExists(devconfig.StorePath(openboxHome)) {
		t.Fatalf("--keep-trace lost the store:\n%s", out)
	}
	if !strings.Contains(out.String(), devconfig.StoreDir(openboxHome)+" (the local store; --keep-data)") {
		t.Errorf("--keep-trace did not name the kept store:\n%s", out)
	}
}

// TestUninstallDeclinedKeepsTheTrace: answering no removes nothing, the
// trace included.
func TestUninstallDeclinedKeepsTheTrace(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	traceDir := installedTrace(t)

	a, out := m.app(t)
	a.newPrompt = developerTerminal("n")
	_ = a.runUninstall(nil)
	if _, err := os.Stat(traceDir); err != nil {
		t.Fatalf("a declined uninstall removed the trace: %v\n%s", err, out)
	}
}

// TestUninstallDeletesOnlyTraceFiles: a trace directory the developer
// pointed at a folder of their own (OPENBOX_TRACE_DIR=~/logs) loses only
// OpenBox's trace files, and stays while it holds anything else.
func TestUninstallDeletesOnlyTraceFiles(t *testing.T) {
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	traceDir := installedTrace(t)
	mine := []string{"app.log", "notes/today.md", "trace-notes.txt", "lms/README"}
	for _, f := range mine {
		writeFile(t, filepath.Join(traceDir, f), "the developer's own\n")
	}
	ours := []string{"trace-2026-09-26.jsonl.gz", "trace-2026-09-25.jsonl.gz.tmp", ".rotate.lock",
		"lms/trace-00000001794335533498-004242.jsonl", "lms/.write.lock"}
	for _, f := range ours {
		writeFile(t, filepath.Join(traceDir, f), "x\n")
	}

	a, out := m.app(t)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("runUninstall = %d:\n%s", code, out)
	}
	for _, f := range mine {
		if _, err := os.Stat(filepath.Join(traceDir, f)); err != nil {
			t.Errorf("uninstall deleted the developer's %s: %v", f, err)
		}
	}
	for _, f := range append(ours, "trace-2026-09-27.jsonl") {
		if _, err := os.Stat(filepath.Join(traceDir, f)); !os.IsNotExist(err) {
			t.Errorf("uninstall left OpenBox's %s: %v", f, err)
		}
	}
	if !strings.Contains(out.String(), "the trace files in "+traceDir) {
		t.Errorf("uninstall did not say it kept the directory:\n%s", out)
	}
}

func TestPurgeTraceDirRemovesAnEmptiedDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trace")
	writeFile(t, filepath.Join(dir, "trace-2026-09-27.jsonl"), "x\n")
	writeFile(t, filepath.Join(dir, "lms", "trace-1-2.jsonl"), "x\n")
	if removed, err := purgeTraceDir(dir); err != nil || !removed {
		t.Fatalf("purge = %v, %v", removed, err)
	}
	if removed, err := purgeTraceDir(dir); err != nil || !removed {
		t.Fatalf("purge of a missing directory = %v, %v", removed, err)
	}
}
