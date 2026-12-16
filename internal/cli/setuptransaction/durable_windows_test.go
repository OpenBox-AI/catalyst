//go:build windows

package setuptransaction

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsDurableSupportsLongPaths(t *testing.T) {
	dir := t.TempDir()
	for len(dir) < 320 {
		dir = filepath.Join(dir, "long-setup-recovery-directory")
	}
	path := filepath.Join(dir, "journal.json")
	for _, body := range []string{"original", "replacement"} {
		if err := durable(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if got := read(t, path); got != body {
			t.Fatal("long path replacement failed", got)
		}
	}
	assertNoTemporaryFiles(t, dir)
}

func TestWindowsPathKeepsDriveAndUNCNames(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{`C:\Users\Dev\journal.json`, `\\?\C:\Users\Dev\journal.json`},
		{`C:\Users\Dev\old\..\journal.json`, `\\?\C:\Users\Dev\journal.json`},
		{`\\server\share\journal.json`, `\\?\UNC\server\share\journal.json`},
		{`\\?\C:\Users\Dev\journal.json`, `\\?\C:\Users\Dev\journal.json`},
	} {
		p, err := windowsPath(tc.path)
		if err != nil || windows.UTF16PtrToString(p) != tc.want {
			t.Fatalf("%q: path=%v error=%v", tc.path, p, err)
		}
	}
	if _, err := windowsPath("C:\\bad\x00path"); err == nil {
		t.Fatal("NUL in a native path accepted")
	}
}

func TestWindowsDurableDoesNotHideAccessErrors(t *testing.T) {
	for _, locked := range []bool{false, true} {
		t.Run(map[bool]string{false: "readonly", true: "open-without-delete-sharing"}[locked], func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "journal.json")
			write(t, path, "original")
			if locked {
				p, err := windowsPath(path)
				if err != nil {
					t.Fatal(err)
				}
				handle, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = windows.CloseHandle(handle) })
			} else {
				if err := os.Chmod(path, 0400); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0600) })
			}
			err := durable(path, []byte("replacement"), 0600)
			var link *os.LinkError
			if err == nil || !errors.As(err, &link) {
				t.Fatalf("native replacement failure was lost: %v", err)
			}
			if got := read(t, path); got != "original" {
				t.Fatal("failed replacement changed destination")
			}
			assertNoTemporaryFiles(t, dir)
		})
	}
}

func TestWindowsRecordsOnlyEffectivePermissionChanges(t *testing.T) {
	home, dir := attempt(t)
	path := filepath.Join(home, "settings.json")
	write(t, path, "same")
	if err := Record(dir, path, []byte("same"), 0755, false); err != nil {
		t.Fatal(err)
	}
	s, err := Read(dir)
	if err != nil || len(s.Entries) != 0 {
		t.Fatal("nonexistent Unix execute-bit change was journaled", s, err)
	}
	if err := Record(dir, path, []byte("same"), 0400, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	if err := Rollback(dir); err != nil {
		t.Fatal("read-only attribute rollback failed", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0666 {
		t.Fatal("writable attribute not restored", err)
	}
}

func TestWindowsLaneRollbackWaitsForFileRelease(t *testing.T) {
	for _, prior := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "upgrade"}[prior], func(t *testing.T) {
			home, dir := attempt(t)
			path := filepath.Join(home, ".local", "bin", "openbox-lane.exe")
			if prior {
				write(t, path, "previous runtime")
			}
			change(t, dir, path, "installed runtime")
			name, err := windowsPath(path)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			if err != nil {
				t.Fatal(err)
			}
			// Check that this handle really denies the operation under test.
			if err := os.Remove(path); !laneRestoreBusy(path, err) {
				_ = windows.CloseHandle(handle)
				t.Fatalf("expected a locked executable, got %v", err)
			}
			released := make(chan error, 1)
			time.AfterFunc(200*time.Millisecond, func() { released <- windows.CloseHandle(handle) })
			err = Rollback(dir)
			if closeErr := <-released; closeErr != nil {
				t.Fatal(closeErr)
			}
			if err != nil {
				t.Fatal(err)
			}
			if prior {
				if got := read(t, path); got != "previous runtime" {
					t.Fatalf("restored %q", got)
				}
			} else if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("new lane still present: %v", err)
			}
		})
	}
}

func TestWindowsLaneRollbackKeepsPendingRecovery(t *testing.T) {
	home, dir := attempt(t)
	path := filepath.Join(home, "openbox-lane.exe")
	change(t, dir, path, "installed runtime")
	name, err := windowsPath(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = Rollback(dir)
	if closeErr := windows.CloseHandle(handle); closeErr != nil {
		t.Fatal(closeErr)
	}
	if !laneRestoreBusy(path, err) {
		t.Fatalf("lost the persistent access error: %v", err)
	}
	s, err := Read(dir)
	if err != nil || len(s.Entries) != 1 || s.Entries[0].Restored {
		t.Fatalf("lost the pending entry: %+v, %v", s, err)
	}
	write(t, path, "user replacement")
	if err := Rollback(dir); err == nil || read(t, path) != "user replacement" {
		t.Fatalf("recovery discarded a change since the failed attempt: %v", err)
	}
}

func TestWindowsExecutableDependencySurvivesSettingsConflict(t *testing.T) {
	home, dir := attempt(t)
	exe := filepath.Join(home, "openbox.EXE")
	change(t, dir, exe, "runtime") // Windows Stat/Chmod has no executable bits.
	settings := filepath.Join(home, "settings.json")
	write(t, settings, `{"route":"original"}`)
	change(t, dir, settings, `{"route":"attempt"}`)
	write(t, settings, `{"route":"user-edited"}`)
	if err := Rollback(dir); err == nil {
		t.Fatal("missing settings conflict")
	}
	if got := read(t, exe); got != "runtime" {
		t.Fatal("conflicting settings lost their executable")
	}
	if !strings.Contains(read(t, settings), "user-edited") {
		t.Fatal("concurrent edit lost")
	}
}
