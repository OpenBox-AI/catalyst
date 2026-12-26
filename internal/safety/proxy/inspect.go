package proxy

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Switches is the resolved view of the safety settings the relay needs:
// whether safety is on, each check's mode, and proxy_secret_enforce. The
// lane injects the resolver; this package never reads settings files.
type Switches struct {
	Enabled       bool
	Modes         map[string]string
	SecretEnforce bool
}

// Mode is a check's mode, "monitor" when the resolver names none.
func (s Switches) Mode(check string) string {
	if m, ok := s.Modes[check]; ok && m != "" {
		return m
	}
	return "monitor"
}

// Pusher queues scanner requests without blocking (Queue).
type Pusher interface {
	Push(scanner.Request)
	Dropped() int64
}

// Deps is what the lane injects.
type Deps struct {
	// Switches resolves the settings; an error is treated as safety off.
	Switches    func() (Switches, error)
	Detect      func(text string) []secrets.Hit
	Fingerprint func(kind, match string) (fp, keyID string, err error)
	// Append writes the secret findings; the default, store.AppendUnique,
	// skips one the hook already recorded for the same tool result.
	Append func(dir, sessionRef string, recs []store.Record) error
	// Queue receives scanner requests; nil enqueues nothing.
	Queue Pusher
	Logf  func(format string, args ...any)
	// InspectSpecial may handle a request on the worker instead of the
	// standard request inspection. The body is read-only and may be shared
	// with the relay during forwarding.
	InspectSpecial func(context.Context, Request) bool
}

// Inspector bounds.
const (
	jobCap       = 64
	jobBytes     = 32 << 20
	replyCap     = 256
	replyMaxAge  = 15 * time.Minute
	stashEntries = 64
	stashBytes   = 32 << 20
	stashTTL     = 30 * time.Second
)

// Inspector is the relay's safety view. Its request and reply work runs on
// one worker (Run), off the forwarding path: Submit* only queue.
type Inspector struct {
	dir            string
	switches       func() (Switches, error)
	append         func(dir, sessionRef string, recs []store.Record) error
	queue          Pusher
	logf           func(format string, args ...any)
	inspectSpecial func(context.Context, Request) bool
	now            func() time.Time

	sessions *Store
	secrets  *SecretCheck
	facts    *FactWriter
	status   *status
	stash    *Stash

	replies     map[string]replyCtx
	replyOrder  []string
	loggedOnce  map[string]bool
	statusMu    sync.Mutex
	jobsMu      sync.Mutex
	jobs        []job
	jobSize     int
	wake        chan struct{}
	inspectDrop atomic.Int64
}

type replyCtx struct {
	ref, provider string
	at            time.Time
}

type job struct {
	req   *RequestJob
	reply *ReplyJob
	size  int
}

// RequestJob is one relayed request as the lane holds it, before decoding.
type RequestJob struct {
	Method, Host, Path string
	Header             http.Header
	Body               []byte
	// Provider and SessionID come from the lane's header attribution;
	// Shape from the request URL.
	Provider, SessionID, Shape string
	RequestID, ReplyKey        string
}

// ReplyJob is the capture copy of one reply.
type ReplyJob struct {
	Key, Provider, SessionID, Shape, Body string
	Cut                                   bool
}

// New returns an inspector writing under dir. A facts file that cannot be
// opened is logged and drift facts are not written; nothing else fails.
func New(dir string, deps Deps) *Inspector {
	in := &Inspector{
		dir: dir, switches: deps.Switches, append: deps.Append, queue: deps.Queue, logf: deps.Logf, now: time.Now,
		inspectSpecial: deps.InspectSpecial,
		sessions:       NewStore(MaxSessions, MaxDigests), status: newStatus(dir), stash: NewStash(stashEntries, stashBytes, stashTTL),
		replies: map[string]replyCtx{}, loggedOnce: map[string]bool{}, wake: make(chan struct{}, 1),
	}
	if in.logf == nil {
		in.logf = func(string, ...any) {}
	}
	if in.append == nil {
		in.append = store.AppendUnique
	}
	if in.switches == nil {
		in.switches = func() (Switches, error) { return Switches{}, nil }
	}
	in.secrets = &SecretCheck{journalDir: dir, Sessions: in.sessions, Detect: deps.Detect, Fingerprint: deps.Fingerprint, Now: func() time.Time { return in.now() }}
	if in.secrets.Detect == nil {
		in.secrets.Detect = secrets.Detect
	}
	if in.secrets.Fingerprint == nil {
		in.secrets.Fingerprint = store.Fingerprint
	}
	facts, err := OpenFacts(dir)
	if err != nil {
		in.logf("openbox transport: safety: drift facts disabled: %v", err)
	} else {
		in.facts = facts
		facts.Now = func() time.Time { return in.now() }
	}
	return in
}

// Stash returns the inspector's body stash.
func (in *Inspector) Stash() *Stash { return in.stash }

func (in *Inspector) logOnce(key, format string, args ...any) {
	if in.loggedOnce[key] {
		return
	}
	in.loggedOnce[key] = true
	in.logf(format, args...)
}

// inspectionOutcome runs on the inspector, never in the relay. These
// observations cannot withdraw a request that was already forwarded.
func (in *Inspector) inspectionOutcome(class string) {
	if in.dir == "" {
		return
	}
	source, mode := "evaluation_failed", "monitor"
	if class == "disabled" {
		source, mode = "proxy", "off"
	}
	evidence := decision.Input{Lane: "proxy", Modes: map[string]decision.Mode{"inspection": {Mode: mode}}, Findings: []decision.Finding{{Source: source, Check: "inspection", Class: class}}}
	if err := decision.Write(in.dir, evidence, decision.Evaluate(evidence)); err != nil {
		in.logOnce("journal", "openbox transport: safety: cannot write inspection decision")
	}
}

// resolve asks the resolver. A failure keeps inspection off.
func (in *Inspector) resolve() Switches {
	sw, err := in.switches()
	if err != nil {
		in.inspectionOutcome("inspection")
		in.logOnce("switches", "openbox transport: safety: settings unresolvable, treating safety as off: %v", err)
		return Switches{}
	}
	if !sw.Enabled {
		in.inspectionOutcome("disabled")
	}
	return sw
}

// Request inspects one request: parse, pick its session's new messages,
// record tool facts and secrets, queue scanner work. It returns the hold
// decision (recorded, never rendered).
func (in *Inspector) Request(ctx context.Context, r Request) Decision {
	sw := in.resolve()
	if !sw.Enabled {
		return Decision{}
	}
	now := in.now()
	if r.RequestID == "" {
		r.RequestID = scanner.NewRequestID()
	}
	in.statusMu.Lock()
	defer in.statusMu.Unlock()
	ps := in.status.provider(r.Provider)
	ps.LastRequestAt = now.UTC().Format(time.RFC3339)
	if !store.ValidSessionRef(r.SessionID) {
		ps.HeaderMissing++
	}
	defer in.maybeFlushLocked(now)
	if r.Undecodable {
		ps.Undecodable++
		in.inspectionOutcome("inspection")
		return Decision{}
	}
	p := Parse(r)
	if p.Unparsed {
		ps.Unparsed++
	} else {
		ps.Parsed++
		ps.lastParsed = now
	}
	ref, hookless := SessionRef(r.Provider, r.SessionID, p)
	if ref == "" {
		in.inspectionOutcome("inspection")
		in.logOnce("noref", "openbox transport: safety: no device key, hookless requests are not inspected")
		return Decision{}
	}
	provider := ProviderFor(r.Provider, hookless)
	d := in.sessions.Select(ref, p)
	ps.ColdSkipped += int64(d.ColdSkipped)
	var changed []ToolDef
	if d.ToolsChanged && len(p.Tools) > 0 {
		defs := DigestTools(p)
		ps.ToolsSeen += int64(len(defs))
		if in.facts != nil {
			if err := in.facts.Observe(provider, ref, defs); err != nil {
				in.logOnce("facts", "openbox transport: safety: drift facts: %v", err)
			}
		}
		changed = in.sessions.changedDefs(ref, defs)
	}
	recs, dec := in.secrets.Check(ref, d, RequestContext{Provider: provider, RequestID: r.RequestID, Switches: sw})
	if len(recs) > 0 {
		if err := in.append(in.dir, ref, recs); err != nil {
			in.logOnce("append", "openbox transport: safety: findings: %v", err)
		}
	}
	if in.queue != nil {
		for _, sr := range ScanRequests(ref, provider, d, p, changed) {
			in.queue.Push(sr)
		}
	}
	if r.ReplyKey != "" {
		in.rememberReply(r.ReplyKey, replyCtx{ref: ref, provider: provider, at: now})
	}
	in.status.enforce = sw.SecretEnforce
	if dec.Hold {
		in.status.holds++
	}
	return dec
}

func (in *Inspector) rememberReply(key string, c replyCtx) {
	if _, ok := in.replies[key]; !ok {
		in.replyOrder = append(in.replyOrder, key)
	}
	in.replies[key] = c
	for len(in.replyOrder) > 0 {
		oldest := in.replyOrder[0]
		old, ok := in.replies[oldest]
		if ok && len(in.replies) <= replyCap && c.at.Sub(old.at) <= replyMaxAge {
			break
		}
		in.replyOrder = in.replyOrder[1:]
		delete(in.replies, oldest)
	}
}

// Reply queues the scanner work for one reply: under its carrier header's
// session, else under the session its request resolved to.
func (in *Inspector) Reply(rp ReplyJob) {
	if !in.resolve().Enabled {
		return
	}
	in.statusMu.Lock()
	defer in.statusMu.Unlock()
	ref, provider := "", ""
	if c, ok := in.replies[rp.Key]; ok {
		delete(in.replies, rp.Key)
		if in.now().Sub(c.at) <= replyMaxAge {
			ref, provider = c.ref, c.provider
		}
	}
	if store.ValidSessionRef(rp.SessionID) {
		ref, provider = rp.SessionID, ProviderFor(rp.Provider, false)
	}
	if ref == "" || in.queue == nil {
		return
	}
	for _, sr := range ReplyRequests(rp.Shape, ref, rp.Body, rp.Cut) {
		sr.Provider = provider
		in.queue.Push(sr)
	}
}

// SubmitRequest queues a request for the worker without blocking; a full
// queue drops it and counts inspect_dropped_total. Its messages stay unseen
// and are checked with the session's next request.
func (in *Inspector) SubmitRequest(j RequestJob) bool {
	return in.submit(job{req: &j, size: len(j.Body)})
}

// SubmitReply queues a reply for the worker without blocking.
func (in *Inspector) SubmitReply(r ReplyJob) bool {
	return in.submit(job{reply: &r, size: len(r.Body)})
}

func (in *Inspector) submit(j job) bool {
	in.jobsMu.Lock()
	if len(in.jobs) >= jobCap || in.jobSize+j.size > jobBytes {
		in.jobsMu.Unlock()
		in.inspectDrop.Add(1)
		return false
	}
	in.jobs = append(in.jobs, j)
	in.jobSize += j.size
	in.jobsMu.Unlock()
	select {
	case in.wake <- struct{}{}:
	default:
	}
	return true
}

// Run is the worker: it inspects queued requests and replies in order and
// rewrites the status file at most once a minute, until ctx is done.
func (in *Inspector) Run(ctx context.Context) {
	tick := time.NewTicker(statusEvery)
	defer tick.Stop()
	defer func() { _ = in.FlushStatus() }()
	for {
		in.jobsMu.Lock()
		var next *job
		if len(in.jobs) > 0 {
			j := in.jobs[0]
			in.jobs = in.jobs[1:]
			in.jobSize -= j.size
			next = &j
		}
		in.jobsMu.Unlock()
		if next != nil {
			in.runJob(ctx, *next)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-in.wake:
		case <-tick.C:
			in.statusMu.Lock()
			if in.status.dirty {
				in.writeStatusLocked(in.now())
			}
			in.statusMu.Unlock()
		}
	}
}

// runJob runs one job; a panic is logged and the worker continues.
func (in *Inspector) runJob(ctx context.Context, j job) {
	defer func() {
		if r := recover(); r != nil {
			in.inspectionOutcome("inspection")
			in.logf("openbox transport: safety: inspection panicked (the call was forwarded unchanged)")
		}
	}()
	switch {
	case j.req != nil:
		rj := j.req
		raw := FromAttribution(rj.Method, rj.Host, rj.Path, rj.Header, rj.Body)
		req := Request{Provider: rj.Provider, SessionID: rj.SessionID, Shape: rj.Shape, Body: raw.Body,
			Window: raw.Window, RequestID: rj.RequestID, ReplyKey: rj.ReplyKey, Undecodable: raw.Undecodable}
		if in.inspectSpecial == nil || !in.inspectSpecial(ctx, req) {
			in.Request(ctx, req)
		}
	case j.reply != nil:
		in.Reply(*j.reply)
	}
}

func (in *Inspector) maybeFlushLocked(now time.Time) {
	if in.status.lastWrite.IsZero() || now.Sub(in.status.lastWrite) >= statusEvery {
		in.writeStatusLocked(now)
	}
}

func (in *Inspector) writeStatusLocked(now time.Time) {
	var dropped int64
	if in.queue != nil {
		dropped = in.queue.Dropped()
	}
	if err := in.status.write(now, dropped, in.inspectDrop.Load(), in.stash.Evicted()); err != nil {
		in.logOnce("status", "openbox transport: safety: status file: %v", err)
	}
}

// FlushStatus writes the status file now.
func (in *Inspector) FlushStatus() error {
	in.statusMu.Lock()
	defer in.statusMu.Unlock()
	var dropped int64
	if in.queue != nil {
		dropped = in.queue.Dropped()
	}
	return in.status.write(in.now(), dropped, in.inspectDrop.Load(), in.stash.Evicted())
}

func sprintf(format string, a ...any) string { return fmt.Sprintf(format, a...) }
