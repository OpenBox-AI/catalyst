package codex

import (
	"io"
	"log"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	providerspi "github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// FaultExitCode is what a gated Codex hook exits with when it cannot produce an
// answer. Codex runs the action on exit 0 with no answer and on any other
// non-zero exit (a failed hook). Exit 2 blocks PreToolUse, PermissionRequest and
// UserPromptSubmit, with stderr as the reason, and only when stderr is not
// blank (codex-rs/hooks/src/events/pre_tool_use.rs, user_prompt_submit.rs and
// permission_request.rs at rust-v0.172.0).
const FaultExitCode = 2

// Engine is this adapter's runtime half of the provider SPI.
type Engine struct{}

// RunHook handles one native hook event. A fault on an event that gates
// nothing is recovered and logged, and the hook exits 0. A fault on a gated
// event (a crash, or a payload it cannot read) writes a deny, logs the reason
// to stderr, and reaches the caller as a panic, which exits with
// FaultExitCode: a silent exit 0 would let the call run unchecked.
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

// faultContract is the contract a gated hook refuses a call it could not
// evaluate with: the same one its gate answers in.
func faultContract(hook HookName) hookflow.OutputContract {
	switch hook {
	case HookPreToolUse:
		return contract
	case HookPermissionRequest:
		return permissionContract
	}
	return promptContract
}

// Capabilities declares what this adapter supports.
func (Engine) Capabilities() []providerspi.Capability { return Capabilities() }

var (
	_ providerspi.HookEngine  = Engine{}
	_ providerspi.FaultExiter = Engine{}
)
