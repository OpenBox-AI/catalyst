package claudecode

import (
	"io"
	"log"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	providerspi "github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// FaultExitCode is what a gated Claude Code hook exits with when it cannot
// produce an answer. Exit 0 with no answer is an allow, and any other non-zero
// exit is a non-blocking error unless the handler sets onFailure:"block".
// Exit 2 is a block on PreToolUse, UserPromptSubmit and ConfigChange, with
// stderr as the reason, on every Claude Code version
// (https://code.claude.com/docs/en/hooks, "Exit code 2 behavior per event").
const FaultExitCode = 2

// Engine is this adapter's runtime half of the provider SPI.
type Engine struct{}

// RunHook handles one native hook event. A fault on an event that gates
// nothing is recovered and logged, and the hook exits 0. A fault on a gated
// event (a crash, or a payload it cannot read) writes a deny and reaches the
// caller as a panic, which exits with FaultExitCode: a silent exit 0 would let
// the call run unchecked.
func (Engine) RunHook(event string, stdin io.Reader, stdout io.Writer, logger *log.Logger) {
	RunHook(event, stdin, stdout, logger)
}

// FaultExitCode reports the exit code a crashed hook must return: FaultExitCode
// for a gated event, 0 where a crash gates nothing.
func (Engine) FaultExitCode(event string) int {
	if HookName(event).Gated() {
		return FaultExitCode
	}
	return 0
}

// gatedHooks is the one source of truth for which Claude Code hook classes run
// the enforcement gate: RunHook's own gated check and the fault exit code both
// read it. ConfigChange is gated except from the policy_settings source, which
// RunHook leaves out once it has read the payload: Claude Code ignores a block
// on that source, so a fault there blocks nothing either.
var gatedHooks = map[HookName]bool{
	HookPreToolUse:       true,
	HookUserPromptSubmit: true,
	HookConfigChange:     true,
}

// Gated reports whether hook runs the enforcement gate.
func (h HookName) Gated() bool { return gatedHooks[h] }

// faultContract is the contract a gated hook refuses a call it could not
// evaluate with: the same one its gate answers in.
func faultContract(hook HookName) hookflow.OutputContract {
	switch hook {
	case HookPreToolUse:
		return contract
	case HookConfigChange:
		return configContract
	}
	return promptContract
}

// Capabilities declares what this adapter supports.
func (Engine) Capabilities() []providerspi.Capability { return Capabilities() }

// RunRewake is the optional background approval watcher.
func (Engine) RunRewake(stdin io.Reader, wake io.Writer, logger *log.Logger) int {
	return RunRewake(stdin, wake, logger)
}

var (
	_ providerspi.HookEngine  = Engine{}
	_ providerspi.Rewaker     = Engine{}
	_ providerspi.FaultExiter = Engine{}
)
