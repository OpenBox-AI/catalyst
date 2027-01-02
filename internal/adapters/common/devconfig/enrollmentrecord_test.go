package devconfig

import (
	"os"
	"path/filepath"
	"testing"
)

// enrolledMachine is an account whose administrator recorded tool's enrollment
// with server, seen from a managed hook of that tool.
func enrolledMachine(t *testing.T, tool, server string) (home, record string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account := filepath.Join(root, "account")
	home = filepath.Join(account, ".openbox")
	t.Cleanup(SetManagedRootForTest(filepath.Join(root, "system")))
	t.Cleanup(SetAdminOwnerForTest(func(string) bool { return true }))
	prevHome, prevHook := accountHome, managedHook
	accountHome, managedHook = account, true
	t.Cleanup(func() { accountHome, managedHook = prevHome, prevHook })
	t.Setenv(EnvHome, home)
	t.Setenv(EnvMode, "")
	t.Setenv(EnvManagedConfig, filepath.Join(root, "absent.json"))
	release, err := BindProvider(tool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	id, err := AccountID()
	if err != nil {
		t.Fatal(err)
	}
	record = EnrollmentRecordPath(id, tool)
	raw, err := EnrollmentRecord{BaseURL: server, AgentID: "a-1"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return home, record
}

func writeDev(t *testing.T, home, tool, body string) {
	t.Helper()
	path := filepath.Join(home, tool, "dev.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

const enrolledDev = `{"agent_id":"a-1","base_url":"https://core.example.com"}`

func TestRecordedEnrollmentKeepsTheOrganization(t *testing.T) {
	const tool = managedClaude
	for name, tc := range map[string]struct {
		dev     string // "" for a home that was moved away
		changed bool
	}{
		"as enrolled":            {enrolledDev, false},
		"home moved away":        {"", true},
		"switched to standalone": {`{"mode":"standalone","agent_id":"a-1","base_url":"https://core.example.com"}`, false},
		"another server":         {`{"agent_id":"a-1","base_url":"https://other.example.com"}`, true},
		"another agent":          {`{"agent_id":"a-2","base_url":"https://core.example.com"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			home, _ := enrolledMachine(t, tool, "https://core.example.com")
			if tc.dev != "" {
				writeDev(t, home, tool, tc.dev)
			}
			if mode := ResolveMode(); mode != ModeCloud {
				t.Errorf("mode = %s, want cloud", mode)
			}
			if !OrganizationGoverns() {
				t.Error("a recorded enrollment does not count as the organization's")
			}
			if got := EnrollmentChanged(); (got != "") != tc.changed {
				t.Errorf("EnrollmentChanged = %q, want changed %v", got, tc.changed)
			}
		})
	}
}

// The record decides in managed hooks only, so the developer's own command
// can switch the mode and then have the administrator change the record.
func TestRecordedEnrollmentDecidesOnlyInManagedHooks(t *testing.T) {
	home, _ := enrolledMachine(t, managedClaude, "")
	writeDev(t, home, managedClaude, `{"mode":"standalone","agent_id":"a-1"}`)
	managedHook = false
	if mode := ResolveMode(); mode != ModeStandalone {
		t.Errorf("mode = %s, want standalone", mode)
	}
	if EnrollmentRecordCurrent(managedClaude) {
		t.Error("a personal install with an enrollment record needs no administrator step")
	}
}

func TestUnreadableEnrollmentRecordStillCounts(t *testing.T) {
	home, record := enrolledMachine(t, managedClaude, "https://core.example.com")
	writeDev(t, home, managedClaude, enrolledDev)
	if err := os.WriteFile(record, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ResolveMode() != ModeCloud || EnrollmentChanged() == "" {
		t.Error("a broken record was ignored")
	}
}

func TestEnrollmentToRecord(t *testing.T) {
	home, _ := enrolledMachine(t, managedClaude, "https://core.example.com")
	writeDev(t, home, managedClaude, enrolledDev)
	if rec, needed := EnrollmentToRecord(managedClaude); !needed || rec.BaseURL != "https://core.example.com" || !EnrollmentRecordCurrent(managedClaude) {
		t.Errorf("an enrolled tool = %+v, %v", rec, needed)
	}
	writeDev(t, home, managedCodex, `{"mode":"standalone","agent_id":"local"}`)
	if _, needed := EnrollmentToRecord(managedCodex); needed {
		t.Error("a personal install was to be recorded as an organization's")
	}
	t.Setenv(EnvHome, t.TempDir())
	if _, needed := EnrollmentToRecord(managedClaude); needed {
		t.Error("an install outside the account's own home was to be recorded")
	}
}

// A record from before it named the agent still pins the server, and doctor
// asks for the administrator step that writes the agent.
func TestEnrollmentRecordWithoutAnAgent(t *testing.T) {
	home, record := enrolledMachine(t, managedClaude, "https://core.example.com")
	writeDev(t, home, managedClaude, `{"agent_id":"a-2","base_url":"https://core.example.com"}`)
	raw, err := EnrollmentRecord{BaseURL: "https://core.example.com"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := EnrollmentChanged(); got != "" {
		t.Errorf("EnrollmentChanged = %q for a record that names no agent", got)
	}
	if EnrollmentRecordCurrent(managedClaude) {
		t.Error("a record that names no agent counts as current")
	}
}
