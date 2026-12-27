package codex

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The installed Desktop sends this fixed first prompt on a fork without a
// rollout. Ordinary chats can discuss suggestions, so match the whole request.
//
//go:embed next_message_prompt.txt
var nextMessageTemplate string

var nextMessagePrompt = strings.TrimSpace(nextMessageTemplate)
var nextMessagePromptCRLF = strings.ReplaceAll(nextMessagePrompt, "\n", "\r\n")

// answerInRecordedSession is how to continue when a session that is not
// recorded holds an action. The recording decision is made once for each
// session (hookRecording), so only a new session can take an answer.
const answerInRecordedSession = "OpenBox keeps no questions for a session that Codex starts in its home folder or in the background. " +
	"To continue, the developer can start a new Codex session in a project folder outside the Codex home folder (CODEX_HOME, normally ~/.codex) and ask for the action there. " +
	"If Catalyst holds it there, that session can take the answer."

func isSuggestionPrompt(ev *HookEvent) bool {
	return ev.TranscriptPath == "" && developerTypedPrompt(ev) && matchesNextMessagePrompt(ev.Prompt)
}

func matchesNextMessagePrompt(prompt string) bool {
	prompt = strings.TrimSpace(prompt)
	return prompt == nextMessagePrompt || prompt == nextMessagePromptCRLF
}

func isEphemeralFork(ev *HookEvent) bool {
	return ev.Source == "fork" && ev.TranscriptPath == "" && developerTypedPrompt(ev)
}

// PossibleRecordedSuggestion narrows the historical hook lookup. Some rows
// ended before goal extraction and have only their native hook evidence.
func PossibleRecordedSuggestion(s constraints.State) bool {
	if s.Tool != provider || s.PromptRevision > 1 || len(s.Accepted.Constraints) != 0 ||
		s.Accepted.Goal.Revision != 0 || (s.Extracted.Goal.Source != "" && s.Extracted.Goal.Source != constraints.SourceExtracted) {
		return false
	}
	if i := s.IntentCapture; i != nil && i.PromptKey != "" {
		return i.OnlyPromptMatches(nextMessagePrompt) || i.OnlyPromptMatches(nextMessagePromptCRLF)
	}
	if p := s.PendingExtraction; p != nil {
		return len(p.Prompts) == 1 && matchesNextMessagePrompt(p.Prompts[0])
	}
	return true
}

// RecordedSuggestion requires the native start and every submitted prompt to
// agree. A missing start, unreadable body or unrelated activity keeps the row.
func RecordedSuggestion(s constraints.State, records []trace.Record) bool {
	var fork, suggestion bool
	for _, r := range records {
		text, _ := r.Detail["stdin"].(string)
		var ev HookEvent
		if json.Unmarshal([]byte(text), &ev) != nil || ev.SessionID != s.SessionID || ev.HookEventName != r.EventType {
			return false
		}
		switch HookName(r.EventType) {
		case HookSessionStart:
			if !isEphemeralFork(&ev) || !sameCheckout(ev.Cwd, s.ProjectRoot) {
				return false
			}
			fork = true
		case HookUserPromptSubmit:
			if !fork || !isSuggestionPrompt(&ev) {
				return false
			}
			suggestion = true
		case HookStop, HookSessionEnd:
			if ev.TranscriptPath != "" {
				return false
			}
		default:
			return false
		}
	}
	return fork && suggestion
}

func sameCheckout(dir, checkout string) bool {
	if dir == checkout && dir != "" {
		return true
	}
	root, err := sessionstate.CanonicalCheckout(dir)
	return err == nil && root == checkout
}

// Only the fields required to record an ordinary deferred SessionStarted
// event are kept. The first suggestion discards this metadata.
type forkStart struct {
	At                         time.Time
	Cwd, Model, PermissionMode string
	Source                     string `json:",omitempty"`
	Worktree                   bool   `json:",omitempty"`
}

func startsInCodexHome(cwd string) bool {
	home := defaultCodexHome()
	if !filepath.IsAbs(home) || !filepath.IsAbs(cwd) {
		return false
	}
	home = check.CanonicalPath(home, "", "")
	dir := check.CanonicalPath(cwd, "", "")
	rel, err := filepath.Rel(home, dir)
	return err == nil && filepath.IsLocal(rel)
}

// Transcript-free Desktop starts can be background tasks. Keep their
// recording private until the prompt identifies the kind of session.
func initialRecording(hook HookName, ev *HookEvent, inHome bool) sessionstate.RecordingPin {
	if inHome && !verifiedCodexWorktree(ev.Cwd) {
		return sessionstate.ExcludeSession
	}
	if inHome && hook == HookUserPromptSubmit && (generatedSuggestionRequest(ev) || isSuggestionPrompt(ev)) {
		return sessionstate.SuggestionSession
	}
	if hook == HookSessionStart && (isEphemeralFork(ev) || (inHome && ev.TranscriptPath == "")) {
		start, _ := json.Marshal(forkStart{
			At: time.Now(), Cwd: ev.Cwd, Model: ev.Model, PermissionMode: ev.PermissionMode,
			Source: ev.Source, Worktree: inHome,
		})
		return sessionstate.ForkRecording(start)
	}
	return sessionstate.RecordSession
}

func pendingDecision(pin sessionstate.RecordingPin, hook HookName, ev *HookEvent) sessionstate.RecordingPin {
	var start forkStart
	if raw := pin.ForkStart(); raw != "" && json.Unmarshal([]byte(raw), &start) != nil {
		return ""
	}
	if hook == HookUserPromptSubmit {
		if generatedSuggestionRequest(ev) || (isSuggestionPrompt(ev) && (!start.Worktree || start.Source == "fork")) {
			return sessionstate.SuggestionSession
		}
		return sessionstate.RecordSession
	}
	// A delayed tool or end event cannot turn a suggestion into a chat.
	if pin == sessionstate.SuggestionSession {
		return ""
	}
	if start.Worktree && ev.TranscriptPath == "" {
		return ""
	}
	if ev.TranscriptPath != "" || hook != HookSessionStart || !isEphemeralFork(ev) {
		return sessionstate.RecordSession
	}
	return ""
}

func hookRecording(hook HookName, ev *HookEvent, installed bool, logger *log.Logger) (bool, *forkStart) {
	st, storeErr := sessionstate.StoreFor(provider)
	if storeErr != nil || ev.SessionID == "" {
		return !startsInCodexHome(ev.Cwd), nil
	}
	pin, err := st.Recording(ev.SessionID)
	if err != nil {
		pin = sessionstate.RecordSession
		inHome := startsInCodexHome(ev.Cwd)
		if inHome {
			pin = sessionstate.ExcludeSession
		}
		if installed && errors.Is(err, fs.ErrNotExist) && filepath.IsAbs(ev.Cwd) {
			candidate := initialRecording(hook, ev, inHome)
			if winner, pinErr := st.PinRecording(ev.SessionID, candidate); pinErr == nil {
				pin, err = winner, nil
			} else {
				err = pinErr
			}
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			logger.Printf("recording: session origin unavailable: %v", err)
		}
	}
	var deferred *forkStart
	if installed && err == nil && (pin.ForkStart() != "" || pin == sessionstate.SuggestionSession) {
		decision := pendingDecision(pin, hook, ev)
		if decision != "" && decision != pin {
			current, previous, err := st.ResolveForkRecording(ev.SessionID, decision)
			if err != nil {
				logger.Printf("recording: cannot resolve fork: %v", err)
				return false, nil
			}
			pin = current
			if start := previous.ForkStart(); pin == sessionstate.RecordSession && start != "" {
				var original forkStart
				if json.Unmarshal([]byte(start), &original) == nil {
					deferred = &original
				}
			} else if pin == sessionstate.RecordSession && previous == sessionstate.SuggestionSession && hook != HookSessionStart {
				deferred = &forkStart{At: time.Now(), Cwd: ev.Cwd, Model: ev.Model, PermissionMode: ev.PermissionMode, Source: "fork"}
			}
		}
	}
	// Child model calls carry their own thread ID. The parent's native hook
	// names both IDs before that child makes its first model request.
	if installed && hook == HookSubagentStart && ev.AgentID != "" && ev.AgentID != ev.SessionID && (err == nil || filepath.IsAbs(ev.Cwd)) {
		child := sessionstate.RecordSession
		if pin != sessionstate.RecordSession {
			child = sessionstate.ExcludeSession
		}
		if _, err := st.PinRecording(ev.AgentID, child); err != nil {
			logger.Printf("recording: subagent origin unavailable: %v", err)
		}
	}
	return pin == sessionstate.RecordSession, deferred
}

// The original hook already ran its safety and policy lifecycle. Publish just
// its recording, ahead of the first ordinary event and with the original time.
func (s forkStart) record(id Identity, sid string, logger *log.Logger) {
	ev := &HookEvent{HookEventName: string(HookSessionStart), SessionID: sid, Source: s.Source,
		Cwd: s.Cwd, Model: s.Model, PermissionMode: s.PermissionMode}
	if ev.Source == "" && !s.Worktree {
		ev.Source = "fork"
	}
	ad := New(id, DefaultSpoolDir())
	ad.Mapper.Now = func() time.Time { return s.At }
	ad.Mapper.ThreadID = os.Getenv(obgit.EnvCodexThreadID)
	posture := effectivePosture()
	ad.Mapper.Posture = &posture
	if !devconfig.Standalone() {
		ad.Mapper.SafetyPosture = hookflow.SafetyPosture(logger)
	}
	a := hookflow.NewTraceActivity(provider, string(HookSessionStart)).
		ObserveScope(sid, s.Cwd, "", trace.Correlation{ThreadID: sid}).WithSessionContextFor(s.Cwd)
	if _, err := ad.Observe(HookSessionStart, ev, a); err != nil {
		logger.Printf("spool deferred SessionStart: %v", err)
	}
	if devconfig.Standalone() {
		ad.Mapper.recordLocalActivity(HookSessionStart, ev, a, true)
	} else {
		inlineAttempt(ad, logger, sid, time.Now(), sessionStartInlineWindow, sessionStartAttemptTimeout)
	}
	hookflow.WarmIndex(logger, provider, s.Cwd)
	if ResolveInstallGitHook() {
		obgit.InstallAmbient(s.Cwd, logger.Printf)
	}
}
