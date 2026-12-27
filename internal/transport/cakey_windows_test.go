//go:build windows

package transport

import (
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestKeyAccessAllowsOnlyThisAccountAndTheSystem(t *testing.T) {
	const me = "S-1-5-21-1-2-3-1001"
	for name, c := range map[string]struct {
		sddl string
		ok   bool
	}{
		"only this account":           {"O:" + me + "D:P(A;;FA;;;" + me + ")", true},
		"a profile's inherited rules": {"O:" + me + "D:(A;ID;FA;;;SY)(A;ID;FA;;;BA)(A;ID;FA;;;" + me + ")", true},
		"written while elevated":      {"O:BAD:(A;ID;FA;;;SY)(A;ID;FA;;;BA)(A;ID;FA;;;" + me + ")", true},
		"another owner":               {"O:S-1-5-21-1-2-3-1002D:P(A;;FA;;;" + me + ")", false},
		"every account can read":      {"O:" + me + "D:P(A;;FA;;;" + me + ")(A;;FR;;;WD)", false},
		"users can read":              {"O:" + me + "D:(A;ID;FA;;;" + me + ")(A;ID;FR;;;BU)", false},
		"no access list":              {"O:" + me + "D:NO_ACCESS_CONTROL", false},
	} {
		sd, err := windows.SecurityDescriptorFromString(c.sddl)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := keyAccess(sd, me); (err == nil) != c.ok {
			t.Errorf("%s: %v, want allowed %v", name, err, c.ok)
		}
	}
}

func TestASharedCAKeyIsRefusedAndExistingOnesStillLoad(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreateCA(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(dir); err != nil {
		t.Fatalf("a new key does not load again: %v", err)
	}
	// An earlier release wrote the key with the folder's own rules.
	_, keyPath := CAPaths(dir)
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(dir); err != nil {
		t.Fatalf("an existing install's key was refused: %v", err)
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(keyPath, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(dir); !errors.Is(err, ErrCAPermissions) {
		t.Fatalf("a key every account can read: %v, want ErrCAPermissions", err)
	}
}
