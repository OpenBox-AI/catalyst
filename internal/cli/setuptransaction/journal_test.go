package setuptransaction

import (
	"encoding/json"
	"errors"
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
	got, _, _, conflict := restoreArray(before, []any{}, current)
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

func TestRollbackFollowsTheUsersLinkOnlyToTheSameFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	home, dir := attempt(t)
	t.Setenv(Env, dir)
	// A temporary folder can itself be behind a link (macOS).
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	link, mine, other := filepath.Join(home, "settings.json"), filepath.Join(home, "dotfiles", "a.json"), filepath.Join(home, "other.json")
	write(t, mine, "before")
	write(t, other, "after")
	if err := os.Symlink(mine, link); err != nil {
		t.Fatal(err)
	}
	target, mode, err := PrepareUserWrite(link, []byte("after"))
	if err != nil || target != mine || mode != 0600 {
		t.Fatalf("target %q mode %v, %v", target, mode, err)
	}
	write(t, mine, "after")
	point := func(to string) {
		t.Helper()
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, to := range []string{other, filepath.Join(home, "missing")} {
		point(to)
		var refused *RecoveryError
		if err := Rollback(dir); !errors.As(err, &refused) || refused.Path != link || refused.Reason != Moved {
			t.Fatalf("a link to %s: %v", to, err)
		}
		if read(t, other) != "after" || read(t, mine) != "after" {
			t.Fatal("recovery wrote through a link that had moved")
		}
	}
	point(mine)
	if err := Rollback(dir); err != nil || read(t, mine) != "before" {
		t.Fatalf("the link is back: %v", err)
	}
	if got, err := os.Readlink(link); err != nil || got != mine {
		t.Fatal("recovery replaced the link", err)
	}
}

func TestRecordStillRefusesLinksForCatalystsOwnFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	home, dir := attempt(t)
	link := filepath.Join(home, "state.json")
	write(t, filepath.Join(home, "elsewhere.json"), "x")
	if err := os.Symlink(filepath.Join(home, "elsewhere.json"), link); err != nil {
		t.Fatal(err)
	}
	if err := Record(dir, link, []byte("y"), 0600, false); err == nil {
		t.Fatal("recorded a write through a link")
	}
}

func TestMergeSettingsKeepsTheUsersText(t *testing.T) {
	for _, tc := range []struct{ name, before, after, current, want string }{
		{"restores a value in place", `{"z":1,"env":{"A":"x"},"a":2}`, `{"z":1,"env":{"A":"y"},"a":2}`,
			"{\n\t\"z\": 1.50,\n\t\"env\": { \"A\" : \"y\", \"B\": 1e2 },\n\t\"a\": \"<b> && c\"\n}", "{\n\t\"z\": 1.50,\n\t\"env\": { \"A\" : \"x\", \"B\": 1e2 },\n\t\"a\": \"<b> && c\"\n}"},
		{"adds a line like its neighbours", `{"a":1,"k":{"x":1}}`, `{"a":1}`, "{\n    \"a\": 2\n}\n", "{\n    \"a\": 2,\n    \"k\": {\"x\":1}\n}\n"},
		{"goes back where it was", `{"a":1,"k":1,"b":2}`, `{"a":1,"b":2}`, "{\n  \"a\": 1,\n  \"b\": 3\n}", "{\n  \"a\": 1,\n  \"k\": 1,\n  \"b\": 3\n}"},
		{"goes back first", `{"k":1,"b":2}`, `{"b":2}`, "{\n  \"b\": 3\n}", "{\n  \"k\": 1,\n  \"b\": 3\n}"},
		{"fills an empty object", `{"k":1}`, `{}`, "{ }\n", "{\"k\": 1}\n"},
		{"fills a missing file", `{"k":1}`, `{"b":1}`, "", "{\"k\": 1}\n"},
		{"takes the first member out", `{}`, `{"k":[1,2]}`, "{\n  \"k\": [1,2],\n  \"b\": 3\n}", "{\n  \"b\": 3\n}"},
		{"takes the last member out", `{}`, `{"k":1}`, "{\n  \"b\": 3,\n  \"k\": 1\n}", "{\n  \"b\": 3\n}"},
		{"takes the only member out", `{}`, `{"k":1}`, `{"k": 1 }`, `{}`},
		{"keys with path characters", `{"a.b*?|#@\\c":{"é\"":1}}`, `{"a.b*?|#@\\c":{"é\"":2}}`, `{"a":{"b":9}, "a.b*?|#@\\c" : {"é\"":2}, "n":1}`, `{"a":{"b":9}, "a.b*?|#@\\c" : {"é\"":1}, "n":1}`},
		{"elements of a list", `{"l":[{"old":1},"both"]}`, `{"l":["both",{"ours":1},{"ours":2}]}`,
			`{"l":["both", {"ours":1}, {"ours":2}, "new"]}`, `{"l":["both", "new", {"old":1}]}`},
		// The agents read the last one.
		{"a setting named twice", `{"k":1}`, `{"k":2}`, `{"k":9,"k":2}`, `{"k":9,"k":1}`},
		{"a block named twice", `{"env":{"A":1}}`, `{"env":{"A":2}}`, `{"env":{"A":2},"env":{"B":3,"A":2}}`, `{"env":{"A":2},"env":{"B":3,"A":1}}`},
		{"takes both out", `{}`, `{"k":2}`, `{"k":9,"b":1,"k":2}`, `{"b":1}`},
		{"a large number", `{"n":12345678901234567891,"m":1}`, `{"m":1}`, `{"m":98765432109876543210}`, `{"n": 12345678901234567891, "m":98765432109876543210}`},
	} {
		got, conflicts, ok := MergeSettings([]byte(tc.before), []byte(tc.after), []byte(tc.current), nil)
		if !ok || len(conflicts) != 0 || string(got) != tc.want {
			t.Errorf("%s: %q (%v %v), want %q", tc.name, got, conflicts, ok, tc.want)
		}
	}
	for _, tc := range []struct {
		before, after, current string
		want                   Conflict
	}{
		{`{"env":{"A":1}}`, `{}`, `{"env":{"A":2}}`, Conflict{"env.A", true}},
		{`{"env":{"A":1}}`, `{"env":{"A":0}}`, `{"env":{"A":2}}`, Conflict{"env.A", false}},
		{`{}`, `{"k":1}`, `{"k":2}`, Conflict{"k", true}},
	} {
		got, conflicts, ok := MergeSettings([]byte(tc.before), []byte(tc.after), []byte(tc.current), nil)
		if !ok || len(conflicts) != 1 || conflicts[0] != tc.want || string(got) != tc.current {
			t.Errorf("%s: %s %v %v", tc.current, got, conflicts, ok)
		}
	}
}

func TestRollbackKeepsPermissionsTheUserTightened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such permissions")
	}
	for name, changed := range map[string]string{"edited": `{"a":2,"b":1}`, "put back": `{"a":1}`} {
		t.Run(name, func(t *testing.T) {
			home, dir := attempt(t)
			p := filepath.Join(home, "settings.json")
			write(t, p, `{"a":1}`)
			if err := os.Chmod(p, 0644); err != nil {
				t.Fatal(err)
			}
			if err := Record(dir, p, []byte(`{"a":2}`), 0644, false); err != nil {
				t.Fatal(err)
			}
			write(t, p, changed)
			if err := os.Chmod(p, 0600); err != nil {
				t.Fatal(err)
			}
			if err := Rollback(dir); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("mode %v, %v", info.Mode(), err)
			}
		})
	}
}
