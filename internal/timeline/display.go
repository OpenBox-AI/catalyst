package timeline

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Byte caps for the developer's and Claude's words as the list shows them. A
// prompt, message or reply the list cut says so (truncated), so a reader can
// open its activity for the full stored text.
const (
	promptTextBytes   = 2048
	goalTextBytes     = 1024
	messageTextBytes  = 1024
	replyTextBytes    = 2048
	questionTextBytes = 512
	argsTextBytes     = 512
	titleTextBytes    = 256
	labelValueBytes   = 1024
	// maxMessageEntries bounds the narration one turn carries; the earliest
	// messages are kept, replies and OpenBox's own entries always are. The
	// turn group counts the messages it dropped (omitted_messages).
	maxMessageEntries = 50
)

// textCaps names the captured content the list keeps as text, and how much.
var textCaps = map[string]int{
	"prompt":                  promptTextBytes,
	"goal":                    goalTextBytes,
	"output":                  replyTextBytes,
	trace.ContentMessage:      messageTextBytes,
	trace.ContentQuestion:     questionTextBytes,
	trace.ContentCommandArgs:  argsTextBytes,
	trace.ContentSessionTitle: titleTextBytes,
}

var labelKeys = []string{
	trace.LabelHook, trace.LabelSessionSource, trace.LabelTrigger, trace.LabelSettingsFile,
	trace.LabelConfigSource, trace.LabelMemoryType, trace.LabelLoadReason, trace.LabelCommandName,
	trace.LabelPromptID, trace.LabelReviewOutcome, trace.LabelReviewReason, trace.LabelReviewFlagged,
}

// What one activity contributes to the list document.
const (
	roleItem            = "item"             // an action: a list line with a status
	roleMarker          = "marker"           // a session event placed between turns
	roleHidden          = "hidden"           // noise the list never shows
	roleInstructionFile = "instruction_file" // an instruction file loaded at session start
	rolePrompt          = "prompt"
	roleGoal            = "goal"
	roleExpansion       = "expansion" // a slash command's expansion of the prompt
	roleMessage         = "message"
	roleReply           = "reply"
	roleStop            = "stop"
	roleCouldNotReview  = "could_not_review"
)

// bookkeepingStages are the records a hook invocation writes about itself
// beside its main activity record. Their kind can differ from the main
// record's (PreCompact's say lifecycle, its main record observation), so on
// their own they would repeat that invocation as a second line.
var bookkeepingStages = []string{"hook.in", "hook.out", "activity.scope", "activity.observed", "activity.session"}

// Statuses that put an item under "Needs attention".
var attentionStatuses = []string{"halted", "block_not_applied", "conflicting", "blocked", "held", "failed", "warning", "unknown", "denied", "snapshotted"}

// isLine says whether an activity is a list line: an action, a marker, or a
// prompt OpenBox did not simply allow (a blocked or held prompt is a decision
// the list must show, beyond its place as the turn's prompt).
func isLine(a *Activity) bool {
	switch a.role {
	case roleItem, roleMarker:
		return true
	case rolePrompt:
		return slices.Contains(attentionStatuses, a.Item.Status)
	}
	return false
}

func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
}

// cleanText is how untrusted text is shown beside OpenBox's own words, the
// same rule the local constraints apply: control, format (bidi included),
// line and paragraph separators become spaces (joiners stay), whitespace
// collapses, and the result is cut at a rune boundary within limit bytes.
func cleanText(s string, limit int) string {
	out, _ := cleanTextCut(s, limit)
	return out
}

// DecisionReasonPreview applies the timeline's local text-display boundary to
// a captured decision reason.
func DecisionReasonPreview(reason string) string {
	return cleanText(reason, questionTextBytes)
}

// cleanTextCut is cleanText that also says whether the limit cut any of s.
func cleanTextCut(s string, limit int) (string, bool) {
	// Cleaning only shortens text, so a bounded head is all it ever needs to
	// read; a full-size body (detail mode) is not scanned end to end.
	s, headCut := clipped(s, 4*limit+64)
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '‌' || r == '‍':
			return r
		case unsafeRune(r):
			return ' '
		}
		return r
	}, s)
	out, tailCut := clipped(strings.Join(strings.Fields(s), " "), limit)
	return out, headCut || tailCut
}

// clipped is clip that also says whether it cut anything.
func clipped(s string, limit int) (string, bool) {
	out := clip(s, limit)
	return out, len(out) < len(s)
}

// proseNames are the content names shown as Claude's prose (message and
// reply): their line breaks are kept so its Markdown renders.
var proseNames = map[string]bool{"output": true, trace.ContentMessage: true}

// cleanProse is cleanText for prose: line breaks and tabs stay, CRLF and CR
// become "\n"; every other control, format (bidi included), line or paragraph
// separator character becomes a space. Each line keeps its indentation, loses
// trailing space, and has inner runs of spaces collapsed; more than one blank
// line in a row becomes one. The result is cut at a rune boundary, and the
// second result says whether the limit cut any of s.
func cleanProse(s string, limit int) (string, bool) {
	s, headCut := clipped(s, 4*limit+64)
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	if !plainText(s) {
		s = strings.Map(func(r rune) rune {
			switch {
			case r == '\n' || r == '\t' || r == '‌' || r == '‍':
				return r
			case unsafeRune(r):
				return ' '
			}
			return r
		}, s)
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := false
	for _, line := range lines {
		body := strings.TrimLeft(line, " ")
		indent := line[:len(line)-len(body)]
		body = strings.TrimRight(body, " \t")
		for strings.Contains(body, "  ") {
			body = strings.ReplaceAll(body, "  ", " ")
		}
		if body == "" {
			if blank || len(out) == 0 {
				continue
			}
			blank = true
			out = append(out, "")
			continue
		}
		blank = false
		out = append(out, indent+body)
	}
	text, tailCut := clipped(strings.TrimRight(strings.Join(out, "\n"), "\n"), limit)
	return text, headCut || tailCut
}

// plainText reports text of printable ASCII, tabs and line breaks alone, which
// is most of what is recorded and holds nothing to replace.
func plainText(s string) bool {
	for i := range len(s) {
		if b := s[i]; (b < ' ' || b > '~') && b != '\n' && b != '\t' {
			return false
		}
	}
	return true
}

// cleanLabels keeps only the allowlisted structural labels. A value with any
// control or format character is not a structural fact and is dropped whole.
func cleanLabels(in map[string]string) map[string]string {
	var out map[string]string
	for _, k := range labelKeys {
		v := in[k]
		if v == "" || len(v) > labelValueBytes || !utf8.ValidString(v) || strings.IndexFunc(v, unsafeRune) >= 0 {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out
}

// decisionKind folds a verdict or applied decision into the kinds the
// desktop distinguishes.
func decisionKind(value string) string {
	switch v := strings.ToLower(value); v {
	case "deny", "block":
		return "block"
	case "notify", "constrain", "remind", "warn":
		return "warn"
	case "require_approval", "ask", "hold":
		return "hold"
	case "allow", "halt", "review", "consumed":
		return v
	case notChecked:
		// A check that could not decide: a silent note, never an
		// interruption, so it is neither a warning nor an unknown decision.
		return notChecked
	}
	return "unknown"
}

// notChecked is the verdict, decision kind and status of a silent note.
const notChecked = "not_checked"

// status is the one mark an item carries, first match wins. An item with no
// decision carries no OpenBox status; only facts that do not need a decision
// still show: a denial the agent itself made (deniedByAgent: any of its records
// was written by the agent's permission-denied hook) and a failure.
func status(item Item, deniedByAgent bool) string {
	// Evidence that disagrees on whether the action ran is never a routine line.
	outcomesConflict := slices.Contains(item.Conflicts, "execution outcomes")
	if len(item.Governance) == 0 {
		switch {
		case outcomesConflict:
			return "conflicting"
		case deniedByAgent:
			return "denied"
		case item.Execution == "failed":
			return "failed"
		}
		return ""
	}
	kinds := map[string]bool{}
	var refused, allowed bool
	for _, g := range item.Governance {
		kind := decisionKind(g.Verdict)
		kinds[kind] = true
		landed := g.Emitted && g.WriteState == "complete"
		applied := decisionKind(g.Applied)
		if landed && g.Refused && (applied == "block" || applied == "halt") {
			refused = true
		}
		if landed && !g.Refused && applied == "allow" {
			allowed = true
		}
	}
	ran := slices.Contains([]string{"succeeded", "failed", "result_received", "cancelled"}, item.Execution)
	switch {
	case refused && (allowed || ran), outcomesConflict:
		return "conflicting"
	case kinds["hold"]:
		return "held"
	case refused && kinds["halt"]:
		return "halted"
	case refused:
		return "blocked"
	case deniedByAgent:
		return "denied"
	case kinds["block"] || kinds["halt"]:
		return "block_not_applied"
	case item.Execution == "failed":
		return "failed"
	case kinds["warn"]:
		return "warning"
	case kinds["unknown"]:
		return "unknown"
	case kinds[notChecked]:
		// Quiet: it says a check had nothing to decide on, never that the
		// action needs a look, so it is not an attention status.
		return notChecked
	case kinds["allow"] && item.Execution == "succeeded":
		return "ok"
	}
	return ""
}

// markerTitles name each session moment the way the conversation shows it.
var markerTitles = map[string]string{
	"resume":       "Session resumed",
	"clear":        "Context cleared",
	"compact":      "Context compacted",
	"settings":     "Settings change",
	"instructions": "Instructions loaded",
}

// strongestDecision names a marker's decision: the most severe one recorded.
func strongestDecision(governance []trace.GovernanceEvidence) string {
	kinds := map[string]bool{}
	for _, g := range governance {
		kinds[decisionKind(g.Verdict)] = true
	}
	for _, kind := range []string{"halt", "block", "hold", "warn", "allow"} {
		if kinds[kind] {
			return kind
		}
	}
	return ""
}

func outputReported(a *Activity) bool {
	state := a.Item.ContentAvailability["output"].State
	return state != "" && state != "provider_unreported"
}

// classify decides what an activity is in the list. The hook label decides
// first; records written before hooks were labelled fall back to their kind
// and stay visible, so no evidence is hidden on a guess.
func classify(a *Activity) (string, *Marker) {
	labels := a.labels
	hook := labels[trace.LabelHook]
	if hook != "" && a.bookkeepingOnly && len(a.Item.Governance) == 0 {
		return roleHidden, nil
	}
	switch hook {
	case "PostToolBatch", "CwdChanged", "PermissionRequest":
		// Each repeats a tool line that is already in the conversation.
		return roleHidden, nil
	case "SubagentStop":
		// A subagent's turn record without a reply still carries its usage
		// (Codex); everything else duplicates the Agent tool's own line.
		if a.Item.Kind == "model" && !outputReported(a) {
			return roleItem, nil
		}
		return roleHidden, nil
	case "InstructionsLoaded":
		switch labels[trace.LabelLoadReason] {
		case "session_start", "compact":
			// A compaction reloads the files the session already had.
			return roleInstructionFile, nil
		case "":
			return roleHidden, nil // recorded before the file was: nothing to show
		}
		return roleMarker, &Marker{Kind: "instructions", File: labels[trace.LabelSettingsFile], Reason: labels[trace.LabelLoadReason]}
	case "MessageDisplay":
		if _, ok := a.text[trace.ContentMessage]; !ok {
			return roleHidden, nil // recorded before its text was: nothing to show
		}
		return roleMessage, nil
	case "UserPromptExpansion":
		return roleExpansion, nil
	case "SessionStart":
		switch labels[trace.LabelSessionSource] {
		case "startup", "compact":
			// A compaction's own marker is anchored on its PreCompact.
			return roleHidden, nil
		case "resume":
			return roleMarker, &Marker{Kind: "resume", Title: a.text[trace.ContentSessionTitle]}
		case "clear":
			return roleMarker, &Marker{Kind: "clear"}
		}
	case "PreCompact":
		return roleMarker, &Marker{Kind: "compact", Trigger: labels[trace.LabelTrigger]}
	case "ConfigChange":
		return roleMarker, &Marker{Kind: "settings", File: labels[trace.LabelSettingsFile], Decision: strongestDecision(a.Item.Governance)}
	case "PermissionDenied":
		// The agent refused an action on its own: a line even with no tool record to join.
		return roleItem, nil
	}
	switch a.Item.Kind {
	case "prompt":
		return rolePrompt, nil
	case "goal":
		return roleGoal, nil
	case "review":
		switch labels[trace.LabelReviewOutcome] {
		case "sent":
			return roleStop, nil
		case "skipped":
			return roleCouldNotReview, nil
		case "done":
			// The stop it answered and the reply already tell the story.
			return roleHidden, nil
		case "":
			// A review recorded before its outcome was: one carrying a decision
			// was an OpenBox stop (reached or not); anything else on a Stop was a
			// clean run.
			if len(a.Item.Governance) > 0 {
				return roleStop, nil
			}
			if hook == "Stop" {
				return roleHidden, nil
			}
		}
	case "model":
		if a.Item.Source == "hook" && (hook == "Stop" || hook == "" && a.turnEvent) && outputReported(a) {
			return roleReply, nil
		}
		if a.telemetryOnly && len(a.Item.Governance) == 0 {
			return roleHidden, nil // a model call OpenBox never evaluated
		}
	}
	// Any other labelled lifecycle or observation hook (SessionEnd, Notification,
	// one a provider adds later), and an observation naming no hook at all, has
	// nothing a developer acts on, unless OpenBox decided something about it.
	if len(a.Item.Governance) == 0 && (a.Item.Kind == "observation" || hook != "" && a.Item.Kind == "lifecycle") {
		return roleHidden, nil
	}
	return roleItem, nil
}
