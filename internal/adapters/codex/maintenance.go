package codex

import "io"

// RefuseMaintenance answers the native gate even when normal execution cannot
// open its state. A generic process error is fail-open for Codex.
func (Engine) RefuseMaintenance(event, reason string, stdout io.Writer) int {
	hook, err := ParseHookName(event)
	if err != nil || !hook.Gated() {
		return 1
	}
	contract, _, _ := haltReplayTriple(hook, &HookEvent{})
	raw, _ := contract.Render(codexDecisionDeny, reason, nil)
	if len(raw) == 0 {
		return 1
	}
	if _, err := stdout.Write(append(raw, '\n')); err != nil {
		return 1
	}
	return 0
}
