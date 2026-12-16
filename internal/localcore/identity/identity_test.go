package identity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestEnsureCreatesThenReloadsTheSameIdentity(t *testing.T) {
	home := t.TempDir()
	first, err := Ensure(home)
	if err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	if !strings.HasPrefix(first.DeveloperDID, "did:local:") {
		t.Errorf("developer_did = %q, want a did:local: identity", first.DeveloperDID)
	}
	if _, err := uuid.Parse(strings.TrimPrefix(first.DeveloperDID, "did:local:")); err != nil {
		t.Errorf("developer_did %q does not carry a UUID: %v", first.DeveloperDID, err)
	}
	if !strings.HasPrefix(first.AgentID, "local-") {
		t.Errorf("agent_id = %q, want a local- identity", first.AgentID)
	}
	if _, err := uuid.Parse(strings.TrimPrefix(first.AgentID, "local-")); err != nil {
		t.Errorf("agent_id %q does not carry a UUID: %v", first.AgentID, err)
	}
	if first.CreatedAt.IsZero() {
		t.Error("created_at is zero")
	}

	second, err := Ensure(home)
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if !second.Equal(first) {
		t.Fatalf("second Ensure = %+v, want the stored %+v", second, first)
	}
}

func TestEnsureWritesAPrivateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes")
	}
	home := t.TempDir()
	if _, err := Ensure(home); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(Path(home))
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("identity file mode = %o, want 600", got)
	}
	if Path(home) != filepath.Join(home, "standalone", "identity.json") {
		t.Fatalf("identity path = %s", Path(home))
	}
}

func TestEnsureFileShape(t *testing.T) {
	home := t.TempDir()
	id, err := Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(Path(home))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("identity file is not JSON: %v", err)
	}
	for _, key := range []string{"developer_did", "agent_id", "created_at"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("identity file lacks %q: %s", key, raw)
		}
	}
	if doc["developer_did"] != id.DeveloperDID || doc["agent_id"] != id.AgentID {
		t.Errorf("file %s does not match the returned identity %+v", raw, id)
	}
}

func TestEnsureRefusesACorruptFile(t *testing.T) {
	home := t.TempDir()
	p := Path(home)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"not json":      "{",
		"missing did":   `{"agent_id":"local-1"}`,
		"wrong scheme":  `{"developer_did":"did:aip:x","agent_id":"local-1"}`,
		"missing agent": `{"developer_did":"did:local:x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Ensure(home); err == nil {
				t.Fatal("Ensure accepted a corrupt identity file")
			}
			raw, _ := os.ReadFile(p)
			if string(raw) != body {
				t.Fatalf("a corrupt identity file was overwritten: %s", raw)
			}
		})
	}
}

func TestEnsureRequiresAnAbsoluteHome(t *testing.T) {
	if _, err := Ensure(""); err == nil {
		t.Fatal("Ensure accepted an empty home")
	}
	if _, err := Ensure("relative/dir"); err == nil {
		t.Fatal("Ensure accepted a relative home")
	}
}

func TestLoadReadsWithoutCreating(t *testing.T) {
	home := t.TempDir()
	if _, err := Load(home); err == nil {
		t.Fatal("Load on an empty home succeeded; want an error")
	}
	if _, err := os.Stat(Path(home)); !os.IsNotExist(err) {
		t.Fatalf("Load created %s (stat err %v); the hook path must never mint an identity", Path(home), err)
	}
	want, err := Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Load(home)
	if err != nil {
		t.Fatalf("Load after Ensure: %v", err)
	}
	if !got.Equal(want) {
		t.Fatalf("Load = %+v, want %+v", got, want)
	}
}

func TestLoadRefusesARelativeHomeAndACorruptFile(t *testing.T) {
	if _, err := Load("relative"); err == nil {
		t.Error("Load accepted a relative home")
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(Path(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(home), []byte(`{"developer_did":"did:aip:x","agent_id":"a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(home); err == nil {
		t.Error("Load accepted a file holding no did:local: identity")
	}
}
