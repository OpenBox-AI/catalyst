package hookflow

import (
	"bytes"
	"context"
	"io"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// chatQuestionLabel finds the label of the question a hold asked in chat.
var chatQuestionLabel = regexp.MustCompile(`\b(Action [0-9]+): Allow once`)

// askedLabel returns the label the refusal asks the developer about.
func askedLabel(t *testing.T, out string) string {
	t.Helper()
	m := chatQuestionLabel.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no chat question in %q", out)
	}
	return m[1]
}

// countSystemPrompts counts the out-of-band confirmations started.
func countSystemPrompts(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	prev := StartConfirmation
	StartConfirmation = func(string) error { n.Add(1); return nil }
	t.Cleanup(func() { StartConfirmation = prev })
	return &n
}

// forbidSystemPrompt fails the test when any path opens a system prompt.
func forbidSystemPrompt(t *testing.T) {
	t.Helper()
	n := countSystemPrompts(t)
	t.Cleanup(func() {
		if got := n.Load(); got != 0 {
			t.Errorf("%d system prompts opened", got)
		}
	})
}

var chatEvents atomic.Int64

// replyInChat delivers a typed, trusted developer prompt with its own
// provider event ID. It reports whether the prompt was consumed as an answer
// and the line OpenBox wrote.
func replyInChat(t *testing.T, scope constraints.Scope, prompt string) (bool, string) {
	t.Helper()
	return replyInChatAs(t, scope, prompt, "prompt-"+strconv.FormatInt(chatEvents.Add(1), 10), true, nil)
}

func replyInChatAs(t *testing.T, scope constraints.Scope, prompt, event string, trusted bool, client *lms.Client) (bool, string) {
	t.Helper()
	var out bytes.Buffer
	consumed := resolveCatalystReply(t.Context(), &out, discard(), scope, event, prompt, trusted, client)
	return consumed, out.String()
}

// hardBlockConfirmer gives the test a machine with the out-of-band
// confirmation a hard block's release needs, and returns the confirmation
// requests the hooks started.
func hardBlockConfirmer(t *testing.T) *[]string {
	t.Helper()
	started := startedConfirmations(t)
	prev := OutOfBandConfirmCapable
	OutOfBandConfirmCapable = func() bool { return true }
	t.Cleanup(func() { OutOfBandConfirmCapable = prev })
	return started
}

// confirmInSystemPrompt plays the confirmation process for the request at
// path: the developer answers in the system prompt, yes unless declined. It
// returns the process's line and what the developer was shown.
func confirmInSystemPrompt(t *testing.T, path string, declined bool) (line string, shown []string, err error) {
	t.Helper()
	req, lerr := LoadConfirmRequest(path)
	if lerr != nil || req.Kind != ConfirmCatalyst {
		t.Fatalf("confirmation request = %+v, %v", req, lerr)
	}
	// The confirmer stands in for the developer only inside this subtest,
	// as it does only inside the confirmation process.
	t.Run("system prompt", func(t *testing.T) {
		asked := approvalsigtest.Confirmed(t, declined)
		line, err = ApplyConfirmedReply(t.Context(), discard(), req)
		shown = asked.Seen()
	})
	FinishConfirm(path)
	return line, shown, err
}

// reviewAfterCorrection reviews an attempt. The first hold for a finding only
// gives a correction, so the same attempt is made again after one, and the
// answer is the one that names who decides.
func reviewAfterCorrection(ctx context.Context, w io.Writer, logger *log.Logger, in PerCallInput, security *RuntimeATRDecision) *CatalystReview {
	var out bytes.Buffer
	r := ReviewCatalystAttempt(ctx, &out, logger, in, security)
	if r == nil && strings.Contains(out.String(), strings.TrimSpace(catalystRevise)) {
		out.Reset()
		r = ReviewCatalystAttempt(ctx, &out, logger, in, security)
	}
	if out.Len() > 0 {
		_, _ = w.Write(out.Bytes())
	}
	return r
}
