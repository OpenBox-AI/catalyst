package hookflow

import (
	"io"
	"log"
)

// ResourceHold answers a PreToolUse call the resource lane refused a lease
// for (ResourceGate), after the local checks let it go on: the call is denied
// with the lane's reason in the tool's own terms, and what the local checks
// recorded provisionally for it is settled as a call that did not run.
func ResourceHold(stdout io.Writer, logger *log.Logger, c OutputContract, reason string, review *CatalystReview) ApplyResult {
	res := ApplyResult{Refused: true, WriteState: "empty"}
	line, applied := c.Render(DecisionDeny, reason, nil)
	res.Decision = applied
	if len(line) > 0 {
		line = append(line, '\n')
		n, err := stdout.Write(line)
		res.WriteState, res.BytesExpected, res.BytesWritten = applicationWrite(len(line), n, err)
		res.Emitted = res.WriteState == "complete"
		if err != nil {
			logger.Printf("resources: write the hold: %v", err)
		}
	}
	if review != nil {
		outcome := "unavailable"
		if res.Emitted {
			outcome = "blocked"
		}
		review.receipt.afterWrite(stdout, outcome)
	}
	return res
}
