package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func uninstallFinopsFixture(t *testing.T) (string, *finops.Store, finops.Observation) {
	t.Helper()
	home := isolateHomeUnbound(t)
	ledger, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })
	status, err := ledger.Status()
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	status, err = ledger.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &yes})
	if err != nil {
		t.Fatal(err)
	}
	o := finops.Observation{ID: "unit", Epoch: status.Epoch, Provider: "claude-code", Project: "project", SessionID: "session", SourceID: "source", CanonicalID: "unit", Lane: "hook", Granularity: "call", Model: "unknown", Purpose: "coding", SourceTime: time.Now(), Raw: finops.Tokens{Input: finops.Ptr(8), Output: finops.Ptr(2)}, CacheSemantics: "separate", Evidence: "metadata_only"}
	if err := ledger.Record(o); err != nil {
		t.Fatal(err)
	}
	title, typ := "Private receipt title canary", "feature"
	mutation, err := ledger.Mutate(finops.Mutation{OperationID: "create", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: &title, Type: &typ, ObservationIDs: []string{o.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Enqueue(finops.Job{ID: "job", Epoch: status.Epoch, InputRevision: 1, CorrectionRevision: mutation.Revision, Provider: "claude-code", SessionID: "session", Project: "project", TurnID: "turn", Context: "Private inference context canary", EvidencePolicy: "capture_permitted_nonprivate"}); err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, filepath.Join(home, "finops", "backup.json.gz"), "private backup canary")
	return home, ledger, o
}

// The FinOps step on its own, for a home that is kept as a whole (one the
// recursive delete may not touch): history is cleared and the content-free
// fence stays, so a late write from an old epoch is rejected.
func TestUninstallFinopsClearsHistoryAndRetainsFenceInAKeptHome(t *testing.T) {
	home, ledger, old := uninstallFinopsFixture(t)
	transcript := filepath.Join(t.TempDir(), "native-transcript.jsonl")
	doctorWrite(t, transcript, "provider-owned source")
	a, stdout, _ := testApp(nil)
	st := &uninstallState{}
	inv := uninstallInventory{home: os.Getenv("HOME"), openboxHome: home, finopsDir: filepath.Join(home, "finops")}
	a.printStandaloneInventory(inv)
	a.removeStandalone(st, inv)
	if st.finopsRelease != nil {
		st.finopsRelease()
	}
	if st.failed {
		t.Fatal("the FinOps step failed")
	}
	out := stdout.String()
	for _, text := range []string{"FinOps measurements, labels, corrections, jobs and backups", "content-free epoch fence", "nothing records usage once the hooks are removed"} {
		if !strings.Contains(out, text) {
			t.Errorf("missing report %q: %s", text, out)
		}
	}
	status, err := ledger.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.Epoch == old.Epoch || status.Observations != 0 || status.PendingJobs != 0 {
		t.Fatalf("history not reset: %+v", status)
	}
	items, err := ledger.Items(finops.Query{})
	if err != nil || len(items.Items) != 0 {
		t.Fatalf("retained items: %+v %v", items, err)
	}
	if _, err := os.Stat(filepath.Join(home, "finops", "backup.json.gz")); !os.IsNotExist(err) {
		t.Fatal("backup survived")
	}
	if _, err := os.Stat(filepath.Join(home, "finops", "epoch.json")); err != nil {
		t.Fatal("epoch fence missing")
	}
	if raw, err := os.ReadFile(transcript); err != nil || string(raw) != "provider-owned source" {
		t.Fatal("native transcript changed")
	}
	if err := ledger.Record(old); !errors.Is(err, finops.ErrEpoch) {
		t.Fatalf("late result accepted: %v", err)
	}
	yes := true
	if _, err := ledger.Configure(finops.SettingsRequest{OperationID: "reenable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &yes}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Record(old); !errors.Is(err, finops.ErrEpoch) {
		t.Fatalf("old history resurrected after enable: %v", err)
	}
}

func TestUninstallFinopsRemovesHistoryWithTheHome(t *testing.T) {
	for _, args := range [][]string{nil, {"--purge-home"}} {
		t.Run(strings.Join(append([]string{"uninstall"}, args...), " "), func(t *testing.T) {
			home, _, _ := uninstallFinopsFixture(t)
			out := uninstallStandaloneRun(t, args...)
			if _, err := os.Lstat(filepath.Join(home, "finops")); !os.IsNotExist(err) {
				t.Fatalf("uninstall %v left FinOps: %v", args, err)
			}
			if !strings.Contains(out, "FinOps measurements, labels, corrections, jobs and backups") {
				t.Fatal("uninstall omitted the FinOps report")
			}
		})
	}
}

// --keep-data keeps FinOps history in the store, which is all it keeps: the
// ledger folder goes with the home, and a reinstalled ledger adopts the store.
func TestUninstallFinopsKeepDataKeepsHistoryInTheStore(t *testing.T) {
	home, _, old := uninstallFinopsFixture(t)
	out := uninstallStandaloneRun(t, "--keep-data")
	if _, err := os.Lstat(filepath.Join(home, "finops")); !os.IsNotExist(err) {
		t.Fatalf("uninstall --keep-data left the ledger folder: %v", err)
	}
	if !strings.Contains(out, "FinOps history, settings and project labels in") {
		t.Fatalf("uninstall --keep-data did not report the kept FinOps history:\n%s", out)
	}
	again, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err = again.Ensure(); err != nil {
		t.Fatal(err)
	}
	status, err := again.Status()
	if err != nil || status.Epoch != old.Epoch || status.Observations != 1 {
		t.Fatalf("FinOps after reinstall: %+v %v", status, err)
	}
}

func TestUninstallFinopsActiveWorkerBlocksPurge(t *testing.T) {
	home, ledger, _ := uninstallFinopsFixture(t)
	release, acquired, err := ledger.TryWorkerLease("dispatcher")
	if err != nil || !acquired {
		t.Fatal("fixture worker lease failed")
	}
	defer release()
	a, out, errb := testApp(nil)
	if code := uninstallAtTerminal(a); code != exitError {
		t.Fatalf("active worker did not block purge: %d %s %s", code, out, errb)
	}
	if !strings.Contains(errb.String(), "FinOps worker is still active") || !strings.Contains(out.String(), "deleting the OpenBox home waits until every uninstall step succeeds") {
		t.Fatalf("missing actionable report: %s %s", out, errb)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatal("active worker home deleted")
	}
	status, err := ledger.Status()
	if err != nil || status.Observations != 1 {
		t.Fatalf("active worker history unexpectedly changed: %+v %v", status, err)
	}
}

func TestUninstallFinopsLeaseSpansFinalPurge(t *testing.T) {
	home, ledger, _ := uninstallFinopsFixture(t)
	a, _, _ := testApp(nil)
	st := &uninstallState{}
	inv := uninstallInventory{home: os.Getenv("HOME"), openboxHome: home, finopsDir: filepath.Join(home, "finops"), wipeHome: true}
	a.removeStandalone(st, inv)
	if st.finopsRelease == nil || st.failed {
		t.Fatal("uninstall did not hold dispatcher lease")
	}
	defer st.finopsRelease()
	if release, ok, err := ledger.TryWorkerLease("dispatcher"); err != nil || ok {
		if ok {
			release()
		}
		t.Fatalf("dispatcher restarted before final purge: %v %v", ok, err)
	}
	a.removeOpenBoxHome(st, inv)
	if st.failed {
		t.Fatal("final purge failed")
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("home remains: %v", err)
	}
}

func TestUninstallFinopsLockFailureIsReportedAndRetryable(t *testing.T) {
	home, ledger, _ := uninstallFinopsFixture(t)
	writer := flock.New(filepath.Join(home, "finops", "writer.lock"))
	if err := writer.Lock(); err != nil {
		t.Fatal(err)
	}
	a, _, errb := testApp(nil)
	st := &uninstallState{}
	inv := uninstallInventory{finopsDir: filepath.Join(home, "finops")}
	a.removeStandalone(st, inv)
	if st.finopsRelease != nil {
		st.finopsRelease()
	}
	_ = writer.Unlock()
	if !st.failed || !slices.Contains(st.undeleted, inv.finopsDir) || !strings.Contains(errb.String(), "history may remain") {
		t.Fatalf("clear failure hidden: %+v %s", st, errb)
	}
	status, err := ledger.Status()
	if err != nil || status.Observations != 1 {
		t.Fatalf("history lost on failed clear: %+v %v", status, err)
	}
	st = &uninstallState{}
	a.removeStandalone(st, inv)
	if st.finopsRelease != nil {
		st.finopsRelease()
	}
	if st.failed {
		t.Fatal("retry failed")
	}
}

func TestUninstallFinopsRejectsSymlinkStore(t *testing.T) {
	home := isolateHomeUnbound(t)
	external := t.TempDir()
	doctorWrite(t, filepath.Join(external, "receipt"), "must remain")
	if err := os.Symlink(external, filepath.Join(home, "finops")); err != nil {
		t.Fatal(err)
	}
	a, _, errb := testApp(nil)
	if code := uninstallAtTerminal(a, "--purge-home"); code != exitError {
		t.Fatalf("unsafe store accepted: %d %s", code, errb)
	}
	if raw, err := os.ReadFile(filepath.Join(external, "receipt")); err != nil || string(raw) != "must remain" {
		t.Fatal("symlink target changed")
	}
}
