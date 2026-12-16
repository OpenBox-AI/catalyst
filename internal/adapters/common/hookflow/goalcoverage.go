package hookflow

import (
	"strconv"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// goalJudgeCoverage records code-level facts only. The helper's free-form
// reason and unrecognized error codes do not belong in coverage reports.
func goalJudgeCoverage(scope constraints.Scope, revision int, code string) *constraints.CheckOccurrence {
	switch code {
	case lms.CodeTimeout, constraints.JudgedNoHelper, constraints.JudgedPeerUnverified,
		lms.CodeRateLimited, lms.CodeGuardrail, lms.CodeRefusal, lms.CodeUnavailable, lms.CodeQueuePressure,
		lms.CodeContextOverflow, lms.CodeModelNotReady, lms.CodeDeviceNotEligible, lms.CodeIntelligenceDisabled,
		lms.CodeUnparseable, lms.CodeTooLarge, lms.CodeBadRequest, lms.CodeBusy, constraints.JudgedQueueFull:
	default:
		code = "unspecified"
	}
	return &constraints.CheckOccurrence{
		Provider: scope.Provider, SessionID: scope.SessionID, SessionRef: "sref1_" + scope.Key(), ID: constraints.NewCheckOccurrenceID(),
		Check: constraints.CheckGoalCoverage, Rule: code, Grade: "unknown", Coverage: "unavailable",
		Stage: "post_tool", RuleVersion: strconv.Itoa(revision),
	}
}
