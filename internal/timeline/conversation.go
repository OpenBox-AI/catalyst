package timeline

import (
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/promptorigin"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Prompt is what the developer typed to start a turn.
type Prompt struct {
	// State is captured; capture_disabled (capture was off for it); withheld (a
	// prompt was recorded but its text is not shown: safety-private, not
	// recorded, unreadable); injected (the turn's only prompts were the agent's
	// own, or it had none); not_recorded (a cloud thread's turn: its prompts
	// stay on the cloud machine); or none (the group has no turn id).
	State string `json:"state"`
	// ActivityID names the prompt's own activity, for the detail; absent when
	// no prompt the developer typed is shown (injected, none).
	ActivityID string `json:"activity_id,omitempty"`
	Text       string `json:"text,omitempty"`
	// Truncated says the list cut Text; the activity holds the full text.
	Truncated bool   `json:"truncated,omitempty"`
	Command   string `json:"command,omitempty"`
	Args      string `json:"args,omitempty"`
}

// Entry is one conversation step the list interleaves with a turn's actions.
// It names the real activity it was read from, for the detail.
type Entry struct {
	Kind       string    `json:"kind"` // message | reply | stop | could_not_review
	At         time.Time `json:"at"`
	ActivityID string    `json:"activity_id"`
	Text       string    `json:"text,omitempty"`
	// Truncated says the list cut a message's or reply's Text.
	Truncated bool   `json:"truncated,omitempty"`
	Question  string `json:"question,omitempty"`
	Reached   *bool  `json:"reached,omitempty"`
	Flagged   *int   `json:"flagged,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// Summary counts the whole turn, whatever page or filter is shown.
type Summary struct {
	Actions int `json:"actions"`
	Blocked int `json:"blocked"`
	Failed  int `json:"failed"`
	Denied  int `json:"denied"`
	Stops   int `json:"stops"`
}

type InstructionFile struct {
	Path       string `json:"path"`
	MemoryType string `json:"memory_type,omitempty"`
}

// Session holds what the list shows once for the whole session.
type Session struct {
	InstructionFiles []InstructionFile `json:"instruction_files"`
	// Decisions is absent when nothing was held, or the numbers were not
	// recorded.
	Decisions *DecisionSummary `json:"decisions,omitempty"`
}

type pendingEntry struct {
	Entry
	sortAt     time.Time
	rank       int
	invocation string
}

// groupState is one group's identity and the fields computed over every
// visible activity it holds, so they are identical on every page.
type groupState struct {
	kind, turn, thread string
	start              time.Time
	prompt             *Prompt
	goal, model        string
	entries            []Entry
	omitted            int // messages past maxMessageEntries left out of entries
	summary            Summary
	// Collected while activities are added, in time order.
	prompts, expansions []*Activity
	cloud               bool
	pending             []pendingEntry
	replyAt             map[string]time.Time
}

func (g *groupState) group() Group {
	out := Group{Kind: g.kind, ActivityIDs: []string{}}
	if g.kind == "marker" {
		return out
	}
	out.TurnID, out.ThreadID = g.turn, g.thread
	out.Prompt, out.Goal, out.Model = g.prompt, g.goal, g.model
	out.Entries = slices.Clone(g.entries)
	if out.Entries == nil {
		out.Entries = []Entry{}
	}
	out.OmittedMessages = g.omitted
	summary := g.summary
	out.Summary = &summary
	return out
}

var groupFieldRoles = []string{rolePrompt, roleGoal, roleExpansion, roleMessage, roleReply, roleStop, roleCouldNotReview}

// arrange places every visible activity in its group and computes the
// groups' fields over all of them. A group field that cannot be placed in a
// turn is shown as an item rather than lost. Activities are sorted by time
// and modified in place.
func arrange(scope string, activities []Activity) (map[string]*groupState, Session) {
	session := Session{InstructionFiles: []InstructionFile{}}
	sort.SliceStable(activities, func(i, j int) bool {
		at, bt := activityTime(activities[i]), activityTime(activities[j])
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		return activities[i].Item.ID < activities[j].Item.ID
	})
	// A record without a thread joins its turn's only thread.
	threads := map[string]map[string]bool{}
	promptTurns := map[string]string{}
	for _, a := range activities {
		if a.Item.TurnID != "" && a.Item.ThreadID != "" {
			if threads[a.Item.TurnID] == nil {
				threads[a.Item.TurnID] = map[string]bool{}
			}
			threads[a.Item.TurnID][a.Item.ThreadID] = true
		}
		if a.role == rolePrompt && a.Item.TurnID != "" && a.promptDigest != "" {
			if _, seen := promptTurns[a.promptDigest]; !seen {
				promptTurns[a.promptDigest] = a.Item.TurnID
			}
		}
	}
	groups := map[string]*groupState{}
	seenFiles := map[string]bool{}
	lastKey := "" // the group the previous visible activity joined
	for i := range activities {
		a := &activities[i]
		switch a.role {
		case roleHidden:
			continue
		case roleInstructionFile:
			if path := a.labels[trace.LabelSettingsFile]; path != "" && !seenFiles[path] {
				seenFiles[path] = true
				session.InstructionFiles = append(session.InstructionFiles, InstructionFile{Path: path, MemoryType: a.labels[trace.LabelMemoryType]})
			}
			continue
		}
		turn := a.Item.TurnID
		if turn == "" && a.role == roleGoal && a.promptDigest != "" {
			// Goals recorded before they carried their prompt's id match it by text.
			turn = promptTurns[a.promptDigest]
		}
		if turn == "" && slices.Contains(groupFieldRoles, a.role) {
			a.role = roleItem
		}
		thread := a.Item.ThreadID
		if thread == "" && len(threads[turn]) == 1 {
			for only := range threads[turn] {
				thread = only
			}
		}
		state := &groupState{kind: "turn", turn: turn, thread: thread, replyAt: map[string]time.Time{}}
		switch {
		case a.role == roleMarker:
			a.groupKey = key(scope, "marker", a.Item.ID)
			state = &groupState{kind: "marker"}
		case turn == "":
			// Consecutive turnless actions of one thread read as one stretch;
			// anything else shown between them starts a new one.
			if last := groups[lastKey]; last != nil && last.kind == "turn" && last.turn == "" && last.thread == thread {
				a.groupKey = lastKey
			} else {
				a.groupKey = key(scope, "turnless", thread, a.Item.ID)
			}
		default:
			a.groupKey = key(scope, thread, turn)
		}
		g := groups[a.groupKey]
		if g == nil {
			state.start = activityTime(*a)
			g, groups[a.groupKey] = state, state
		}
		g.add(a)
		lastKey = a.groupKey
	}
	for _, g := range groups {
		g.finish()
	}
	for i := range activities {
		if g := groups[activities[i].groupKey]; g != nil {
			activities[i].groupTime = g.start
		}
	}
	return groups, session
}

// add folds one activity, in time order, into its group.
func (g *groupState) add(a *Activity) {
	at := activityTime(*a)
	if at.Before(g.start) {
		g.start = at
	}
	g.count(a)
	if g.kind != "turn" || g.turn == "" {
		return
	}
	g.cloud = g.cloud || a.cloud
	if a.model != "" {
		g.model = a.model
	}
	entry := pendingEntry{Entry: Entry{Kind: a.role, At: at, ActivityID: a.Item.ID}, sortAt: at, invocation: a.invocation}
	switch a.role {
	case rolePrompt:
		if a.cloud && a.Item.ContentAvailability["prompt"].State == "" {
			return // the developer's answer to a question, not a prompt
		}
		g.prompts = append(g.prompts, a)
		return
	case roleExpansion:
		g.expansions = append(g.expansions, a)
		return
	case roleGoal:
		if text := a.text["goal"]; text != "" {
			g.goal = text
		}
		return
	case roleMessage:
		entry.Text, entry.Truncated = a.text[trace.ContentMessage], a.textCut[trace.ContentMessage]
	case roleReply:
		entry.Text, entry.Truncated, entry.rank = a.text["output"], a.textCut["output"], 1
		if a.invocation != "" {
			g.replyAt[a.invocation] = at
		}
	case roleStop:
		entry.Question, entry.rank = a.text[trace.ContentQuestion], 2
		reached := stopReached(a)
		entry.Reached = &reached
		g.summary.Stops++
	case roleCouldNotReview:
		flagged, _ := strconv.Atoi(a.labels[trace.LabelReviewFlagged])
		entry.Flagged, entry.Reason, entry.rank = &flagged, a.labels[trace.LabelReviewReason], 2
	default:
		return
	}
	g.pending = append(g.pending, entry)
}

func (g *groupState) count(a *Activity) {
	if !isLine(a) || a.role == roleMarker {
		return
	}
	g.summary.Actions++
	switch a.Item.Status {
	case "halted", "blocked":
		g.summary.Blocked++
	case "failed":
		g.summary.Failed++
	case "denied":
		g.summary.Denied++
	}
}

// stopReached says whether OpenBox's question reached the agent: its Stop
// refusal was written whole.
func stopReached(a *Activity) bool {
	if len(a.Item.Governance) == 0 {
		return true
	}
	for _, g := range a.Item.Governance {
		if g.Emitted && g.WriteState == "complete" {
			return true
		}
	}
	return false
}

func (g *groupState) finish() {
	if g.kind != "turn" {
		return
	}
	if g.turn == "" {
		// Records with no turn id were not started by anything the developer typed.
		g.prompt = &Prompt{State: "none"}
		return
	}
	g.prompt = typedPrompt(g.prompts, g.expansions)
	if g.cloud && len(g.prompts) == 0 && g.prompt.Command == "" {
		g.prompt.State = "not_recorded"
	}
	for i, e := range g.pending {
		// A Stop's own review follows the reply that Stop wrote, whatever the clocks say.
		if e.rank == 2 && e.invocation != "" {
			if t, ok := g.replyAt[e.invocation]; ok && t.After(e.sortAt) {
				g.pending[i].sortAt = t
			}
		}
	}
	sort.SliceStable(g.pending, func(i, j int) bool {
		a, b := g.pending[i], g.pending[j]
		if !a.sortAt.Equal(b.sortAt) {
			return a.sortAt.Before(b.sortAt)
		}
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		return a.ActivityID < b.ActivityID
	})
	var replies []string
	for _, e := range g.pending {
		if e.Kind == roleReply && e.Text != "" {
			replies = append(replies, e.Text)
		}
	}
	messages := 0
	for _, e := range g.pending {
		if e.Kind == roleMessage {
			// The message that opens a reply is shown once, as the reply.
			if e.Text != "" && slices.ContainsFunc(replies, func(r string) bool { return strings.HasPrefix(r, e.Text) }) {
				continue
			}
			if messages++; messages > maxMessageEntries {
				g.omitted++
				continue
			}
		}
		g.entries = append(g.entries, e.Entry)
	}
	g.prompts, g.expansions, g.pending, g.replyAt = nil, nil, nil, nil
}

// injectedPrompt matches a prompt the agent wrote for itself: it opens with a
// tag, as a task notification or a local command's output does.
var injectedPrompt = regexp.MustCompile(`^<[a-z][a-z0-9_-]*>`)

// typedPrompt is the first prompt the developer typed. An injected prompt is
// never shown as the developer's. A prompt whose text is not shown is
// capture_disabled only when capture was off for it; otherwise (safety
// private, not recorded, unreadable) it is withheld.
func typedPrompt(prompts, expansions []*Activity) *Prompt {
	p := &Prompt{State: "injected"}
	for _, a := range prompts {
		text, ok := a.text["prompt"]
		state := a.Item.ContentAvailability["prompt"].State
		if state == "captured" && ok {
			if promptorigin.Classify(text) != "" {
				continue
			}
			if text = promptorigin.TypedText(text); text == "" || injectedPrompt.MatchString(text) {
				continue
			}
			p = &Prompt{State: "captured", ActivityID: a.Item.ID, Text: text, Truncated: a.textCut["prompt"]}
			break
		}
		if state == "capture_disabled" {
			p = &Prompt{State: "capture_disabled", ActivityID: a.Item.ID}
		} else {
			p = &Prompt{State: "withheld", ActivityID: a.Item.ID}
		}
		break
	}
	for _, e := range expansions {
		command := e.labels[trace.LabelCommandName]
		if command == "" {
			continue
		}
		p.Command = command
		if args := e.text[trace.ContentCommandArgs]; args != "" {
			p.Args = args
		} else if p.State == "captured" {
			// The arguments as typed: only ever from captured prompt text.
			if rest, ok := strings.CutPrefix(p.Text, "/"+command); ok && (rest == "" || rest[0] == ' ') {
				p.Args = cleanText(rest, argsTextBytes)
			}
		}
		break
	}
	return p
}
