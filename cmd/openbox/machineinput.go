package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
)

// Machine mode is how the desktop app runs a verb that would otherwise talk to
// a person: `auth`, `init` and `uninstall` with --json. Answers arrive as one
// JSON object on stdin, progress and the outcome leave as NDJSON events on
// stdout (internal/cli/machine), and every human line goes to stderr. Exactly
// one result or error event ends a run.

// machineVerbs are the verbs whose --json means the event stream. Every other
// verb's --json prints its own single document and is left alone.
var machineVerbs = []string{"auth", "init", "uninstall", "admin-apply", "admin-finalize", adminHooksPlanCommand, "relay", "analytics", protectionCommand}

// maxMachineInput bounds the stdin answer object.
const maxMachineInput = 64 << 10

// machineInput is every answer a machine-mode verb can be given. A nil field
// was not supplied, which is not the same as an empty one: an empty string
// keeps the current value, as Enter does at a terminal.
type machineInput struct {
	BackendURL   *string `json:"backend_url"`
	CoreURL      *string `json:"core_url"`
	Organization *string `json:"organization"`
	// Confirm answers the one yes/no question a verb asks; absent is no.
	Confirm bool `json:"confirm"`
}

// readMachineInput reads one JSON object from r. Empty input is no answers;
// unknown fields, trailing data and anything over maxMachineInput are refused,
// so a misspelt key is an error rather than a silently unanswered prompt.
func readMachineInput(r io.Reader) (machineInput, error) {
	var in machineInput
	if r == nil {
		return in, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxMachineInput+1))
	if err != nil {
		return in, fmt.Errorf("read the answers on stdin: %w", err)
	}
	if len(raw) > maxMachineInput {
		return in, fmt.Errorf("the answers on stdin exceed %d bytes", maxMachineInput)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return in, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return machineInput{}, fmt.Errorf("the answers on stdin are not one JSON object: %w", err)
	}
	if dec.More() {
		return machineInput{}, errors.New("the answers on stdin hold more than one JSON object")
	}
	return in, nil
}

// machineInputError is a machine-mode failure with a stable code the app
// keys on. errorf recognises it among its arguments and ends the run with
// this code instead of the generic one.
type machineInputError struct {
	code    string
	message string
	fields  map[string]any
	exit    int
}

func (e *machineInputError) Error() string { return e.message }

func missingAnswer(key prompt.Key) error {
	return &machineInputError{code: "missing_input", exit: exitUsage, fields: map[string]any{"key": string(key)},
		message: fmt.Sprintf("no answer for %q on stdin", key)}
}

// governedSessionMarkers are the variables an agent's own shell carries into
// every process it starts. Wider than attestProvider's markers, which must
// route a commit to one tool: here any sign of a governed session refuses.
var governedSessionMarkers = []string{
	obgit.EnvCodexThreadID, "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT",
	"CLAUDE_CODE_TOOL_USE_ID", obgit.EnvMuseToolUseID,
	obgit.EnvSession, obgit.EnvSessionFile,
}

// governedSessionMarker names the first governed-session variable set, or "".
func governedSessionMarker(getenv func(string) string) string {
	if getenv == nil {
		return ""
	}
	for _, m := range governedSessionMarkers {
		if getenv(m) != "" {
			return m
		}
	}
	return ""
}

// machinePrompt is newPrompt in machine mode. A terminal used to be what kept
// a governed agent from answering these prompts, since an agent's shell has
// none; without one, the agent's own environment markers are that check. It
// is the same kind of friction, not proof of a person: the hook's self-tamper
// guard denies these commands outright, and both yield to an agent that
// deliberately strips its environment, which the same-user threat model
// already accepts. The error also reads as "no terminal", so a step that
// merely offers a prompt (adopting an agent) carries on without one.
func (a *app) machinePrompt() (prompt.Prompter, error) {
	if m := governedSessionMarker(a.getenv); m != "" {
		return nil, &governedSessionError{marker: m}
	}
	if a.machineIn == nil {
		in, err := readMachineInput(a.stdin)
		if err != nil {
			return nil, &machineInputError{code: "bad_input", exit: exitUsage, message: err.Error()}
		}
		a.machineIn = &in
	}
	return &machinePrompter{in: *a.machineIn, out: a.stderr}, nil
}

// governedSessionError refuses a machine-mode prompt inside an agent session.
type governedSessionError struct{ marker string }

func (e *governedSessionError) Error() string {
	return fmt.Sprintf("this cannot run inside a governed agent session (%s is set); "+
		"only you can run it, from the OpenBox app or your own terminal", e.marker)
}

func (e *governedSessionError) Is(target error) bool { return target == prompt.ErrNotATerminal }

func (e *governedSessionError) machineError() *machineInputError {
	return &machineInputError{code: "governed_session", exit: exitError, message: e.Error(),
		fields: map[string]any{"marker": e.marker}}
}

// machinePrompter answers prompts from machineInput by key and never echoes an
// answer.
type machinePrompter struct {
	in  machineInput
	out io.Writer
}

func (p *machinePrompter) Line(key prompt.Key, _, current string) (string, error) {
	var v *string
	switch key {
	case prompt.KeyBackendURL:
		v = p.in.BackendURL
	case prompt.KeyCoreURL:
		v = p.in.CoreURL
	case prompt.KeyOrganization:
		v = p.in.Organization
	}
	if v == nil {
		return "", missingAnswer(key)
	}
	if strings.TrimSpace(*v) == "" {
		return current, nil
	}
	return *v, nil
}

// Secret has no machine answer: no secret the app sends travels through a
// prompt.
func (p *machinePrompter) Secret(key prompt.Key, _ string, _ bool) (string, error) {
	return "", missingAnswer(key)
}

// Confirm answers only the verb's own question; any other question, such as
// adopting an agent, is a no, the answer a stray Enter gives at a terminal.
func (p *machinePrompter) Confirm(key prompt.Key, _ string, _ bool) (bool, error) {
	return key == prompt.KeyConfirm && p.in.Confirm, nil
}

func (p *machinePrompter) Printf(format string, args ...any) { fmt.Fprintf(p.out, format, args...) }

// enterMachineMode points every human writer at stderr and gives the event
// writer the real stdout.
func (a *app) enterMachineMode() {
	a.machine = true
	a.mw = machine.NewWriter(a.stdout)
	a.stdout = a.stderr
	a.resultFields = map[string]any{}
}

// machineArgs reports whether args (verb first) run in machine mode, and
// returns them without --json, which no verb's flag set declares.
func machineArgs(args []string) ([]string, bool) {
	if len(args) == 0 || !machine.Enabled(args[1:]) {
		return args, false
	}
	lmsMachine := len(args) >= 2 && args[0] == "lms" && (args[1] == "migrate" || args[1] == "login")
	if !slices.Contains(machineVerbs, args[0]) && !sessionChange(args) && !lmsMachine {
		return args, false
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a != "--json" && a != "-json" {
			out = append(out, a)
		}
	}
	return out, true
}

// event writes one machine-mode event; a no-op at a terminal.
func (a *app) event(name string, fields map[string]any) {
	if !a.machine {
		return
	}
	if err := a.mw.Event(name, fields); err != nil {
		fmt.Fprintf(a.stderr, "warning: %v\n", err)
	}
}

// step reports one install or removal step to the app.
func (a *app) step(name, status, detail string, extra map[string]any) {
	fields := map[string]any{"name": name, "status": status}
	if detail != "" {
		fields["detail"] = detail
	}
	for k, v := range extra {
		fields[k] = v
	}
	a.event("step", fields)
}

// rowStep is a.row's machine-mode event: every labelled report row is a step.
// A row that starts NOT reports something that did not happen.
func (a *app) rowStep(label, text string) { a.rowStepWith(label, text, nil) }

// rowStepWith is rowStep with extra step fields (an uninstall row's item, kind and outcome).
func (a *app) rowStepWith(label, text string, extra map[string]any) {
	if !a.machine || label == "" {
		return
	}
	if o := a.nextRowStep; o != nil {
		a.nextRowStep = nil
		fields := extra
		if len(o.fields) > 0 {
			fields = map[string]any{}
			for k, v := range extra {
				fields[k] = v
			}
			for k, v := range o.fields {
				fields[k] = v
			}
		}
		a.step(label, o.status, text, fields)
		return
	}
	status := "done"
	switch {
	case strings.HasPrefix(label, "NOT "), strings.HasPrefix(text, "NOT "):
		status = "failed"
	case label == "skipped":
		status = "skipped"
	}
	a.step(label, status, text, extra)
}

// rowStepOverride sets the status of the next labelled row's step.
type rowStepOverride struct {
	status string
	fields map[string]any
}

// followUp records something the developer still has to do after this run.
func (a *app) followUp(kind, message string, extra map[string]any) {
	if !a.machine {
		return
	}
	f := map[string]any{"kind": kind, "message": message}
	for k, v := range extra {
		f[k] = v
	}
	list, _ := a.resultFields["follow_up"].([]map[string]any)
	a.resultFields["follow_up"] = append(list, f)
}

// recordMachineError keeps the first machine-mode error among args, which
// finishMachine reports in place of the generic failure.
func (a *app) recordMachineError(args []any) {
	if !a.machine || a.machineFail != nil {
		return
	}
	for _, v := range args {
		err, ok := v.(error)
		if !ok {
			continue
		}
		var gs *governedSessionError
		if errors.As(err, &gs) {
			a.machineFail = gs.machineError()
			return
		}
		var mie *machineInputError
		if errors.As(err, &mie) {
			a.machineFail = mie
			return
		}
	}
}

// finishMachine ends a machine-mode run with exactly one result or error
// event, and returns the exit code the run ends with.
func (a *app) finishMachine(code int) int {
	if !a.machine {
		return code
	}
	if f := a.machineFail; f != nil {
		if err := a.mw.Error(f.code, f.message, f.fields); err != nil {
			fmt.Fprintf(a.stderr, "warning: %v\n", err)
		}
		return f.exit
	}
	if code == exitOK {
		if err := a.mw.Result(true, a.resultFields); err != nil {
			fmt.Fprintf(a.stderr, "warning: %v\n", err)
		}
		return code
	}
	message := a.lastError
	if message == "" {
		message = fmt.Sprintf("the command failed (exit %d); see the steps above", code)
	}
	if err := a.mw.Error("failed", message, map[string]any{"exit_code": code}); err != nil {
		fmt.Fprintf(a.stderr, "warning: %v\n", err)
	}
	return code
}

// setResult sets one field of the closing result event; a no-op at a
// terminal.
func (a *app) setResult(key string, v any) {
	if a.machine {
		a.resultFields[key] = v
	}
}

// sessionChange reports a `session` subcommand that changes a session: in
// machine mode it ends with the session's view instead of a line of text.
func sessionChange(args []string) bool {
	if len(args) > 2 && args[0] == "session" && args[1] == "protection" {
		return args[2] == "set" || args[2] == "remove"
	}
	return len(args) > 1 && args[0] == "session" &&
		slices.Contains([]string{"workspace-interaction", "goal", "constraint", "ack", "answer", "drift", "recover", "review-handoff", "recheck-handoff", "dismiss-handoff", "return-handoff", "authorize-handoff"}, args[1])
}
