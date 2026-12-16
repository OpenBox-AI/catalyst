package hookflow

import (
	"fmt"
	"io"
	"log"
)

// FaultText is the reason a gated call is refused with when its hook could not
// evaluate it: the payload could not be read, or the hook crashed. It says how
// to recover, because the refusal is the only thing the developer sees.
const FaultText = "OpenBox could not evaluate this call, so it was blocked. Retry it; if this keeps happening, run `openbox doctor`."

// Fault is the panic value an adapter raises once RefuseFault has answered a
// gated event it could not evaluate. `openbox hook` recovers it, as it does
// any panic, and exits with the engine's FaultExitCode (provider.FaultExiter):
// the exit code is the block the host reads even when the answer on stdout is
// lost, partial or follows an earlier answer from the same run.
type Fault struct{ Cause error }

func (f Fault) Error() string { return fmt.Sprintf("could not evaluate this call: %v", f.Cause) }

// RefuseFault answers a gated event its hook could not evaluate: the reason
// goes to stderr through logger (Codex reads stderr as the block reason on
// exit 2, and refuses to block on exit 2 with an empty stderr), and the deny
// goes to stdout in the event's own contract c, with the developer notice a
// tool-call refusal carries (a prompt contract shows none). The caller then
// panics: with Fault when nothing panicked yet, or by re-raising the panic it
// recovered.
func RefuseFault(logger *log.Logger, stdout io.Writer, c OutputContract, cause any, activity ...TraceActivity) {
	logger.Printf("%s (%v)", FaultText, cause)
	c = withDefaultNotice(c, Notice{Kind: NoticeBlock, Cause: "the hook could not evaluate it",
		Detail: "Retry it; if this keeps happening, run `openbox doctor`."})
	Refuse(logger, stdout, c, FaultText, activity...)
}

// Refuse answers a gated event with a deny in the event's own contract c and
// records it as a refusal for a hook failure: the answer an adapter gives when
// it cannot run the gate at all.
func Refuse(logger *log.Logger, stdout io.Writer, c OutputContract, reason string, activity ...TraceActivity) {
	application := ApplyResult{Refused: true, WriteState: "aborted"}
	defer func() {
		if len(activity) > 0 {
			activity[0].AppliedGovernance("deny", "hook_failure", application)
		}
	}()
	line, applied := c.Render(DecisionDeny, reason, nil)
	if len(line) == 0 {
		application.WriteState = "empty"
		return
	}
	n, err := stdout.Write(append(line, '\n'))
	application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, n, err)
	if err != nil {
		logger.Printf("refusal write failed: %v", err)
		return
	}
	application.Decision, application.Emitted = applied, true
}
