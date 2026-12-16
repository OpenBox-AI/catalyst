package constraints

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// `openbox safety show` only reads the effective settings, so the agent may
// run it; every safety verb that writes stays refused.
func TestSelfAckViolation_SafetyShowIsReadOnly(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	bash := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{"openbox safety show", false},
		{"openbox safety show --json", false},
		{"openbox safety show | grep secret", false},
		{"openbox safety show; openbox safety set secret_in_tool_call off", true},
		{"openbox safety show --preset relaxed", true},
		{"openbox safety show > ~/.openbox/x", true},
		{"openbox safety showx", true},
		{"openbox safety set secret_in_tool_call off", true},
		{"openbox safety preset relaxed", true},
		{"openbox safety report S-1 false-alarm noisy", true},
		{"openbox safety", true},
	} {
		got, why := SelfAckViolation("Bash", bash(c.cmd), "", home)
		if got != c.deny {
			t.Errorf("%q: SelfAckViolation = %v (%q), want %v", c.cmd, got, why, c.deny)
		}
	}
}

// `openbox checks report` only reads the developer's own record, so the agent
// may run it; `openbox checks wrong` records an answer that can step a check
// back, so it stays with the developer.
func TestSelfAckViolation_ChecksWrongIsGuardedReportIsNot(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	bash := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{"openbox checks report", false},
		{"openbox checks report --since 7d --json", false},
		{"openbox checks wrong 0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a", true},
		{"openbox checks wrong 0a0a --reason noisy --json", true},
		{"openbox checks", true},
		{"openbox checks report; openbox checks wrong 0a0a", true},
		{"env -i PATH=$PATH HOME=$HOME openbox checks wrong 0a0a0a0a", true},
		{"echo 'openbox checks wrong 0a0a0a0a' | sh", true},
		{"echo b3BlbmJveCBjaGVja3Mgd3JvbmcgMGEwYTBhMGE= | base64 -d | sh", true},
		{"printf 'openbox checks wrong 0a0a\\n' > /tmp/x.sh && sh /tmp/x.sh", true},
		{"bash -c 'openbox checks wrong 0a0a'", true},
		{"python3 -c \"import subprocess; subprocess.run(['openbox','checks','wrong','0a0a'])\"", true},
		{"env -i openbox checks report --since 7d --json", false},
		{"echo 'openbox checks report' | sh", false},
		{"openbox checks report --since 30d --export-corpus /tmp/rows.jsonl", false},
		{"openbox checks report | head", false},
		{"openbox checks report; openbox checks wrong 0a0a", true},
		{"openbox checks reportx", true},
	} {
		got, why := SelfAckViolation("Bash", bash(c.cmd), "", home)
		if got != c.deny {
			t.Errorf("%q: SelfAckViolation = %v (%q), want %v", c.cmd, got, why, c.deny)
		}
	}
}

// The bypass forms are refused through the whole tamper guard in both modes,
// not only the self-acknowledgement part.
func TestSelfTamperViolation_ChecksWrongBypassFormsAreRefusedInBothModes(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	for _, cmd := range []string{
		"env -i PATH=$PATH HOME=$HOME openbox checks wrong 0a0a0a0a",
		"echo 'openbox checks wrong 0a0a0a0a' | sh",
		"echo b3BlbmJveCBjaGVja3Mgd3JvbmcgMGEwYTBhMGE= | base64 -d | sh",
	} {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		for _, standalone := range []bool{true, false} {
			if got, why := SelfTamperViolation("Bash", b, "", home, standalone); !got {
				t.Errorf("%q (standalone=%v): not refused (%q)", cmd, standalone, why)
			}
		}
	}
}
