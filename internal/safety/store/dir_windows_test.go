//go:build windows

package store

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsPrivateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "safety")
	first, err := EnsureDevice(dir)
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, filepath.Join(dir, "device.key")} {
		if err := verifyPrivateDirectory(path, user.User.Sid); err != nil {
			t.Fatal(err)
		}
	}
	findings := FindingsDir(dir)
	if err := ensureDir(findings); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(findings, "access-check")
	if err := os.WriteFile(file, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyPrivateDirectory(file, user.User.Sid); err != nil {
		t.Fatal(err)
	}
	second, err := EnsureDevice(dir)
	if err != nil || first.KeyID() != second.KeyID() {
		t.Fatalf("device key changed or failed on reopen: %v", err)
	}
}

func TestWindowsExistingUnsafeDirectoryNotRewritten(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "safety")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	before := read()
	if err := ValidatePrivateDir(dir); err == nil {
		t.Fatal("read-only validation accepted Everyone access")
	}
	if _, err := EnsureDevice(dir); err == nil {
		t.Fatal("accepted Everyone access")
	}
	if after := read(); before != after {
		t.Fatalf("existing ACL changed: %s -> %s", before, after)
	}
	if _, err := os.Stat(filepath.Join(dir, "device.key")); !os.IsNotExist(err) {
		t.Fatalf("unsafe directory gained device key: %v", err)
	}
}
