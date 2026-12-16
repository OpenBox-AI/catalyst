package activation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeTMUtil is Time Machine's exclusion table for one test: tmutil runs
// nowhere, and every call is recorded with the activation record as it stood
// when the call was made.
type fakeTMUtil struct {
	t        *testing.T
	home     string
	excluded map[string]bool
	calls    []string
	// recordAtAdd is the record file's bytes at each addexclusion call.
	recordAtAdd []string
	// ignoreAdd makes addexclusion report success without excluding.
	ignoreAdd bool
	// failRemove makes removeexclusion exit non-zero.
	failRemove bool
}

func newFakeTMUtil(t *testing.T, home string) *fakeTMUtil {
	return &fakeTMUtil{t: t, home: home, excluded: map[string]bool{}}
}

func (f *fakeTMUtil) run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name != "tmutil" || len(args) != 2 {
		f.t.Fatalf("unexpected command: %s %v", name, args)
	}
	verb, path := args[0], args[1]
	f.calls = append(f.calls, verb+" "+path)
	switch verb {
	case "isexcluded":
		state := "[Included]"
		if f.excluded[path] {
			state = "[Excluded]"
		}
		return []byte(state + "    " + path + "\n"), nil
	case "addexclusion":
		raw, _ := os.ReadFile(RecordPath(f.home))
		f.recordAtAdd = append(f.recordAtAdd, string(raw))
		if !f.ignoreAdd {
			f.excluded[path] = true
		}
		return nil, nil
	case "removeexclusion":
		if f.failRemove {
			return nil, errors.New("exit status 1: tmutil refused")
		}
		delete(f.excluded, path)
		return nil, nil
	}
	f.t.Fatalf("unexpected tmutil verb %q", verb)
	return nil, nil
}

func backupFolder(t *testing.T) (home, dir string) {
	t.Helper()
	home = t.TempDir()
	dir = filepath.Join(home, ".openbox", "store")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, dir
}

func TestExcludeFromBackupsRecordsThePriorStateBeforeExcluding(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)

	got, err := ExcludeFromBackups(context.Background(), tm.run, home, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.PriorExcluded {
		t.Errorf("prior = excluded, want included")
	}
	if !tm.excluded[dir] {
		t.Fatalf("the folder was not excluded: calls %v", tm.calls)
	}
	if len(tm.recordAtAdd) != 1 || !strings.Contains(tm.recordAtAdd[0], dir) {
		t.Fatalf("addexclusion ran before the prior state was recorded: record at the call = %q", tm.recordAtAdd)
	}
	entries, err := LoadBackupExclusions(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Path != dir || entries[0].PriorExcluded {
		t.Fatalf("recorded = %+v", entries)
	}
}

func TestExcludeFromBackupsKeepsTheFirstPriorStateOnARerun(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	for range 2 {
		if _, err := ExcludeFromBackups(context.Background(), tm.run, home, dir); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := LoadBackupExclusions(home)
	if len(entries) != 1 || entries[0].PriorExcluded {
		t.Fatalf("a second init overwrote what was there before the first: %+v", entries)
	}
	adds := 0
	for _, c := range tm.calls {
		if strings.HasPrefix(c, "addexclusion") {
			adds++
		}
	}
	if adds != 1 {
		t.Errorf("an already-excluded folder was excluded again: %v", tm.calls)
	}
}

func TestExcludeFromBackupsLeavesAnAlreadyExcludedFolderAlone(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	tm.excluded[dir] = true

	got, err := ExcludeFromBackups(context.Background(), tm.run, home, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.PriorExcluded {
		t.Error("prior = included, want excluded")
	}
	for _, c := range tm.calls {
		if strings.HasPrefix(c, "addexclusion") {
			t.Errorf("excluded a folder the developer had already excluded: %v", tm.calls)
		}
	}
}

func TestExcludeFromBackupsFailsWhenTheReadBackDisagrees(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	tm.ignoreAdd = true
	if _, err := ExcludeFromBackups(context.Background(), tm.run, home, dir); err == nil {
		t.Fatal("a folder tmutil did not exclude was reported excluded")
	}
}

func TestExcludeFromBackupsRefusesAMissingOrRelativeFolder(t *testing.T) {
	home := t.TempDir()
	tm := newFakeTMUtil(t, home)
	for _, p := range []string{"store", filepath.Join(home, "absent")} {
		if _, err := ExcludeFromBackups(context.Background(), tm.run, home, p); err == nil {
			t.Errorf("ExcludeFromBackups(%q) succeeded", p)
		}
	}
	if len(tm.calls) != 0 {
		t.Errorf("tmutil ran for a folder that cannot be excluded: %v", tm.calls)
	}
}

func TestExcludeFromBackupsIsMacOSOnly(t *testing.T) {
	withGOOS(t, "linux")
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	if BackupExclusionSupported() {
		t.Fatal("backup exclusion reported supported on linux")
	}
	if _, err := ExcludeFromBackups(context.Background(), tm.run, home, dir); !errors.Is(err, ErrBackupExclusionUnsupported) {
		t.Fatalf("err = %v, want ErrBackupExclusionUnsupported", err)
	}
	if len(tm.calls) != 0 {
		t.Errorf("tmutil ran on linux: %v", tm.calls)
	}
}

func TestRestoreBackupFolderRemovesOnlyWhatInitAdded(t *testing.T) {
	home, added := backupFolder(t)
	mine := filepath.Join(home, "trace")
	if err := os.MkdirAll(mine, 0o700); err != nil {
		t.Fatal(err)
	}
	tm := newFakeTMUtil(t, home)
	tm.excluded[mine] = true
	for _, p := range []string{added, mine} {
		if _, err := ExcludeFromBackups(context.Background(), tm.run, home, p); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := LoadBackupExclusions(home)
	if err != nil || len(entries) != 2 {
		t.Fatalf("recorded = %+v, %v", entries, err)
	}
	// The record file is gone by the time uninstall restores; the entries
	// it read beforehand are enough.
	if err := os.Remove(RecordPath(home)); err != nil {
		t.Fatal(err)
	}

	out, err := RestoreBackupFolder(context.Background(), tm.run, entries[0])
	if err != nil || out != BackupExclusionRemoved {
		t.Fatalf("restore of the folder init excluded = %q, %v", out, err)
	}
	if tm.excluded[added] {
		t.Error("the exclusion init added survived the restore")
	}
	out, err = RestoreBackupFolder(context.Background(), tm.run, entries[1])
	if err != nil || out != BackupLeftExcluded {
		t.Fatalf("restore of the developer's own exclusion = %q, %v", out, err)
	}
	if !tm.excluded[mine] {
		t.Error("a folder the developer had excluded is no longer excluded")
	}
	// A folder something else already put back is nothing to undo.
	out, err = RestoreBackupFolder(context.Background(), tm.run, entries[0])
	if err != nil || out != BackupAlreadyIncluded {
		t.Fatalf("restore of an already-included folder = %q, %v", out, err)
	}
}

func TestRestoreBackupFolderRunsNothingForAFolderThatIsGone(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	entry, err := ExcludeFromBackups(context.Background(), tm.run, home, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	tm.calls = nil
	out, err := RestoreBackupFolder(context.Background(), tm.run, entry)
	if err != nil || out != BackupFolderGone {
		t.Fatalf("restore = %q, %v", out, err)
	}
	if len(tm.calls) != 0 {
		t.Errorf("tmutil ran for a folder that no longer exists: %v", tm.calls)
	}
}

func TestRestoreBackupFolderFailsWhenRemovalFails(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	entry, err := ExcludeFromBackups(context.Background(), tm.run, home, dir)
	if err != nil {
		t.Fatal(err)
	}
	tm.failRemove = true
	if _, err := RestoreBackupFolder(context.Background(), tm.run, entry); err == nil {
		t.Fatal("a failed removeexclusion was reported restored")
	}
}

func TestSaveBackupExclusionsWritesBackWhatIsOwed(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	entry, err := ExcludeFromBackups(context.Background(), tm.run, home, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(RecordPath(home)); err != nil {
		t.Fatal(err)
	}
	if err := SaveBackupExclusions(home, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(RecordPath(home)); !os.IsNotExist(err) {
		t.Fatalf("a record was written to say nothing is owed: %v", err)
	}
	if err := SaveBackupExclusions(home, []BackupExclusion{entry}); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadBackupExclusions(home); len(got) != 1 || got[0] != entry {
		t.Fatalf("owed = %+v, want %+v", got, entry)
	}
	if err := SaveBackupExclusions(home, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadBackupExclusions(home); len(got) != 0 {
		t.Fatalf("restored entries are still recorded: %+v", got)
	}
}

func TestBackupExclusionsSurviveOtherRecordWriters(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	if _, err := ExcludeFromBackups(context.Background(), tm.run, home, dir); err != nil {
		t.Fatal(err)
	}
	activate(t, home, LaneGateway, map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:8788"})
	if _, err := Deactivate(home, settingsPath(home), LaneGateway, false); err != nil {
		t.Fatal(err)
	}
	if err := ClearSystemEntry(home); err != nil {
		t.Fatal(err)
	}
	if entries, _ := LoadBackupExclusions(home); len(entries) != 1 {
		t.Fatalf("a lane write dropped the backup exclusions: %+v", entries)
	}
}

func TestBackupExcludedParsesTMUtil(t *testing.T) {
	for out, want := range map[string]bool{
		"[Excluded]    /x\n": true,
		"[Included]    /x\n": false,
	} {
		run := func(context.Context, string, ...string) ([]byte, error) { return []byte(out), nil }
		got, err := BackupExcluded(context.Background(), run, "/x")
		if err != nil || got != want {
			t.Errorf("%q: got %v, %v; want %v", out, got, err, want)
		}
	}
	run := func(context.Context, string, ...string) ([]byte, error) { return []byte("something else"), nil }
	if _, err := BackupExcluded(context.Background(), run, "/x"); err == nil {
		t.Error("unrecognized tmutil output was read as an answer")
	}
}

func TestRemoveRecordIfEmpty(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	if _, err := ExcludeFromBackups(context.Background(), tm.run, home, dir); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveRecordIfEmpty(home); err != nil || removed {
		t.Fatalf("a record holding an exclusion was removed: %v, %v", removed, err)
	}
	if err := SaveBackupExclusions(home, nil); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveRecordIfEmpty(home)
	if err != nil || !removed {
		t.Fatalf("an empty record was kept: %v, %v", removed, err)
	}
	if _, err := os.Stat(RecordPath(home)); !os.IsNotExist(err) {
		t.Fatalf("record still on disk: %v", err)
	}
	if removed, err := RemoveRecordIfEmpty(home); err != nil || removed {
		t.Fatalf("a missing record: %v, %v", removed, err)
	}
}

func TestBackupExclusionRecordShape(t *testing.T) {
	home, dir := backupFolder(t)
	tm := newFakeTMUtil(t, home)
	tm.excluded[dir] = true
	if _, err := ExcludeFromBackups(context.Background(), tm.run, home, dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(RecordPath(home))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Backup []map[string]any `json:"backup_exclusions"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Backup) != 1 || doc.Backup[0]["path"] != dir || doc.Backup[0]["prior_excluded"] != true {
		t.Fatalf("record = %s", raw)
	}
}
