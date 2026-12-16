package orgconstraints

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// Acknowledging an org finding is the developer's own prompt reply naming
// the handle a deny showed:
//
//	ack O-1 exception: the migration needs this file
//	ack O-1,O-2 wrong: this path is generated
//	feedback O-3 valid
//
// Only the developer's reply is accepted; the agent is denied the CLI and
// the endpoint by the hook, and Core checks every reply against the stored
// finding. The reason is redacted before it is sent to the organization.

var ackRe = regexp.MustCompile(`(?is)^\s*(ack|acknowledge|feedback)\s+(O-\d+(?:\s*,\s*O-\d+)*)\s+(exception|wrong|valid)\b\s*:?\s*(.*)$`)

// Reply is one parsed acknowledgement reply.
type Reply struct {
	Handles []string
	Type    string // exception | wrong | feedback
	Label   string // feedback only: valid | wrong
	Reason  string
	// Channel is where the reply was made: prompt (the default) or cli.
	Channel string
}

// ParseReply recognizes an org acknowledgement reply in a prompt.
func ParseReply(prompt string) (Reply, bool) {
	m := ackRe.FindStringSubmatch(prompt)
	if m == nil {
		return Reply{}, false
	}
	r := Reply{Reason: strings.TrimSpace(m[4])}
	for _, h := range strings.Split(m[2], ",") {
		r.Handles = append(r.Handles, strings.ToUpper(strings.TrimSpace(h)))
	}
	verb, word := strings.ToLower(m[1]), strings.ToLower(m[3])
	if verb == "feedback" {
		if word == "exception" {
			return Reply{}, false
		}
		r.Type, r.Label = "feedback", word
		return r, true
	}
	if word == "valid" {
		return Reply{}, false
	}
	r.Type = word
	return r, true
}

// Acknowledger is the Core endpoint; *client.Client is the production one.
type Acknowledger interface {
	Acknowledge(ctx context.Context, req client.AckRequest) (client.AckResponse, error)
}

// Outcome is what a submitted reply earned, for the line shown back.
type Outcome struct {
	Response client.AckResponse
	Handles  []string
}

// ErrUnknownHandle names a handle this session never showed.
var ErrUnknownHandle = errors.New("unknown finding handle")

// Submit sends a reply for the session's run. Handles resolve to the stored
// finding IDs; the reply type must be one the deny offered. A continuation
// returned for a once-granted action is stored against that action's input,
// so the retry of exactly that action presents it.
func Submit(ctx context.Context, store Store, scope sessionstate.Scope, runID string, ack Acknowledger,
	r Reply, redact func(string) string, now time.Time) (Outcome, error) {
	st := store.Load(scope)
	channel := r.Channel
	if channel == "" {
		channel = "prompt"
	}
	req := client.AckRequest{RequestID: newRequestID(), SessionID: runID, Channel: channel}
	if r.Reason != "" {
		reason := r.Reason
		if redact != nil {
			reason = redact(reason)
		}
		req.Reason = truncateRunes(reason, 500)
	}
	inputs := map[string]string{}
	for _, name := range r.Handles {
		h, ok := st.Handles[name]
		if !ok {
			return Outcome{}, fmt.Errorf("%w %s", ErrUnknownHandle, name)
		}
		if r.Type != "feedback" && !contains(h.Replies, r.Type) {
			return Outcome{}, fmt.Errorf("%s takes %s, not %s", name, offered(h.Replies), r.Type)
		}
		req.Items = append(req.Items, client.AckItem{FindingID: h.FindingID, Type: r.Type, FeedbackLabel: r.Label})
		inputs[h.FindingID] = h.InputKey
	}
	resp, err := ack.Acknowledge(ctx, req)
	if err != nil {
		return Outcome{}, err
	}
	if resp.Continuation != "" {
		exp, perr := time.Parse(time.RFC3339Nano, resp.ContinuationExpiresAt)
		if perr != nil {
			exp = now.Add(10 * time.Minute)
		}
		for _, o := range resp.Acknowledgements {
			if o.Grant == "once" && inputs[o.FindingID] != "" {
				if err := store.AddContinuation(ctx, scope, Continuation{Token: resp.Continuation,
					InputKey: inputs[o.FindingID], ExpiresAt: exp}, now); err != nil {
					return Outcome{}, err
				}
			}
		}
	}
	return Outcome{Response: resp, Handles: r.Handles}, nil
}

// Line is the one-line confirmation shown after a reply.
func (o Outcome) Line() string {
	parts := make([]string, 0, len(o.Response.Acknowledgements))
	for i, a := range o.Response.Acknowledgements {
		name := ""
		if i < len(o.Handles) {
			name = o.Handles[i] + " "
		}
		what := map[string]string{
			"session_exception": "exception for this session",
			"suppression":       "marked wrong for this exact match",
			"once":              "allowed once for the same action",
			"none":              "feedback recorded",
		}[a.Grant]
		if what == "" {
			what = a.Grant
		}
		parts = append(parts, name+what)
	}
	return "OpenBox: " + strings.Join(parts, "; ") + ". Retry the action to re-check it."
}

func offered(replies []string) string {
	if len(replies) == 0 {
		return "feedback only"
	}
	return strings.Join(replies, " or ")
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// NewID is a random v4 UUID, used for action and attempt identities.
func NewID() string { return newRequestID() }

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
