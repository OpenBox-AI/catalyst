package main

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayemit"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proxy"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// safetySettings is how the transport lane reads the Safety check's
// settings: whether safety is on (and which layer said so), and the switches
// one request is inspected under. The lane never reads a settings file of its
// own; the resolver owns the managed-then-file precedence the hook uses too.
type safetySettings interface {
	Enabled(dir string) (on bool, source string)
	Resolve(dir string) (proxy.Switches, error)
}

// laneSafetySettings is the resolver this binary links: the one settings
// package the hook resolves through too.
var laneSafetySettings safetySettings = linkedSafetySettings{}

// linkedSafetySettings answers through internal/safety/settings. The relay
// inspects in Monitor whatever the modes say (it never changes what is
// forwarded); its findings go to the local findings store.
type linkedSafetySettings struct{}

func (linkedSafetySettings) Enabled(dir string) (bool, string) { return settings.Enabled(dir) }

func (linkedSafetySettings) Resolve(dir string) (proxy.Switches, error) {
	s, err := settings.Resolve(dir)
	if err != nil {
		return proxy.Switches{}, err
	}
	return proxy.Switches{Enabled: s.Enabled, Modes: s.Checks, SecretEnforce: s.ProxySecretEnforce}, nil
}

// safetyStashKey carries a stashed request body's id from the relay's
// attribution read to its gate. It lives only in the attribution map, which
// the gate removes it from before anything else sees the call.
const safetyStashKey = "openbox_safety_inspect"

// replyCutNote is the marker the relay appends to a reply copy it cut.
const replyCutNote = "[openbox: truncated here; the rest of this body is not stored]"

// replyCopyCap is the relay's bound on the reply copy it keeps.
const replyCopyCap = 256 << 10

// transportSafety is the Safety check in the transport lane: it sees each
// relayed model request's raw bytes and its reply copy, and never changes
// what is forwarded.
type transportSafety struct {
	dir    string
	in     *proxy.Inspector
	queue  *proxy.Queue
	logger *log.Logger
}

// newTransportSafety builds the lane's Safety check, or reports false when
// safety is off, in which case the lane adds nothing.
func newTransportSafety(home string, logger *log.Logger) (*transportSafety, bool) {
	dir := store.LaneDir(os.Getenv, home)
	on, source := laneSafetySettings.Enabled(dir)
	if !on {
		return nil, false
	}
	if _, err := store.EnsureDevice(dir); err != nil {
		// Without a key nothing can be fingerprinted: secrets and hookless
		// sessions go unrecorded; forwarding is untouched.
		logger.Printf("openbox transport: safety: device key unavailable, findings are not fingerprinted: %v", err)
	}
	q := proxy.NewQueue(dir, &scanner.Client{Socket: store.SocketPath(dir)})
	in := proxy.New(dir, proxy.Deps{
		Switches:    func() (proxy.Switches, error) { return laneSafetySettings.Resolve(dir) },
		Detect:      secrets.Detect,
		Fingerprint: store.Fingerprint,
		Append:      store.AppendUnique,
		Queue:       q,
		Logf:        logger.Printf,
		InspectSpecial: func(ctx context.Context, req proxy.Request) bool {
			return inspectRelayedChatPrompt(ctx, req, safetyPromptCheck)
		},
	})
	logger.Printf("openbox transport: safety checks on (%s): relayed model requests are inspected off the forwarding path, in Monitor", source)
	return &transportSafety{dir: dir, in: in, queue: q, logger: logger}, true
}

// run drives the scanner queue and the inspector until ctx is done, and
// returns once both have stopped.
func (ts *transportSafety) run(ctx context.Context) {
	queued := make(chan struct{})
	go func() {
		defer close(queued)
		ts.queue.Run(ctx)
	}()
	ts.in.Run(ctx)
	<-queued
}

// wire wraps the relay's three seams: the attribution read stashes the raw
// body, the gate claims it with the call's headers and URL, and the raw
// observer hands over the reply copy. A nil ts returns them unchanged.
func (ts *transportSafety) wire(attribution func([]byte) map[string]string, gate gateway.Evaluator,
	observe func(gateway.RawCapture)) (func([]byte) map[string]string, gateway.Evaluator, func(gateway.RawCapture)) {
	if ts == nil {
		return attribution, gate, observe
	}
	return ts.attribution(attribution), safetyGate{next: gate, ts: ts}, ts.observe(observe)
}

func (ts *transportSafety) recovered(what string) {
	if r := recover(); r != nil {
		ts.logger.Printf("openbox transport: safety: %s panicked (the call was forwarded unchanged): %v", what, r)
	}
}

func (ts *transportSafety) attribution(next func([]byte) map[string]string) func([]byte) map[string]string {
	return func(raw []byte) map[string]string {
		out := next(raw)
		id := ts.stash(raw)
		if id == "" {
			return out
		}
		if out == nil {
			out = map[string]string{}
		}
		out[safetyStashKey] = id
		return out
	}
}

func (ts *transportSafety) stash(raw []byte) (id string) {
	defer ts.recovered("stashing a request")
	return ts.in.Stash().Put(raw)
}

// safetyGate claims the stashed body and queues forwarded requests for
// inspection. The next evaluator owns the live verdict.
type safetyGate struct {
	next gateway.Evaluator
	ts   *transportSafety
}

// Evaluate implements gateway.Evaluator.
func (g safetyGate) Evaluate(ctx context.Context, c gateway.Captured) (client.Evaluation, error) {
	id, body, claimed := g.ts.claim(c)
	ev, err := g.next.Evaluate(ctx, c)
	if claimed && forwards(ev, err) {
		g.ts.submit(c, id, body)
	}
	return ev, err
}

// forwards mirrors gateway.Decide: an answer that lets the call proceed.
func forwards(ev client.Evaluation, err error) bool {
	if err != nil || (ev.Guardrail != nil && !ev.Guardrail.Passed) {
		return false
	}
	return ev.Verdict == client.VerdictAllow || ev.Verdict == client.VerdictConstrain
}

func (ts *transportSafety) claim(c gateway.Captured) (id string, body []byte, ok bool) {
	defer ts.recovered("claiming a request")
	if c.Attribution == nil {
		return "", nil, false
	}
	id = c.Attribution[safetyStashKey]
	delete(c.Attribution, safetyStashKey)
	body, ok = ts.in.Stash().Claim(id)
	return id, body, ok
}

// submit queues a forwarded model completion for the inspector. Attribution
// is the relay's own header rule (attributeRelayed), so a finding and a
// relayed record never disagree about whose call it was.
func (ts *transportSafety) submit(c gateway.Captured, id string, body []byte) {
	defer ts.recovered("queueing a request")
	u, err := url.Parse(c.HTTPURL)
	if err != nil {
		return
	}
	hdr := http.Header{}
	for k, v := range c.RequestHeaders {
		hdr.Set(k, v)
	}
	providerName, sessionID := "other", ""
	shape := string(gatewayemit.RequestShape(u.Host, u.Path))
	if chatSession, chat := sessionkey.BrowserKey(u.Host, u.Path, c.RequestBody, c.ConversationKey); chat {
		providerName = string(sessionkey.ChatProvider(chatSession))
		if !toolStandalone(providerName) {
			return
		}
		shape, sessionID = relayChatPromptShape, chatSession
		if sessionkey.IsClaudeRPC(u.Host, u.Path) {
			shape = relayClaudeActionShape
		}
	} else {
		if !gatewayemit.IsModelCompletion(c.HTTPURL) {
			return
		}
		if p, sid, ok := attributeRelayed(u.Host, c.RequestHeaders); ok {
			providerName, sessionID = string(p), sid
		}
	}
	ts.in.SubmitRequest(proxy.RequestJob{
		Method: c.HTTPMethod, Host: u.Host, Path: u.Path, Header: hdr, Body: body,
		Provider: providerName, SessionID: sessionID, Shape: shape,
		RequestID: id, ReplyKey: replyKey(c.StartedAt.UnixNano(), c.HTTPURL),
	})
}

func replyKey(startedAt int64, rawURL string) string {
	return strconv.FormatInt(startedAt, 10) + "|" + rawURL
}

func (ts *transportSafety) observe(next func(gateway.RawCapture)) func(gateway.RawCapture) {
	return func(rc gateway.RawCapture) {
		if next != nil {
			next(rc)
		}
		ts.reply(rc)
	}
}

// reply queues a model completion's reply copy for the inspector.
func (ts *transportSafety) reply(rc gateway.RawCapture) {
	defer ts.recovered("queueing a reply")
	if rc.ResponseBody == "" || rc.Status < 200 || rc.Status > 299 || !gatewayemit.IsModelCompletion(rc.URL) {
		return
	}
	u, err := url.Parse(rc.URL)
	if err != nil {
		return
	}
	providerName, sessionID := "other", ""
	if p, sid, ok := attributeRelayed(u.Host, rc.RequestHeaders); ok {
		providerName, sessionID = string(p), sid
	}
	ts.in.SubmitReply(proxy.ReplyJob{
		Key: replyKey(rc.StartedAt.UnixNano(), rc.URL), Provider: providerName, SessionID: sessionID,
		Shape: string(gatewayemit.RequestShape(u.Host, u.Path)), Body: rc.ResponseBody,
		Cut: strings.HasSuffix(rc.ResponseBody, replyCutNote) || len(rc.ResponseBody) >= replyCopyCap,
	})
}
