//go:build windows

package activation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// administratorsSID is BUILTIN\Administrators, the owner Windows gives new
// files and folders made from an elevated prompt.
const administratorsSID = "S-1-5-32-544"

// A plan written from an elevated prompt must still load: the writer hands the
// plan and its folder back to its own user, whom the loader requires as owner.
func TestWindowsAdminPlanOwnedByItsWriter(t *testing.T) {
	home := t.TempDir()
	dir := AdminDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	admins, err := windows.StringToSid(administratorsSID)
	if err != nil {
		t.Fatal(err)
	}
	// Only an elevated token may name the Administrators group as owner.
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, admins, nil, nil, nil); err != nil {
		t.Skipf("needs an elevated prompt to give the folder to Administrators: %v", err)
	}
	if owner, err := fileOwnerSID(dir); err != nil || owner != administratorsSID {
		t.Fatalf("folder owner before writing = %q, %v; want %s", owner, err, administratorsSID)
	}

	written, err := WriteAdminPlan(home, AdminPlan{Purpose: AdminPurposeActivate, Ops: []AdminOp{{Kind: AdminOpTrustCA}}})
	if err != nil {
		t.Fatal(err)
	}
	me, err := currentSID()
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []string{dir, written.Path} {
		owner, err := fileOwnerSID(it)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.EqualFold(owner, me) {
			t.Fatalf("%s is owned by %s, want the writer %s", filepath.Base(it), owner, me)
		}
	}
	if _, err := LoadOwnAdminPlan(written.Path, home); err != nil {
		t.Fatalf("the plan written from an elevated prompt must load: %v", err)
	}
}
