package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"golang.org/x/sys/windows"
)

// Grant Local Service read-attributes on this temporary directory and its
// children. Ordinary directory creation would inherit this extra grant.
func grantExtraInitAccess(t *testing.T, path string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)(A;OICI;0x80;;;LS)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		user.User.Sid, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsInitSafetyDirectory(t *testing.T) {
	for _, mode := range []string{"standalone", "organization"} {
		t.Run(mode, func(t *testing.T) {
			home := isolateStandaloneHome(t)
			profile := os.Getenv("HOME")
			t.Setenv("USERPROFILE", profile)
			t.Setenv("APPDATA", filepath.Join(profile, "AppData", "Roaming"))
			t.Setenv("LOCALAPPDATA", filepath.Join(profile, "AppData", "Local"))
			fakeConfirm(t, nil)
			args := []string{"init", "--provider", "codex"}
			if mode == "standalone" {
				args = append(args, "--standalone")
			} else {
				seedCredentials(t, "codex")
			}

			dir := store.Dir(home)
			grantExtraInitAccess(t, home)
			// Use the scanner's real first startup check at the readiness seam.
			var keyIDs []string
			waitForScannerFn = func(_ laneIdentity, socket string, _ time.Duration) error {
				if socket != store.SocketPath(dir) {
					t.Fatalf("unexpected scanner socket %q", socket)
				}
				if _, err := os.Stat(filepath.Join(dir, "settings.json")); err != nil {
					t.Fatalf("missing safety settings at scanner startup: %v", err)
				}
				device, err := store.EnsureDevice(dir)
				if err == nil {
					keyIDs = append(keyIDs, device.KeyID())
				}
				return err
			}
			for range 2 {
				a, out, stderr := standaloneTestApp(t)
				if code := a.run(args); code != exitOK || !strings.Contains(out.String(), "installed and started") {
					t.Fatalf("init exit %d: %s\n%s", code, stderr, out)
				}
			}
			if len(keyIDs) != 2 || keyIDs[0] != keyIDs[1] {
				t.Fatalf("fresh install and retry must use the same private device: %v", keyIDs)
			}

			// An existing unsafe directory must fail before any task is started.
			grantExtraInitAccess(t, dir)
			startLaneTask = func(id laneIdentity) error {
				t.Fatalf("started %s with an unsafe safety directory", id.serviceLabel)
				return nil
			}
			a, _, stderr := standaloneTestApp(t)
			const reason = "directory grants access to another account"
			if code := a.run(args); code != exitError || !strings.Contains(stderr.String(), dir) || !strings.Contains(stderr.String(), reason) {
				t.Fatalf("expected the directory permission error, got exit %d: %s", code, stderr)
			}
			if err := store.ValidatePrivateDir(dir); err == nil || !strings.Contains(err.Error(), reason) {
				t.Fatalf("setup changed the existing grant: %v", err)
			}
		})
	}
}
