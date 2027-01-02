package devconfig

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func useCredentialKey(t *testing.T, fill byte, err error) {
	t.Helper()
	old := CredentialKey
	CredentialKey = func() ([]byte, error) { return bytes.Repeat([]byte{fill}, 32), err }
	t.Cleanup(func() { CredentialKey = old })
}

func TestSealedEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	want := map[string]string{EnvAPIKeyDirect: "synthetic-api", EnvWorkloadPrivateKey: "synthetic-workload"}
	if err := WriteEnvFile(path, want); err != nil {
		t.Fatal(err)
	}
	if present, sealed, err := EnvFileSealed(path); err != nil || !present || sealed {
		t.Fatalf("a new file is present %v, sealed %v (%v)", present, sealed, err)
	}
	useCredentialKey(t, 1, nil)
	if err := SealEnvFile(path); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvFile(path, map[string]string{EnvLoginRefreshToken: "synthetic-login"}); err != nil {
		t.Fatal(err)
	}
	want[EnvLoginRefreshToken] = "synthetic-login"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("synthetic")) || bytes.Contains(raw, []byte("PLAINTEXT")) {
		t.Fatalf("the file shows a secret:\n%s", raw)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("mode %v", fi.Mode())
	}
	got, err := ParseEnvFile(path)
	if err != nil || len(got) != len(want) {
		t.Fatalf("read back %d values (%v)", len(got), err)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s did not read back", k)
		}
	}

	// A value moved under another name does not decrypt.
	swapped := strings.Replace(string(raw), EnvAPIKeyDirect+"=", "OTHER_NAME=", 1)
	other := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(other, []byte(swapped), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ParseEnvFile(other); err != nil || got["OTHER_NAME"] != "" {
		t.Errorf("a value moved to another name was accepted (%v)", err)
	}
}

// A key that is gone or replaced is a missing credential. One that cannot be
// read now is an error, and nothing in the file is lost.
func TestSealedEnvFileWithoutItsKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := WriteEnvFile(path, map[string]string{EnvAPIKeyDirect: "synthetic-api"}); err != nil {
		t.Fatal(err)
	}
	useCredentialKey(t, 1, nil)
	if err := SealEnvFile(path); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)

	useCredentialKey(t, 1, errors.New("locked"))
	if _, err := ParseEnvFile(path); err == nil {
		t.Error("a key that cannot be read passed as a missing credential")
	}
	if err := WriteEnvFile(path, map[string]string{EnvLoginRefreshToken: "synthetic-login"}); err == nil {
		t.Error("a secret was written in plain text beside encrypted ones")
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("a refused write changed the file")
	}

	for name, set := range map[string]func(){
		"gone":     func() { useCredentialKey(t, 1, ErrCredentialKeyGone) },
		"replaced": func() { useCredentialKey(t, 2, nil) },
		"no store": func() { CredentialKey = nil },
	} {
		set()
		if got, err := ParseEnvFile(path); err != nil || len(got) != 0 {
			t.Errorf("%s: %d values, %v", name, len(got), err)
		}
	}
	useCredentialKey(t, 2, nil)
	if err := WriteEnvFile(path, map[string]string{EnvAPIKeyDirect: "synthetic-new"}); err != nil {
		t.Fatal(err)
	}
	if got, err := ParseEnvFile(path); err != nil || got[EnvAPIKeyDirect] != "synthetic-new" {
		t.Errorf("signing in again did not replace the value (%v)", err)
	}
}
