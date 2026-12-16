package setuptransaction

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRecoverWindowsScannerPlaceholder(t *testing.T) {
	home, dir := attempt(t)
	path := filepath.Join(home, "dev.json")
	write(t, path, "before")
	change(t, dir, path, "after")
	engine := filepath.Join(home, ".local", "bin", "openbox.exe")
	change(t, dir, engine, "installed")
	s, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	scanner := Service{Label: "ai.openbox.scanner", Unit: "openbox-scanner.service"}
	put := func(svc Service) {
		t.Helper()
		s.Services = []Service{svc}
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "journal.json"), string(raw))
	}
	for _, bad := range []Service{
		{Label: scanner.Label, Unit: scanner.Unit, Running: true},
		{Label: "ai.openbox.telemetry", Unit: scanner.Unit},
		{Label: scanner.Label, Unit: "unknown"},
		{Label: scanner.Label + ".unknown", Unit: scanner.Unit},
		{Label: scanner.Label, Unit: scanner.Unit, Path: "relative"},
		{Label: scanner.Label, Unit: scanner.Unit, Registered: new(bool)},
	} {
		put(bad)
		if _, err := readForOS(dir, "windows"); err == nil {
			t.Fatalf("accepted invalid service %+v", bad)
		}
	}
	for _, label := range []string{scanner.Label, scanner.Label + ".0123abcd"} {
		scanner.Label = label
		put(scanner)
		if _, err := readForOS(dir, "linux"); err == nil {
			t.Fatal("accepted placeholder outside Windows")
		}
		fixed, err := readForOS(dir, "windows")
		if err != nil || len(fixed.Services) != 0 || len(fixed.Entries) != 2 || !fixed.Entries[1].Dependency {
			t.Fatalf("repair: %+v %v", fixed, err)
		}
		// On Windows Rollback itself reads the original on-disk fixture. Other
		// hosts exercise the same restoration using the Windows reader's result.
		if runtime.GOOS != "windows" {
			if err := save(dir, fixed); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := Rollback(dir); err != nil || read(t, path) != "before" {
		t.Fatal("failed to restore file", err)
	}
	if _, err := os.Stat(engine); !os.IsNotExist(err) {
		t.Fatal("attempt-owned engine survived rollback", err)
	}
	if err := Finish(dir, "rolled_back"); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureCannotPoisonJournal(t *testing.T) {
	_, dir := attempt(t)
	t.Setenv(Env, dir)
	if err := CaptureService(Service{Label: "ai.openbox.scanner", Unit: "openbox-scanner.service"}); err == nil {
		t.Fatal("captured service with no path")
	}
	s, err := Read(dir)
	if err != nil || len(s.Services) != 0 {
		t.Fatalf("damaged previous journal: %+v %v", s, err)
	}
}

func attempt(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	id, err := Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := Path(home, id)
	return home, dir
}
func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func change(t *testing.T, dir, path, body string) {
	t.Helper()
	if err := Record(dir, path, []byte(body), 0600, false); err != nil {
		t.Fatal(err)
	}
	write(t, path, body)
}
func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func TestRollbackRestoresEveryMutationBoundary(t *testing.T) {
	for stop := 0; stop < 4; stop++ {
		t.Run(string(rune('0'+stop)), func(t *testing.T) {
			home, dir := attempt(t)
			p := filepath.Join(home, "settings.json")
			original := `{"env":{"HTTPS_PROXY":"corporate"},"unrelated":true}`
			write(t, p, original)
			_ = os.Chmod(p, 0640)
			for i := 0; i < stop; i++ {
				change(t, dir, p, `{"env":{"HTTPS_PROXY":"loopback"},"step":`+string(rune('0'+i))+`}`)
			}
			if err := Rollback(dir); err != nil {
				t.Fatal(err)
			}
			if got := read(t, p); got != original {
				t.Fatalf("got %s", got)
			}
			info, _ := os.Stat(p)
			wantMode := os.FileMode(0640)
			if runtime.GOOS == "windows" {
				wantMode = 0666 // Go exposes only the read-only attribute on Windows.
			}
			if info.Mode().Perm() != wantMode {
				t.Fatal("mode lost")
			}
			if err := Rollback(dir); err != nil {
				t.Fatal("retry", err)
			}
		})
	}
}
func TestPendingWriteCanRecoverBeforeOrAfterRename(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(map[bool]string{false: "before", true: "after"}[applied], func(t *testing.T) {
			home, dir := attempt(t)
			p := filepath.Join(home, "new-file")
			if err := Record(dir, p, []byte("new"), 0600, false); err != nil {
				t.Fatal(err)
			}
			if applied {
				write(t, p, "new")
			}
			if err := Rollback(dir); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatal("attempt file remains")
			}
		})
	}
}

func TestResumeJournalAfterDirectorySyncFailure(t *testing.T) {
	home := t.TempDir()
	id := strings.Repeat("a", 32)
	dir, err := Path(home, id)
	if err != nil {
		t.Fatal(err)
	}
	// An older Windows build published this journal on retry, then failed
	// syncing its directory. Seed the on-disk format without using Begin.
	write(t, filepath.Join(dir, "journal.json"), `{"schema_version":1,"transaction":"`+id+`","owner_pid":2,"status":"recovering","verified":false,"entries":[]}`)

	if err := Rollback(dir); err != nil {
		t.Fatal(err)
	}
	if err := Finish(dir, "rolled_back"); err != nil {
		t.Fatal(err)
	}
	state, err := Read(dir)
	if err != nil || state.Status != "rolled_back" {
		t.Fatalf("recovered journal status = %q, error = %v", state.Status, err)
	}
	if _, err := Begin(home, os.Getpid(), nil); err != nil {
		t.Fatalf("starting setup after recovery: %v", err)
	}
}

func TestRollbackPreservesConcurrentEditsAndRestoresIndependentRouting(t *testing.T) {
	home, dir := attempt(t)
	p := filepath.Join(home, "settings.json")
	write(t, p, `{"env":{"HTTPS_PROXY":"corporate","OTEL":"old"}}`)
	change(t, dir, p, `{"env":{"HTTPS_PROXY":"loopback","OTEL":"receiver"}}`)
	write(t, p, `{"env":{"HTTPS_PROXY":"user-edited","OTEL":"receiver"},"new_user_key":true}`)
	if err := Rollback(dir); err == nil {
		t.Fatal("conflict not reported")
	}
	got := read(t, p)
	for _, want := range []string{"user-edited", "old", "new_user_key"} {
		if !strings.Contains(got, want) {
			t.Fatalf("lost %s: %s", want, got)
		}
	}
	if strings.Contains(got, "receiver") {
		t.Fatal("safe routing was not restored")
	}
}

func TestHookArrayEditedInstalledEntryKeepsDependencies(t *testing.T) {
	home, dir := attempt(t)
	bin := filepath.Join(home, ".local", "bin", "openbox")
	if err := Record(dir, bin, []byte("runtime"), 0755, false); err != nil {
		t.Fatal(err)
	}
	write(t, bin, "runtime")
	if err := os.Chmod(bin, 0755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, "settings.json")
	write(t, p, `{"hooks":[]}`)
	change(t, dir, p, `{"hooks":[{"command":"openbox hook"}]}`)
	write(t, p, `{"hooks":[{"command":"openbox hook --user-option"}]}`)
	if err := Rollback(dir); err == nil {
		t.Fatal("edited installed hook was not a conflict")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatal("edited hook lost its runtime", err)
	}
	if !strings.Contains(read(t, p), "--user-option") {
		t.Fatal("concurrent hook edit lost")
	}
}

func TestRollbackRetainsProviderLocatorAndLaneUntilRoutingCanBeRestored(t *testing.T) {
	home := t.TempDir()
	locator := filepath.Join(home, "provider-runtime-root.json")
	lane := filepath.Join(home, "openbox-lane.exe")
	source := filepath.Join(home, "bundled-lane.exe")
	routing := filepath.Join(home, "settings.json")
	oldRoot := `{"resource_dir":"previous-app"}`
	newRoot := `{"resource_dir":"current-app"}`
	write(t, locator, oldRoot)
	write(t, source, "bundled-lane")
	if err := os.Chmod(source, 0755); err != nil {
		t.Fatal(err)
	}
	id, err := Begin(home, os.Getpid(), []File{
		{Path: locator, Content: &newRoot},
		{Path: lane, Source: source},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := Path(home, id)
	// An older setup persisted this dependency when it installed a locator.
	state, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range state.Entries {
		if state.Entries[i].Path == locator {
			state.Entries[i].Dependency = true
		}
	}
	if err := save(dir, state); err != nil {
		t.Fatal(err)
	}
	write(t, locator, newRoot)
	write(t, lane, "bundled-lane")
	write(t, routing, `{"hooks":[]}`)
	installed := `{"hooks":[{"command":"openbox hook"}]}`
	change(t, dir, routing, installed)
	write(t, routing, `{"hooks":[{"command":"openbox hook --user-option"}]}`)
	if err := Rollback(dir); err == nil {
		t.Fatal("edited hook was not reported as a conflict")
	}
	if read(t, locator) != newRoot || read(t, lane) != "bundled-lane" {
		t.Fatal("edited hook lost its bundled runtime dependencies")
	}
	write(t, routing, installed)
	if err := Rollback(dir); err != nil {
		t.Fatal(err)
	}
	if read(t, locator) != oldRoot {
		t.Fatal("previous provider locator was not restored")
	}
	if _, err := os.Stat(lane); !os.IsNotExist(err) {
		t.Fatalf("attempt's lane companion was not removed: %v", err)
	}
}

func TestHookArrayRemovedEntryWithAmbiguousReplacementIsNotDuplicated(t *testing.T) {
	before := []any{map[string]any{"command": "old-hook"}}
	current := []any{map[string]any{"command": "edited-hook"}}
	got, conflict := restoreArray(before, []any{}, current)
	if !conflict || len(got) != 1 {
		t.Fatal("ambiguous edit was restored twice", got, conflict)
	}
}

func TestRecoveryRejectsUnsupportedJournalSchema(t *testing.T) {
	_, dir := attempt(t)
	p := filepath.Join(dir, "journal.json")
	raw := read(t, p)
	write(t, p, strings.Replace(raw, `"schema_version":1`, `"schema_version":99`, 1))
	if _, err := Read(dir); err == nil {
		t.Fatal("unsupported journal accepted")
	}
}
func TestRecoveryRetrySkipsAlreadyRestoredOlderWrites(t *testing.T) {
	home, dir := attempt(t)
	p := filepath.Join(home, "first")
	q := filepath.Join(home, "conflict")
	write(t, p, "zero")
	write(t, q, "original")
	change(t, dir, p, "one")
	change(t, dir, p, "two")
	change(t, dir, q, "ours")
	write(t, q, "user")
	if err := Rollback(dir); err == nil {
		t.Fatal("missing conflict")
	}
	if read(t, p) != "zero" {
		t.Fatal("not restored")
	}
	write(t, q, "ours")
	if err := Rollback(dir); err != nil {
		t.Fatal("retry failed", err)
	}
	if read(t, p) != "zero" || read(t, q) != "original" {
		t.Fatal("wrong restoration")
	}
}
func TestHookArrayRollbackPreservesUnrelatedHook(t *testing.T) {
	home, dir := attempt(t)
	p := filepath.Join(home, "settings.json")
	write(t, p, `{"hooks":{"PreToolUse":[{"command":"old"}]}}`)
	change(t, dir, p, `{"hooks":{"PreToolUse":[{"command":"openbox"}]}}`)
	write(t, p, `{"hooks":{"PreToolUse":[{"command":"openbox"},{"command":"user"}]}}`)
	if err := Rollback(dir); err != nil {
		t.Fatal(err)
	}
	got := read(t, p)
	if strings.Contains(got, "openbox") || !strings.Contains(got, "old") || !strings.Contains(got, "user") {
		t.Fatal(got)
	}
}
func TestBeginSerializesAttemptsAndRejectsSymlinks(t *testing.T) {
	home, dir := attempt(t)
	if _, err := Begin(home, os.Getpid(), nil); err == nil {
		t.Fatal("overlapping attempt accepted")
	}
	p := filepath.Join(home, "link")
	target := filepath.Join(home, "owned")
	write(t, target, "untouched")
	if err := os.Symlink(target, p); err != nil {
		t.Skip(err)
	}
	if err := Record(dir, p, []byte("changed"), 0600, false); err == nil {
		t.Fatal("symlink accepted")
	}
	if read(t, target) != "untouched" {
		t.Fatal("followed symlink")
	}
}

func TestTerminalOutcomeDeletesPrivateSnapshots(t *testing.T) {
	home, dir := attempt(t)
	path := filepath.Join(home, "credential-record")
	write(t, path, "previous-private-value")
	change(t, dir, path, "new-private-value")
	if err := Finish(dir, "committed"); err != nil {
		t.Fatal(err)
	}
	s, err := Read(dir)
	if err != nil || s.Status != "committed" || len(s.Entries) != 0 {
		t.Fatal(s, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if snapshotName.MatchString(entry.Name()) {
			t.Fatalf("private snapshot retained: %s", entry.Name())
		}
	}
	if read(t, path) != "new-private-value" {
		t.Fatal("commit reverted live file")
	}
}

func TestRollbackRestoresModeOnlyReplacement(t *testing.T) {
	home, dir := attempt(t)
	path := filepath.Join(home, "runtime")
	write(t, path, "same-runtime")
	before, after := os.FileMode(0600), os.FileMode(0755)
	want := before
	if runtime.GOOS == "windows" {
		// Windows cannot represent executable bits. Exercise its real metadata
		// transition instead: read-only to writable, then read-only on recovery.
		before, after, want = 0400, 0600, 0444
		t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	}
	if err := os.Chmod(path, before); err != nil {
		t.Fatal(err)
	}
	if err := Record(dir, path, []byte("same-runtime"), after, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, after); err != nil {
		t.Fatal(err)
	}
	if err := Rollback(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != want {
		t.Fatal("previous mode lost", err)
	}
}

func TestRollbackRefusesChangedParentSymlink(t *testing.T) {
	home, dir := attempt(t)
	parent := filepath.Join(home, "parent")
	path := filepath.Join(parent, "settings.json")
	write(t, path, `{"original":true}`)
	change(t, dir, path, `{"changed":true}`)
	saved := filepath.Join(home, "saved")
	if err := os.Rename(parent, saved); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(home, "foreign")
	write(t, filepath.Join(foreign, "settings.json"), `{"changed":true}`)
	if err := os.Symlink(foreign, parent); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symbolic links require Windows Developer Mode or privilege: %v", err)
		}
		t.Fatal(err)
	}
	if err := Rollback(dir); err == nil {
		t.Fatal("redirected parent was accepted")
	}
	if read(t, filepath.Join(foreign, "settings.json")) != `{"changed":true}` {
		t.Fatal("foreign path changed")
	}
}

func TestStagedFileCleanupCanRaceWithWatchdog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "000000-after")
	write(t, path, "snapshot")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := removeStagedFile(path); err != nil {
		t.Fatalf("watchdog already removed snapshot: %v", err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(path, "unrelated"), "keep")
	if err := removeStagedFile(path); err == nil {
		t.Fatal("cleanup hid a real removal error")
	}
}
