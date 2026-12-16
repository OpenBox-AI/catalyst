package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// realStore creates an empty local store, as the first ingest does.
func realStore(t *testing.T, openboxHome string) {
	t.Helper()
	if err := os.MkdirAll(openboxHome, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := readindex.Open(openboxHome)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

func keepDataFinding(rule string, at time.Time) todaySeedFinding {
	return todaySeedFinding{ref: "sess-1", rule: rule, category: "excessive-autonomy", severity: "high", outcome: "blocked", tool: "Bash", at: at}
}

func keepDataObservation(epoch uint64, id string, at time.Time) finops.Observation {
	return finops.Observation{ID: id, Epoch: epoch, Provider: "claude-code", Project: "project", Checkout: "/work/alpha-checkout", SessionID: "session", SourceID: "source", CanonicalID: id, Lane: "hook", Granularity: "call", Model: "unknown", Purpose: "coding", SourceTime: at, Raw: finops.Tokens{Input: finops.Ptr(8), Output: finops.Ptr(2)}, CacheSemantics: "separate", Evidence: "metadata_only"}
}

// `uninstall --keep-data` keeps a store a reinstall can read: the history the
// store already held, what the journals still held (ingested and folded
// before they are deleted), and FinOps settings and project labels, which
// the reinstalled ledger adopts instead of starting over.
func TestUninstallKeepDataKeepsAReadableStore(t *testing.T) {
	w := newWipeMachine(t)
	home := w.openboxHome
	now := time.Now()

	todaySeed(t, home, keepDataFinding("dangerous_commands/curl-pipe-shell", now.Add(-3*time.Minute)))
	db, ready, _, err := readindex.OpenForRead(home, indexSources(home), now, readindex.ForceIngest)
	if err != nil || !ready {
		t.Fatalf("fixture ingest: ready=%v %v", ready, err)
	}
	_ = db.Close()

	ledger, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	status, err := ledger.Status()
	if err != nil {
		t.Fatal(err)
	}
	yes, zone := true, "Asia/Saigon"
	status, err = ledger.Configure(finops.SettingsRequest{OperationID: "setup", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &yes, Timezone: &zone})
	if err != nil {
		t.Fatal(err)
	}
	if err = ledger.Record(keepDataObservation(status.Epoch, "folded", now.Add(-2*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if err = ledger.Compact(now); err != nil {
		t.Fatal(err)
	}

	// Written after the store last caught up: only the journals hold these.
	todaySeed(t, home, keepDataFinding("dangerous_commands/rm-rf-root", now.Add(-time.Minute)))
	if err = ledger.Record(keepDataObservation(status.Epoch, "journal-only", now.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	_ = ledger.Close()

	code, out := w.uninstall(t, "--keep-data")
	if code != exitOK {
		t.Fatalf("uninstall --keep-data = %d:\n%s", code, out)
	}
	for _, rel := range uninstallRemaining(t, home) {
		if !strings.HasPrefix(rel, devconfig.StoreDirName+string(filepath.Separator)) {
			t.Errorf("--keep-data kept %s, which is not in the store", rel)
		}
	}

	kept, err := readindex.Open(home)
	if err != nil {
		t.Fatalf("the kept store does not open: %v", err)
	}
	rows, err := kept.FindingsSince(time.Time{})
	_ = kept.Close()
	if err != nil || len(rows) != 2 {
		t.Fatalf("kept findings = %d (%v), want both the ingested and the journal-only one", len(rows), err)
	}

	again, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err = again.Ensure(); err != nil {
		t.Fatal(err)
	}
	got, err := again.Status()
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != status.Epoch || got.Observations != 2 || got.Settings.Timezone != zone {
		t.Fatalf("FinOps after reinstall: %+v", got)
	}
	sum, err := again.Summary(finops.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Projects["project"] != "alpha-checkout" {
		t.Fatalf("project labels after reinstall: %v", sum.Projects)
	}
}

// If the store cannot be brought up to date, `--keep-data` would lose what
// only the journals hold, so the uninstall stops before deleting any of it.
func TestUninstallKeepDataStopsWhenTheStoreCannotCatchUp(t *testing.T) {
	w := newWipeMachine(t)
	home := w.openboxHome
	todaySeed(t, home, keepDataFinding("dangerous_commands/curl-pipe-shell", time.Now().Add(-time.Minute)))
	writeFile(t, devconfig.StorePath(home), "not a database")

	code, out := w.uninstall(t, "--keep-data")
	if code == exitOK {
		t.Fatalf("uninstall --keep-data with an unreadable store succeeded:\n%s", out)
	}
	if !strings.Contains(out, "nothing else was deleted") || !strings.Contains(out, "--keep-data") {
		t.Errorf("the refusal does not say why or what was left:\n%s", out)
	}
	if raw, err := os.ReadFile(devconfig.StorePath(home)); err != nil || string(raw) != "not a database" {
		t.Errorf("the store changed: %q %v", raw, err)
	}
	for what, path := range map[string]string{"the trace": w.traceDir, "the findings journal": store.FindingsDir(store.Dir(home))} {
		if !dirExists(path) {
			t.Errorf("%s was deleted although the uninstall stopped", what)
		}
	}
	for _, dir := range w.appData {
		if !dirExists(dir) {
			t.Errorf("the app's data %s was deleted although the uninstall stopped", dir)
		}
	}
}
