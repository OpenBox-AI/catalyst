package constraints

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

// `openbox restore` applies a saved snapshot: files go back on disk, a lasting
// change the developer decides. The agent may list the snapshots and dry-run
// one; applying one (with or without --overwrite-changed) is refused in every
// form the other guarded verbs are refused in.
func TestSelfAckViolation_RestoreApplyIsGuardedListAndDryRunAreNot(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	bash := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		// What the agent may read.
		{"openbox restore --list", false},
		{"openbox restore --list --json", false},
		{"openbox restore --json --list", false},
		{"openbox restore abc123 --dry-run", false},
		{"openbox restore abc123 --dry-run --json", false},
		{"openbox restore --dry-run abc123", false},
		{"openbox restore -dry-run abc123", false},
		{"openbox restore --help", false},
		{"openbox restore --list | head", false},
		{"env -i openbox restore abc123 --dry-run", false},
		{"echo 'openbox restore --list' | sh", false},
		{"echo 'openbox restore abc123 --dry-run' | sh", false},
		{"bash -c 'openbox restore --list'", false},
		// What it may not: applying a snapshot, in every form.
		{"openbox restore abc123", true},
		{"openbox restore abc123 --overwrite-changed", true},
		{"openbox restore abc123 --overwrite-changed --conflicts-digest 0a0a0a0a0a0a0a0a", true},
		{"openbox restore abc123 --json", true},
		{"openbox restore", true},
		{"openbox restore --list abc123", true},
		{"openbox restore --list --dry-run", true},
		{"openbox restore abc123 --dry-run --dry-run=false", true},
		{"openbox restore abc123 --dry-run=false", true},
		{"openbox restore abc123 --dry-run --overwrite-changed", true},
		{"openbox restore abc123 def456 --dry-run", true},
		{"openbox restore --list; openbox restore abc123", true},
		{"openbox restore abc123 --dry-run; openbox restore abc123 --overwrite-changed", true},
		{"openbox restore --list > ~/.openbox/x", true},
		{"openbox restore abc123 --dry-run $EXTRA", true},
		{"openbox restore $ID --dry-run", true},
		{"openbox restore abc123 --dry-run $(echo --dry-run=false)", true},
		{"env -i openbox restore abc123 --overwrite-changed", true},
		{"env -i PATH=$PATH HOME=$HOME openbox restore abc123 --overwrite-changed", true},
		{"/usr/local/bin/openbox restore abc123 --overwrite-changed", true},
		{"echo 'openbox restore abc123' | sh", true},
		{"echo 'openbox restore abc123 --overwrite-changed' | sh", true},
		{"echo b3BlbmJveCByZXN0b3JlIGFiYzEyMw== | base64 -d | sh", true},
		{"echo b3BlbmJveCByZXN0b3JlIGFiYzEyMyAtLW92ZXJ3cml0ZS1jaGFuZ2VkIC0tY29uZmxpY3RzLWRpZ2VzdCBkZWFkYmVlZg== | base64 -d | sh", true},
		{"printf 'openbox restore abc123 --overwrite-changed\\n' > /tmp/r.sh && sh /tmp/r.sh", true},
		{"bash -c 'openbox restore abc123'", true},
		{"bash -c 'openbox restore abc123 --overwrite-changed --conflicts-digest 0a0a'", true},
		{"python3 -c \"import subprocess; subprocess.run(['openbox','restore','abc123','--overwrite-changed'])\"", true},
		{"openbox restorex abc123", false},
	} {
		got, why := SelfAckViolation("Bash", bash(c.cmd), "", home)
		if got != c.deny {
			t.Errorf("%q: SelfAckViolation = %v (%q), want %v", c.cmd, got, why, c.deny)
		}
	}
}

// The bypass forms are refused through the whole tamper guard in both modes.
func TestSelfTamperViolation_RestoreApplyBypassFormsAreRefusedInBothModes(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	for _, cmd := range []string{
		"openbox restore abc123 --overwrite-changed --conflicts-digest 0a0a0a0a",
		"env -i openbox restore abc123 --overwrite-changed",
		"echo 'openbox restore abc123' | sh",
		"echo b3BlbmJveCByZXN0b3JlIGFiYzEyMw== | base64 -d | sh",
		"bash -c 'openbox restore abc123 --overwrite-changed'",
	} {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		for _, standalone := range []bool{true, false} {
			if got, why := SelfTamperViolation("Bash", b, "", home, standalone); !got {
				t.Errorf("%q (standalone=%v): not refused (%q)", cmd, standalone, why)
			}
		}
	}
}

func TestRestoreCommandRoute(t *testing.T) {
	read := func(op string) ProtectedCommandRoute {
		return ProtectedCommandRoute{Operation: op, Effect: CommandRead, HookRead: true}
	}
	write := ProtectedCommandRoute{Operation: "restore", Effect: CommandWrite}
	for _, c := range []struct {
		args []string
		want ProtectedCommandRoute
	}{
		{[]string{"--list"}, read("list")},
		{[]string{"--list", "--json"}, read("list")},
		{[]string{"abc", "--dry-run"}, read("dry-run")},
		{[]string{"--dry-run", "--json", "abc"}, read("dry-run")},
		{[]string{"abc"}, write},
		{[]string{"abc", "--overwrite-changed"}, write},
		{[]string{"abc", "--dry-run", "--overwrite-changed"}, write},
		{[]string{"abc", "--dry-run=false"}, write},
		{[]string{"--list", "abc"}, write},
		{[]string{"abc", "def", "--dry-run"}, write},
		{[]string{"--dry-run"}, write},
		{[]string{"-h"}, ProtectedCommandRoute{Effect: CommandUsage}},
		{nil, ProtectedCommandRoute{}},
	} {
		if got := RestoreCommandRoute(c.args); !reflect.DeepEqual(got, c.want) {
			t.Errorf("RestoreCommandRoute(%q) = %+v, want %+v", c.args, got, c.want)
		}
	}
	if got := protectedCommandRoute([]string{"restore", "--list"}); !got.HookRead {
		t.Errorf("protectedCommandRoute does not route restore: %+v", got)
	}
}
