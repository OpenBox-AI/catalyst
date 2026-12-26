package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

var desktopDriftID = regexp.MustCompile(`^D-[0-9A-F]{16}$`)

var errDriftApprovalChanged = errors.New("the drift review changed while confirmation was open")

// runSessionDriftAllowOnce is the main-window's narrow approval route. The
// signed macOS helper authenticates the developer before the state is locked
// and rechecked; the stored grant still belongs to one exact action and is
// consumed by its next retry in the hook.
func (a *app) runSessionDriftAllowOnce(args []string) int {
	const name = "openbox session drift allow-once"
	fs := a.newFlagSet(name)
	ref := fs.String("session-ref", "", "the opaque composite session reference")
	revision := fs.String("goal-revision", "", "the goal revision shown with the review")
	decisionReason := fs.String("reason", "", "why the developer approved")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 || !desktopDriftID.MatchString(fs.Arg(0)) || !sessionRefPattern.MatchString(*ref) {
		return a.errorf("usage: %s <D-id> --session-ref <ref> --goal-revision <n>", name)
	}
	wantRevision, err := strconv.Atoi(*revision)
	if err != nil || wantRevision < 1 {
		return a.errorf("--goal-revision must be a positive integer")
	}

	r, err := resolveWritableSession("", *ref)
	if err != nil {
		return a.errorf("%v", err)
	}
	rationale, err := desktopDecisionRationale(fs, *decisionReason, r.tool)
	if err != nil {
		return a.errorf("%v", err)
	}
	questionID := fs.Arg(0)
	pending, ok := currentDriftQuestion(r.state, questionID, wantRevision)
	if !ok {
		return a.errorf("%v", &machineInputError{code: "already_resolved", exit: exitError, fields: map[string]any{"id": questionID},
			message: fmt.Sprintf("this paused action is no longer open for goal revision %d", wantRevision)})
	}
	reason := driftApprovalReason(r.state, pending)
	if lmsGOOS == "windows" {
		if e := confirmLasting(a.stderr, name, reason); e != nil {
			return a.errorf("%v", e)
		}
	} else if err := confirmOutOfBand(a.stderr, reason); err != nil {
		return a.errorf("%v", driftApprovalError(name, err))
	}
	// The developer confirmed: the answer's record may be sealed, lasting
	// or not, for this command alone.
	defer confirmedCommand()()

	var resolution constraints.DriftResolution
	_, err = constraints.Update(r.scope(), func(s *constraints.State) error {
		current, ok := currentDriftQuestion(*s, questionID, wantRevision)
		if !ok || current.Result.ActionKey != pending.Result.ActionKey {
			return errDriftApprovalChanged
		}
		resolution = constraints.ResolveDrift(s, constraints.DriftReply{
			SessionID: s.SessionID, QuestionID: questionID, ExplicitID: true,
			GoalRevision: wantRevision, Form: constraints.DriftAckOnce,
			Reason: "Allowed once in the OpenBox app", DecisionRationale: rationale,
		})
		if resolution.Status == constraints.DriftNotSigned {
			return errors.New(strings.TrimPrefix(resolution.Line, "OpenBox: "))
		}
		if resolution.Status != constraints.DriftApplied {
			return errors.New("this paused action could not be approved; review the current question before trying again")
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errDriftApprovalChanged) {
			return a.errorf("%v", &machineInputError{code: "question_changed", exit: exitError, fields: map[string]any{"id": questionID},
				message: "this paused action changed while you were confirming it; review the current question before trying again"})
		}
		return a.errorf("%v", err)
	}
	usageanalytics.DecisionResolved()
	a.setResult("id", questionID)
	a.setResult("answer", constraints.DriftAckOnce)
	fmt.Fprintln(a.stdout, resolution.Line)
	return exitOK
}

func currentDriftQuestion(s constraints.State, id string, revision int) (constraints.DriftPending, bool) {
	if s.SealedAt.IsZero() && s.Recovery == nil && s.EffectiveGoal().Revision == revision {
		for _, pending := range constraints.PendingDriftQuestions(s) {
			if pending.ID == id && pending.Result.GoalRevision == revision && pending.Result.ActionKey != "" {
				return pending, true
			}
		}
	}
	return constraints.DriftPending{}, false
}

// driftApprovalReason is the confirmation prompt's reason. It fits the
// prompt's 280-rune room: identity and paths come first, and the free text
// (question and goal) gets what is left.
func driftApprovalReason(s constraints.State, pending constraints.DriftPending) string {
	paths := pending.Paths()
	for i := range paths {
		paths[i] = boundedApprovalPath(paths[i], 28)
	}
	if len(paths) > 2 {
		paths = append(paths[:2], fmt.Sprintf("+%d more", len(paths)-2))
	}
	project := filepath.Base(s.ProjectRoot)
	action := ""
	if pending.Sequence > 0 {
		action = fmt.Sprintf(" Action: #%d.", pending.Sequence)
	}
	return fmt.Sprintf("Allow this exact call for the rest of the session. Paths: %s. Project: %s. Session: %s.%s Question: %s. Goal: %s.",
		strings.Join(paths, ", "), boundedApprovalText(project, 20), boundedApprovalText(s.SessionID, 20),
		action, boundedApprovalText(pending.Question, 29), boundedApprovalText(s.EffectiveGoal().Text, 29))
}

func boundedApprovalText(value string, limit int) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit-1]) + "…"
}

func boundedApprovalPath(value string, limit int) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= limit {
		return string(runes)
	}
	return "…" + string(runes[len(runes)-limit+1:])
}

func driftApprovalError(_ string, err error) error {
	switch {
	case errors.Is(err, errNotConfirmed):
		return &machineInputError{code: "not_confirmed", exit: exitError,
			message: "This action was not confirmed in the macOS prompt; nothing was changed"}
	default:
		return &machineInputError{code: "confirm_unavailable", exit: exitError,
			message: fmt.Sprintf("OpenBox could not open its signed macOS confirmation prompt: %v; nothing was changed", err)}
	}
}
