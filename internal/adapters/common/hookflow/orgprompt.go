package hookflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// OrgAck consumes a developer's acknowledgement of an org finding ("ack O-1
// exception: ...") from their typed prompt: the reply goes to Core's
// acknowledgement endpoint and the prompt never reaches the model. Callers
// pass only prompts the developer typed. runID is the wire run_id, the
// session Core scoped the finding to.
func OrgAck(ctx context.Context, stdout io.Writer, logger *log.Logger, c OutputContract, ev Evaluator, gate *OrgGate, runID, prompt string) bool {
	if gate == nil {
		return false
	}
	reply, ok := orgconstraints.ParseReply(prompt)
	if !ok {
		return false
	}
	text := orgAckLine(ctx, logger, ev, gate, runID, prompt, reply)
	application := ApplyResult{Refused: true, WriteState: "aborted"}
	defer func() {
		TraceActivityFrom(ctx).ForEvaluation(gate.Scope).AppliedGovernance("consumed", "org_ack", application)
	}()
	line, applied := c.Render(promptDecisionBlock, text, nil)
	if len(line) == 0 {
		application.WriteState = "empty"
		return false
	}
	n, err := stdout.Write(append(line, '\n'))
	application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, n, err)
	if err != nil {
		logger.Printf("org constraints: write acknowledgement result: %v", err)
		return n > 0
	}
	application.Decision, application.Emitted = applied, true
	trace.Emit(trace.Record{SessionID: gate.Scope.SessionID, Stage: trace.StageGateVerdict, Outcome: "org_ack",
		Detail: map[string]any{"handles": reply.Handles, "type": reply.Type}})
	return true
}

func orgAckLine(ctx context.Context, logger *log.Logger, ev Evaluator, gate *OrgGate, runID, prompt string, reply orgconstraints.Reply) string {
	ack := gate.Ack
	if ack == nil {
		cl, err := ev.buildClient(logger)
		if err != nil {
			return "OpenBox: the acknowledgement could not be sent (" + err.Error() + "); nothing was recorded"
		}
		var ok bool
		if ack, ok = cl.(orgconstraints.Acknowledger); !ok {
			return "OpenBox: this client cannot send org acknowledgements; nothing was recorded"
		}
	}
	line, err := submitOrgAck(ctx, logger, gate.Store, gate.Scope, runID, ack, reply, gate.standalone(), gate.now())
	if nc, ok := needsConfirmation(err); ok {
		// A suppression on this machine is lasting: nothing was recorded,
		// and the developer confirms it outside the chat.
		return requestConfirmation(logger, ConfirmRequest{Kind: ConfirmOrg, Scope: gate.Scope, RunID: runID, Prompt: prompt}, nc)
	}
	return line
}

// submitOrgAck sends one reply and returns the line shown for it, with an
// error when nothing was recorded.
func submitOrgAck(ctx context.Context, logger *log.Logger, store orgconstraints.Store, scope constraints.Scope, runID string,
	ack orgconstraints.Acknowledger, reply orgconstraints.Reply, standalone bool, now time.Time) (string, error) {
	redactor := decision.NewRedactor()
	out, err := orgconstraints.Submit(ctx, store, scope, runID, ack, reply,
		func(s string) string { return RedactText(redactor, s) }, now)
	var refusal *client.AckRefusal
	switch {
	case errors.Is(err, orgconstraints.ErrUnknownHandle):
		return "OpenBox: " + err.Error() + " (this session never showed it); nothing was recorded", err
	case errors.As(err, &refusal) && standalone:
		return "OpenBox: the acknowledgement was refused (" + refusal.Code + "); nothing was recorded", err
	case errors.As(err, &refusal):
		return "OpenBox: your organization refused the acknowledgement (" + refusal.Code + "); nothing was recorded", err
	case errors.Is(err, approvalsig.ErrNeedsConfirmation):
		return "OpenBox: the acknowledgement needs your confirmation outside the chat; nothing was recorded", err
	case err != nil:
		logger.Printf("org constraints: acknowledge: %v", err)
		return "OpenBox: the acknowledgement could not be recorded (" + err.Error() + "); try again", err
	}
	return out.Line() + selfApprovalNote(ack, out), nil
}

// ErrOrgAckNotLocal is AcknowledgeOrg's answer outside standalone mode: an
// organization's rule is acknowledged through its server, from the agent's
// chat.
var ErrOrgAckNotLocal = errors.New("rule blocks (O-n) from your organization are answered in the agent's chat: ack O-n exception|wrong: <reason>")

// AcknowledgeOrg answers rule blocks (O-n) a session showed, from the
// developer's terminal or the app, the way an `ack O-n exception: ...` reply
// in the agent's chat does. Standalone only: the reply goes to the local
// acknowledgement store, under the run the findings were recorded for.
func AcknowledgeOrg(ctx context.Context, logger *log.Logger, scope constraints.Scope, tool string, handles []string, kind, reason string) (string, error) {
	if !devconfig.Standalone() {
		return "", ErrOrgAckNotLocal
	}
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	store, err := orgconstraints.StoreFor(tool)
	if err != nil {
		return "", err
	}
	days := devconfig.RetentionDays()
	ack := localcore.OpenAckStore(home, time.Duration(days)*24*time.Hour)
	st := store.Load(scope)
	runID := ""
	for _, name := range handles {
		h, ok := st.Handles[name]
		if !ok {
			return "", fmt.Errorf("%w %s (this session never showed it)", orgconstraints.ErrUnknownHandle, name)
		}
		sid, ok := ack.FindingSession(h.FindingID)
		if !ok {
			return "", fmt.Errorf("%s is no longer on this machine (findings are kept for %d days)", name, days)
		}
		if runID != "" && sid != runID {
			return "", fmt.Errorf("%s belongs to another run of this session; answer it on its own", name)
		}
		runID = sid
	}
	reply := orgconstraints.Reply{Handles: handles, Type: kind, Reason: reason, Channel: "cli"}
	line, err := submitOrgAck(ctx, logger, store, scope, runID, ack, reply, true, time.Now())
	if _, ok := needsConfirmation(err); ok {
		return "", err
	}
	if err != nil {
		return "", errors.New(strings.TrimPrefix(line, "OpenBox: "))
	}
	return line, nil
}

// selfApprovalNote says so when a reply resolved a rule that asks for an
// approval: in standalone mode there is no second person, so the developer's
// own acknowledgement is the approval.
func selfApprovalNote(ack orgconstraints.Acknowledger, out orgconstraints.Outcome) string {
	st, ok := ack.(*localcore.AckStore)
	if !ok {
		return ""
	}
	var names []string
	for i, a := range out.Response.Acknowledgements {
		if a.Grant != "none" && st.SelfApproved(a.FindingID) && i < len(out.Handles) {
			names = append(names, out.Handles[i])
		}
	}
	if len(names) == 0 {
		return ""
	}
	return " " + strings.Join(names, ", ") + " asked for an approval; with no second person in standalone mode, your acknowledgement is the approval."
}

// jiraReadTool recognizes a Jira issue read through an MCP server.
var jiraReadTool = regexp.MustCompile(`(?i)^mcp__.*(atlassian|jira).*__(getjiraissue|get_issue|jira_get_issue|getissue)$`)

var issueKeyRe = regexp.MustCompile(`\b[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}\b`)

// OrgPostTool records, after a tool ran, what the sequence check needs: a
// change this session made (only a call that changed a file), and a
// successful read of a referenced Jira issue (only a completed call whose
// result is not an error). An attempted, denied or failed call proves
// nothing and is never recorded.
func OrgPostTool(ctx context.Context, logger *log.Logger, gate *OrgGate, toolName string, input, response json.RawMessage, failed bool) {
	if gate == nil || failed {
		return
	}
	if jiraReadTool.MatchString(toolName) {
		if gate.ToolOutcomeUnknown {
			return // success cannot be observed on this host
		}
		if key := issueKeyRe.FindString(string(input)); key != "" && !responseIsError(response) {
			if err := gate.Store.NoteTicket(ctx, gate.Scope, key, true); err != nil {
				logger.Printf("org constraints: note ticket read: %v", err)
			}
		}
		return
	}
	// A write to a remote MCP server changes nothing in the repository, so
	// it must not count as the first change a sequence rule waits for.
	if changes, _ := normaliseCall(gate.Scope, gate.Cwd, toolName, input); len(changes) > 0 {
		if err := gate.Store.NoteMutation(ctx, gate.Scope); err != nil {
			logger.Printf("org constraints: note change: %v", err)
		}
	}
}

// OrgPromptTicket records a ticket key the developer's prompt references.
func OrgPromptTicket(ctx context.Context, gate *OrgGate, prompt string) {
	if gate == nil {
		return
	}
	if key := issueKeyRe.FindString(prompt); key != "" {
		_ = gate.Store.NoteTicket(ctx, gate.Scope, key, false)
	}
}

func responseIsError(raw json.RawMessage) bool {
	var r struct {
		IsError bool `json:"isError"`
		Error   any  `json:"error"`
	}
	if json.Unmarshal(raw, &r) == nil && (r.IsError || r.Error != nil) {
		return true
	}
	return strings.Contains(strings.ToLower(string(raw)), `"iserror":true`)
}

// orgAckTimeout bounds the acknowledgement round trip in a prompt hook.
const orgAckTimeout = 8 * time.Second

// OrgContext is the session-start block of the organization's authored rules
// for this checkout's repo, from the pack (fetched within the hook's own
// deadline when the cached one is not valid); "" when org mode is off or no
// pack is available, in which case nothing is injected and nothing fails.
// In standalone mode the block is the developer's own rules, and a rule file
// that does not parse is named in a one-line notice instead.
//
// query is what shared context is ranked against (the session's local goal
// when there is one); shared context is quoted data, never an instruction.
func OrgContext(ctx context.Context, logger *log.Logger, ev Evaluator, gate *OrgGate, query string) string {
	if gate == nil {
		return ""
	}
	repo := gate.repo()
	if repo == "" {
		return ""
	}
	src := gate.Source
	if src == nil {
		cl, err := ev.buildClient(logger)
		if err != nil {
			return ""
		}
		var ok bool
		if src, ok = cl.(orgconstraints.Source); !ok {
			return ""
		}
	}
	p, err := gate.currentPack(ctx, logger, src, repo, gate.ticket(), false)
	if err != nil {
		if broken := gate.brokenRules(err, repo); broken != "" {
			return "OpenBox: " + broken
		}
		return ""
	}
	pack := p.Pack
	if _, local := src.(localcore.FileSource); local && localConstraintsOn() {
		// Only a tracked turn can deliver its first-change reminders later.
		// Resolve choices against the same rule revisions the block will render.
		classes := newCatalystClasses(PerCallInput{Rules: pack.Rules, ruleCheckout: gate.Scope.Checkout}, constraints.State{})
		deferred := make(map[string]bool)
		for _, rule := range effectiveActiveRules(pack.Rules, constraints.State{}, false) {
			if rule.Method == constraints.MethodJudged && classes.of(rule).moment == "first_change" {
				deferred[rule.UID] = true
			}
		}
		if len(deferred) > 0 {
			pack.Rules = slices.DeleteFunc(slices.Clone(pack.Rules), func(rule orgconstraints.Rule) bool {
				return deferred[rule.RuleUID]
			})
		}
	}
	block := orgconstraints.ContextBlock(&pack, query, gate.wording())
	if fs, ok := src.(localcore.FileSource); ok {
		var lines []string
		for _, r := range fs.Unchecked(repo) {
			lines = append(lines, "- ["+r.Label+"] "+strings.Join(strings.Fields(r.Instruction), " "))
		}
		if len(lines) > 0 {
			unchecked := "Rules for " + repo + " not checked yet (OpenBox has not compiled them, so it cannot check them; follow them anyway):\n" +
				TruncateBytes(strings.Join(lines, "\n"), 4000)
			activity := TraceActivityFrom(ctx)
			block = JoinNotes(block, activity.DeliverAgentNotices(AgentNotice{Kind: NoticeGap, Source: "rule", Ref: "rules-not-checked", Reason: unchecked, ReasonCode: "rules_not_checked"}))
		}
	}
	return block
}
