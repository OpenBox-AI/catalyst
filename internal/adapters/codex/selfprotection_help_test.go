package codex

import (
	"strings"
	"testing"
)

func TestSelfProtectionAllowsRecordedHelpRequest(t *testing.T) {
	standaloneHookEnv(t)
	armEgressTripwire(t)
	// The hook evaluates this recorded request as data. It does not run it.
	const request = "openbox --help && openbox session --help && openbox checks --help"
	const session = "0195c7e4-2222-7000-8000-000000000005"
	out, _ := runHook(t, "PreToolUse", safetyBash(session, t.TempDir(), request, "help_request"))
	if strings.Contains(out, "self-protection/session-commands") || strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("the help-only request was denied by the Codex hook: %q", out)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}
