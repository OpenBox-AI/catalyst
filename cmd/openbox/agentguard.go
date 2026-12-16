package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// The CLI refuses, on its own, every command that changes OpenBox's safety
// or a session's memory when it runs inside a governed agent's shell: the
// agent's environment markers (governedSessionMarkers) say so, on every
// path, with or without a terminal. The hook's self-tamper guard denies the
// same commands before they run; this is the second door, for a form the
// hook did not recognise. Neither is proof of a person: an agent can strip
// its environment, which is why a change that weakens OpenBox also needs
// the out-of-band confirmation (oobconfirm.go).

// agentSessionRefusal is the refusal for command inside a governed agent
// session, or nil outside one. As an errorf argument it is also the
// machine-mode error ("governed_session") the app keys on.
func agentSessionRefusal(getenv func(string) string) error {
	if m := governedSessionMarker(getenv); m != "" {
		return &governedSessionError{marker: m}
	}
	return nil
}

// refuseInAgentSession ends command with the refusal inside a governed agent
// session; stop is true when it did.
func (a *app) refuseInAgentSession(command string) (code int, stop bool) {
	if err := agentSessionRefusal(a.getenv); err != nil {
		return a.errorf("`%s`: %v", command, err), true
	}
	return exitOK, false
}

// refuseSafetyChangeInAgentSession refuses a safety change inside a governed
// agent session; ok is false when it did.
func refuseSafetyChangeInAgentSession(route constraints.ProtectedCommandRoute, stderr io.Writer) (ok bool) {
	if route.Effect != constraints.CommandWrite {
		return true
	}
	if err := agentSessionRefusal(os.Getenv); err != nil {
		fmt.Fprintf(stderr, "error: `openbox safety %s`: %v\n", route.Operation, err)
		return false
	}
	return true
}

// constraintIDArg is a session constraint id among a command's arguments.
var constraintIDArg = regexp.MustCompile(`^C-[0-9]+$`)

// guardSessionVerb refuses a session change inside a governed agent session,
// and asks for the out-of-band confirmation before one that releases what
// the session holds the agent to: removing a constraint, releasing the goal
// or replacing one the developer set, an acknowledgement of a block
// (exception or wrong: either suppresses it), or letting the agent continue
// past a question. stop is true when the command must end with code. Once
// the developer confirmed, the command may seal its lasting records
// (approvalsig.SealConfirmed) until release is called; release is never nil.
//
// An acknowledgement and a continue answer change nothing but the records
// they seal, so they are confirmed where those are sealed
// (confirmLastingRecords: on Windows the one window that signs them). A
// removed constraint, a released or replaced goal is written as it is, with
// no record to seal, so it is confirmed before it happens (confirmLasting).
func (a *app) guardSessionVerb(args []string, route constraints.ProtectedCommandRoute) (code int, stop bool, release func()) {
	release = func() {}
	if (route.Operation == "ack-rule" || route.Operation == "review-handoff") && route.HookRead {
		return exitOK, false, release
	}
	if len(args) == 0 || route.Effect == constraints.CommandRead || route.Effect == constraints.CommandUsage {
		return exitOK, false, release
	}
	verb := args[0]
	if len(args) > 1 && (verb == "goal" || verb == "constraint" || verb == "protection") {
		verb += " " + args[1]
	}
	command := "openbox session " + verb
	if code, stop := a.refuseInAgentSession(command); stop {
		return code, true, release
	}
	var reason string
	recordsOnly := false
	switch verb {
	case "constraint remove":
		ids := []string{}
		for _, s := range args[2:] {
			if constraintIDArg.MatchString(s) {
				ids = append(ids, s)
			}
		}
		if len(ids) == 0 {
			return exitOK, false, release // the command itself reports the missing id
		}
		reason = "release session constraint " + strings.Join(ids, ", ") + " that OpenBox holds your agent to"
	case "goal release":
		reason = "release the goal OpenBox holds your agent's session to"
	case "goal set":
		// Restating a goal the prompts gave adds the developer's own
		// words; replacing the goal the developer set releases it.
		sid, _ := sessionFlag(args[2:])
		if r, err := resolveSession(sid, nil); err != nil || !developerGoal(r.state.EffectiveGoal()) {
			return exitOK, false, release // the command itself reports a missing session
		}
		reason = "replace the goal OpenBox holds your agent's session to"
	case "ack":
		_, pos := sessionFlag(args[1:])
		var ids []string
		for len(pos) > 0 && ackIDPattern.MatchString(pos[0]) {
			ids = append(ids, pos[0])
			pos = pos[1:]
		}
		if len(ids) == 0 || len(pos) == 0 {
			return exitOK, false, release
		}
		switch pos[0] {
		case constraints.AckException:
			reason = "let your agent past " + strings.Join(ids, ", ") + " as an exception"
		case constraints.AckWrong:
			reason = "mark " + strings.Join(ids, ", ") + " wrong, which stops OpenBox blocking your agent on it"
		default:
			return exitOK, false, release // the command itself reports the usage
		}
		recordsOnly = true
	case "answer":
		_, pos := splitSessionAnswerArgs(args[1:])
		if len(pos) != 2 || pos[1] != hookflow.AnswerContinue {
			return exitOK, false, release
		}
		reason = "let your agent continue past OpenBox's question " + pos[0]
		recordsOnly = true
	default:
		return exitOK, false, release
	}
	if recordsOnly {
		e, release := confirmLastingRecords(a.stderr, command, reason)
		if e != nil {
			return a.errorf("%v", e), true, release
		}
		return exitOK, false, release
	}
	if ok, code := a.confirmDeveloperLasting(command, reason); !ok {
		return code, true, release
	}
	return exitOK, false, confirmedCommand()
}

// sessionFlag splits a session verb's arguments into its --session value,
// wherever it sits, and the rest. A --session-ref (the app's way to name the
// session) is dropped from the rest too, so it cannot hide the verb's words
// from the confirmation.
func sessionFlag(args []string) (sid string, rest []string) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--session" || a == "-session":
			if i+1 < len(args) {
				i++
				sid = args[i]
			}
		case strings.HasPrefix(a, "--session=") || strings.HasPrefix(a, "-session="):
			_, sid, _ = strings.Cut(a, "=")
		case a == "--session-ref" || a == "-session-ref":
			i++
		case strings.HasPrefix(a, "--session-ref=") || strings.HasPrefix(a, "-session-ref="):
		default:
			rest = append(rest, a)
		}
	}
	return sid, rest
}

// developerGoal reports an active goal the developer set (goal set, or a
// drift answer that restated the task) that no prompt has restated since.
// A goal with no recorded source counts as set, as constraints.GoalOrigin
// and the app label it.
func developerGoal(g constraints.Goal) bool {
	return g.Source != constraints.SourceExtracted && g.Text != "" && g.Status == constraints.GoalActive
}
