package hookflow

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// A notice is what the developer is told, in the agent tool itself, when
// OpenBox warns about or stops a tool call. It rides the answer's top-level
// systemMessage, next to (never instead of) the agent-facing text: the deny
// reason or additionalContext is for the agent, and some tools never show
// that to the developer (Codex hides model-facing context, and the ChatGPT
// app shows a tool-call deny only in its hook stats).
//
// The engine owns the wording, redaction and placement. An adapter opts in
// by declaring NoticeSupport on its contract, and only once its tool is
// known to accept systemMessage on that answer: on a tool that rejects the
// field, the whole answer would be discarded and the call would run
// ungoverned.

// NoticeKind is what happened to the call.
type NoticeKind int

const (
	noticeNone NoticeKind = iota
	// NoticeWarn: the call goes on, with something the developer should know.
	NoticeWarn
	// NoticeBlock: the call did not run.
	NoticeBlock
	// NoticeHalt: the call did not run and the session is stopped.
	NoticeHalt
)

// Notice names what happened, to which tool, why, and the reference the
// desktop app shows for it (a drift or question ID, a rule ID).
type Notice struct {
	Kind   NoticeKind
	Tool   string
	Cause  string
	Ref    string
	Detail string
}

// NoticeSupport is implemented by a contract whose tool shows a top-level
// systemMessage to the developer and accepts it on every answer the contract
// renders. NoticeBudget is the most bytes the notice may hold.
type NoticeSupport interface {
	NoticeBudget() int
}

// Text is the notice as shown: a headline, and at most one detail line,
// redacted and fitted to budget bytes. A notice of no kind has no text.
//
// The reference is what the developer looks up in the desktop app, so it is
// kept whole whenever the budget holds the shortest headline with it: room
// is reserved for the verb and the reference first, the tool and then the
// cause fill what is left (each within its own cap), and the detail line is
// added only when the whole headline fit. Each part is redacted on its own
// before it is measured, since redaction changes lengths.
func (n Notice) Text(budget int) string {
	bare, lead := noticeHeads(n.Kind)
	if bare == "" {
		return ""
	}
	r := decision.NewRedactor()
	part := func(s string, max int) string { return fitPart(RedactText(r, oneLine(s)), max) }
	tool, cause, ref := part(check.CallName(n.Tool), maxNoticeTool), part(n.Cause, maxNoticeCause), part(n.Ref, maxNoticeRef)
	suffix := ""
	if ref != "" {
		suffix = " (" + ref + ")"
	}
	head := func(tool, cause string) string {
		h := bare
		if tool != "" {
			h = lead + tool
		}
		if cause != "" {
			h += ": " + cause
		}
		return h + suffix
	}
	h, cut := head(tool, cause), false
	if over := len(h) - budget; over > 0 && cause != "" {
		// Cut to nothing, the cause takes its ": " with it.
		cause, cut = fitPart(cause, len(cause)-over), true
		h = head(tool, cause)
	}
	if over := len(h) - budget; over > 0 && tool != "" {
		tool, cut = fitPart(tool, budget-len(lead)-len(suffix)), true
		h = head(tool, "")
	}
	if !cut {
		if detail := part(n.Detail, budget-len(h)-1); detail != "" {
			h += "\n" + detail
		}
	}
	return TruncateBytes(h, budget)
}

// noticeHeads is a kind's headline with no tool named, and the lead a named
// tool follows.
func noticeHeads(k NoticeKind) (bare, lead string) {
	switch k {
	case NoticeWarn:
		return "OpenBox warning", "OpenBox warning on "
	case NoticeBlock:
		return "OpenBox blocked this call", "OpenBox blocked "
	case NoticeHalt:
		return "OpenBox stopped the session", "OpenBox stopped the session at "
	}
	return "", ""
}

// fitPart cuts s to at most max bytes on a rune boundary, without the space
// a cut can leave at its end.
func fitPart(s string, max int) string {
	return strings.TrimSpace(TruncateBytes(s, max))
}

// Caps on each headline part, so no one part crowds out the others, and the
// least budget an adapter may declare: a headline with no tool named, a
// capped reference and some of the cause.
const (
	maxNoticeTool  = 64
	maxNoticeCause = 120
	maxNoticeRef   = 64
	// MinNoticeBudget is the least NoticeBudget an adapter may declare.
	MinNoticeBudget = 200
)

// oneLine folds every run of whitespace, newlines included, into one space.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// firstNonBlankLine is the first non-blank line of s.
func firstNonBlankLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// WithNotice adds n to every answer c renders, as the developer-facing
// systemMessage. It changes nothing when c's provider has not opted in, when
// there is no answer to add it to, or when the answer cannot be read back;
// the decision, reason, context and rewritten input are always kept.
//
// On a refusal the call site's block or halt notice is used; a call site
// that named none (or only a warning) gets one from the reason's first line,
// so no refusal ever reaches the developer without one. A warning is added
// only to a call that goes on. A native ask prompt gets none: the tool
// already shows that question to the developer.
//
// Wrappers nest (an adapter names the tool and any warning; a gate names
// its cause): the outermost notice is the one shown, replacing any an inner
// wrapper set, and inherits the tool an inner one named.
//
// A notice only rides an answer that exists, so a warning goes outside the
// context it accompanies: WithNotice(WithContext(c, hook, note), warning).
// The other order drops the warning on a call with nothing else to say.
func WithNotice(c OutputContract, n Notice) OutputContract {
	if n.Tool == "" {
		n.Tool = innerNotice(c).Tool
	}
	return noticeContract{OutputContract: c, notice: n}
}

type noticeContract struct {
	OutputContract
	notice Notice
}

func (c noticeContract) Render(decision, reason string, updatedInput json.RawMessage) ([]byte, string) {
	line, applied := c.OutputContract.Render(decision, reason, updatedInput)
	budget, ok := noticeBudget(c.OutputContract)
	if !ok {
		return line, applied
	}
	n := c.notice
	if decision == "" {
		if n.Kind != NoticeWarn {
			return line, applied
		}
	} else {
		if n.Kind != NoticeBlock && n.Kind != NoticeHalt {
			n = Notice{Kind: NoticeBlock, Tool: n.Tool, Detail: firstNonBlankLine(reason)}
		}
		// Whether the session stopped is what the provider applied, not
		// what was asked: a provider with no session-stop lever folds a
		// halt into this call's refusal, and the developer is told so.
		if applied == DecisionHalt {
			n.Kind = NoticeHalt
		} else {
			n.Kind = NoticeBlock
		}
	}
	// A refusal that rendered nothing stays nothing: a line carrying only the
	// notice would read as written, and the call would go on unrefused.
	return withSystemMessage(line, n.Text(budget)), applied
}

// RenderAsk is reached only for a provider with its own prompt: the prompt
// already shows the question to the developer, so it carries no notice. A
// deny carrying the question goes through askFallback with this wrapper,
// whose tool and any call-site notice it keeps.
func (c noticeContract) RenderAsk(a Ask) ([]byte, string) {
	if !hasNativeAsk(c) || a.NoNativePrompt {
		return askFallback(c, a)
	}
	line, applied := RenderAsk(c.OutputContract, a)
	if len(line) == 0 || applied == DecisionAsk {
		return line, applied
	}
	// The prompt rendered nothing and the inner chain fell back to a deny:
	// render it through this wrapper, so its tool and notice apply.
	return askFallback(c, a)
}

// withSystemMessage sets text as line's top-level systemMessage, replacing
// one an inner wrapper set. It never makes an answer of its own: an empty
// line stays empty (a call that goes on with nothing to say writes nothing,
// and a refusal that rendered nothing must not read as written). A line
// that cannot be read back is returned as it is: a second document after it
// would be discarded whole.
func withSystemMessage(line []byte, text string) []byte {
	if text == "" || len(line) == 0 {
		return line
	}
	out := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber() // keep integer precision in rewritten tool input
	if err := dec.Decode(&out); err != nil || out == nil {
		return line
	}
	out["systemMessage"] = text
	merged, err := json.Marshal(out)
	if err != nil {
		return line
	}
	return merged
}

// noticeBudget reports whether the contract under c's wrappers opted into
// notices, and its budget.
func noticeBudget(c OutputContract) (int, bool) {
	if s, ok := baseContract(c).(NoticeSupport); ok {
		return s.NoticeBudget(), true
	}
	return 0, false
}

// unwrapContract is the contract one of this package's wrappers wraps, and
// false when c is not such a wrapper. Every walk down a wrapper chain goes
// through it, so a new wrapper is added here once.
func unwrapContract(c OutputContract) (OutputContract, bool) {
	switch w := c.(type) {
	case noticeContract:
		return w.OutputContract, true
	case alsoBreaksContract:
		return w.OutputContract, true
	case contextContract:
		return w.OutputContract, true
	}
	return nil, false
}

// innerNotice is the notice of the nearest notice wrapper under c, if any.
func innerNotice(c OutputContract) Notice {
	for {
		if w, ok := c.(noticeContract); ok {
			return w.notice
		}
		inner, ok := unwrapContract(c)
		if !ok {
			return Notice{}
		}
		c = inner
	}
}

// baseContract is the provider's own contract under this package's
// wrappers. A capability (a native prompt, notice support, a context-free
// answer) is the provider's: every wrapper here spells RenderAsk, so
// asserting on the wrapper itself would find a native prompt a provider
// does not have.
func baseContract(c OutputContract) OutputContract {
	for {
		inner, ok := unwrapContract(c)
		if !ok {
			return c
		}
		c = inner
	}
}

// hasNativeAsk reports whether the provider under c's wrappers has its own
// permission prompt.
func hasNativeAsk(c OutputContract) bool {
	_, ok := baseContract(c).(NativeAsker)
	return ok
}

// withDefaultNotice is WithNotice for a writer that knows only the kind of
// stop it writes: a call site that already named the stop (a block or halt
// notice under c) keeps its own, richer notice.
func withDefaultNotice(c OutputContract, n Notice) OutputContract {
	if k := innerNotice(c).Kind; k == NoticeBlock || k == NoticeHalt {
		return c
	}
	return WithNotice(c, n)
}

// JoinWarnings is the one warning a call carries when more than one check
// warned about it: the first's tool, every cause, the first reference.
func JoinWarnings(ws ...Notice) Notice {
	var out Notice
	var causes []string
	for _, w := range ws {
		if w.Kind != NoticeWarn {
			continue
		}
		if out.Kind == noticeNone {
			out = w
		}
		if c := strings.TrimSpace(w.Cause); c != "" && !slices.Contains(causes, c) {
			causes = append(causes, c)
		}
		if out.Ref == "" {
			out.Ref = w.Ref
		}
	}
	out.Cause = strings.Join(causes, "; ")
	return out
}

// withEarlierWarning is n joined after a warning a call site already named
// for the same call, keeping n's detail when the earlier one had none. Any
// other earlier notice is n's to replace.
func withEarlierWarning(earlier, n Notice) Notice {
	if earlier.Kind != NoticeWarn {
		return n
	}
	joined := JoinWarnings(earlier, n)
	if joined.Detail == "" {
		joined.Detail = n.Detail
	}
	return joined
}

// humanLabel turns an identifier label (context_exfiltration) into words.
func humanLabel(s string) string {
	return oneLine(strings.NewReplacer("_", " ", "-", " ").Replace(s))
}

// driftStopNotice is what the developer is told about an edit stopped over
// its goal or rules: the question to answer when there is one open, or that
// the developer already allowed it in the desktop app, from the agent text
// the stop carries.
func driftStopNotice(cause, questionID, agentText string) Notice {
	n := Notice{Kind: NoticeBlock, Cause: cause}
	switch {
	case agentText == desktopRetryHint:
		n.Detail = "Allowed once in the OpenBox app; the agent will retry it."
	case questionID != "":
		n.Detail = "Review the action and choose Allow once, This drift warning is wrong, or No in this chat."
	}
	return n
}
