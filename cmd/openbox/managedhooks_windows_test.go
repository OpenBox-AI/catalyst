//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The tests' stand-in engine carries no Authenticode signature; the copy is
// checked like any other file otherwise.
func init() { verifyEngineCopy = func(string) error { return nil } }

// Windows parses the protected folder access lists into exactly three
// entries, inherited by what the folder holds: SYSTEM and Administrators in
// full control, and Users with no right to change anything.
func TestProtectedDirSDDLParsesOnWindows(t *testing.T) {
	for _, mask := range []string{sddlUsersRead, sddlUsersReadExecute} {
		sddl := protectedDirSDDL(mask)
		sd, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatalf("%s: %v", sddl, err)
		}
		control, _, err := sd.Control()
		if err != nil {
			t.Fatal(err)
		}
		if control&windows.SE_DACL_PROTECTED == 0 {
			t.Errorf("%s is not protected from inheritance", sddl)
		}
		dacl, _, err := sd.DACL()
		if err != nil || dacl == nil || dacl.AceCount != 3 {
			t.Fatalf("%s: access list %v (%v)", sddl, dacl, err)
		}
		want := map[string]bool{"S-1-5-18": true, "S-1-5-32-544": true, "S-1-5-32-545": false}
		for i := uint32(0); i < uint32(dacl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(dacl, i, &ace); err != nil {
				t.Fatal(err)
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
			full, ok := want[sid]
			if !ok {
				t.Errorf("%s grants %s", sddl, sid)
				continue
			}
			const inherit = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
			if ace.Header.AceFlags&inherit != inherit {
				t.Errorf("%s: the entry for %s is not inherited", sddl, sid)
			}
			if !full && uint32(ace.Mask)&nonAdminWriteRights != 0 {
				t.Errorf("%s lets Users change the folder (mask %#x)", sddl, ace.Mask)
			}
		}
		// The check status runs reads the same list as administrator-only.
		if err := checkAdminOnlyDACLForTest(sd); err != nil {
			t.Errorf("%s: %v", sddl, err)
		}
	}
}

// checkAdminOnlyDACLForTest is checkAdminOnly with an administrator owner
// put on a descriptor that has none.
func checkAdminOnlyDACLForTest(sd *windows.SECURITY_DESCRIPTOR) error {
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	abs, err := windows.NewSecurityDescriptor()
	if err != nil {
		return err
	}
	if err := abs.SetOwner(admins, false); err != nil {
		return err
	}
	if err := abs.SetDACL(dacl, true, false); err != nil {
		return err
	}
	return checkAdminOnly("the folder", abs)
}

// TestWindowsSignedEngine checks the packaged signer on the native runner
// after the build certificate has been removed. Never execute the sample
// or request elevation. The uninstaller carries the same verified bytes.
func TestWindowsSignedEngine(t *testing.T) {
	path, ok := os.LookupEnv("OPENBOX_CHECK_SIGNED_ENGINE")
	if !ok {
		t.Skip("requires a signed Windows build")
	}
	pin := os.Getenv("OPENBOX_WINDOWS_SIGNER_THUMBPRINT")
	sha := os.Getenv("OPENBOX_WINDOWS_SELF_SIGNED_SHA256")
	facts := verifySignature(path)
	if err := evaluateSignature(facts, pin, sha, false); err != nil {
		t.Fatalf("signed engine (%s, %s): %v", facts.Status, facts.Detail, err)
	}
	if sha != "" && facts.Status != "untrusted_root" {
		t.Fatal("expected a self-signed engine without runner trust")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 128 {
		t.Fatal("missing PE header")
	}
	// Change a signed byte in the DOS stub without moving the signature.
	data[0x40] ^= 1
	altered := filepath.Join(t.TempDir(), "altered.exe")
	if err := os.WriteFile(altered, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := evaluateSignature(verifySignature(altered), pin, sha, false); err == nil {
		t.Fatal("the modified engine passed signer verification")
	}
}
