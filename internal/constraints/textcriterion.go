package constraints

import (
	"context"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Results of a text-criterion judgement. A judged result never blocks: a
// "breaks" asks the developer, and "unsure" (including every failure to get
// an answer) allows the call and is recorded.
const (
	TextOK     = "ok"
	TextBreaks = "breaks"
	TextUnsure = "unsure"
)

// maxCriterionActionBytes caps the action summary put to the judge.
const maxCriterionActionBytes = 4 << 10

// TextVerdict is one text-criterion judgement: the result, the model's
// one-sentence reason, and a reason code when no verdict was reached.
type TextVerdict struct {
	Result string
	Reason string
	Code   string
}

// JudgeTextCriterion asks the on-device judge whether one action breaks a
// rule written as plain text. The criterion goes to the judge verbatim; the
// action is a short summary (tool, target, redacted diff or command), cut to
// a bound. It never returns an error: no helper, a timeout or an
// unparseable answer is unsure with a code.
func JudgeTextCriterion(ctx context.Context, cl *lms.Client, s State, criterion, action string) TextVerdict {
	if cl == nil {
		return TextVerdict{Result: TextUnsure, Code: JudgedNoHelper}
	}
	if len(action) > maxCriterionActionBytes {
		action = strings.ToValidUTF8(action[:maxCriterionActionBytes], "")
	}
	p := lms.JudgePayload{Family: lms.FamilyTextCriterion, RuleText: criterion, Hunk: action}
	ctx, cancel := context.WithTimeout(ctx, JudgeDeadline)
	defer cancel()
	res, err := cl.Do(ctx, LMSSession(s), lms.OpJudge, p)
	if err != nil {
		return TextVerdict{Result: TextUnsure, Code: judgeErrorCode(err)}
	}
	var out lms.JudgeResult
	if err := res.Decode(&out); err != nil {
		return TextVerdict{Result: TextUnsure, Code: JudgedUnparseable}
	}
	switch out.Verdict {
	case "FAIL":
		return TextVerdict{Result: TextBreaks, Reason: out.Reason, Code: JudgedFail}
	case "PASS":
		return TextVerdict{Result: TextOK, Reason: out.Reason, Code: JudgedPass}
	case "UNSURE":
		return TextVerdict{Result: TextUnsure, Reason: out.Reason, Code: JudgedUnsure}
	}
	return TextVerdict{Result: TextUnsure, Code: JudgedUnparseable}
}
