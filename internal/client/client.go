package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v5"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
)

const evaluatePath = "/api/v3/governance/evaluate"

// The client must match these exactly or core rejects the request.
const (
	headerAuthorization = "Authorization"
	headerSDKVersion    = "X-OpenBox-SDK-Version"
	headerUserAgent     = "User-Agent"

	// headerIdempotencyKey carries the event's idempotency key (==
	// DevEvent.EventID == metadata.event_id) as a standard request header.
	headerIdempotencyKey = "Idempotency-Key"

	// headerWorkloadToken carries the exchanged Keycloak bearer. The
	// Authorization header still carries the obx_ API key
	// (setWorkloadHeaders below), never the workload token.
	headerWorkloadToken = "X-OpenBox-Workload-Token"
)

// Fail-open: these bound delay, never whether Emit proceeds.
const (
	defaultTimeout    = 30 * time.Second
	defaultMaxRetries = 2
	defaultRetryBase  = 150 * time.Millisecond
)

// Logger sinks fail-open diagnostics: event ids, types, transport errors only;
// never secrets or content (INV-1/INV-2).
type Logger interface {
	Printf(format string, args ...any)
}

type nopLogger struct{}

func (nopLogger) Printf(string, ...any) {}

// Config configures a Client.
type Config struct {
	// QueueBinding identifies the deployment whose records this client may drain.
	QueueBinding string
	// QueueCurrent checks the original identity before a queued event is attempted.
	QueueCurrent func(did string) bool

	BaseURL string // OpenBox core base URL, e.g. https://core.openbox.ai
	APIKey  string // obx_(live|test)_… runtime key (INV-1)

	// WorkloadPrivateKey is the workload agent's RSA private key, a PEM
	// (PKCS#8) or single-line base64 DER, in either form
	// workloadauth.ParsePrivateKey accepts. Required: New parses it (and
	// builds the Authenticator) locally, before any network call.
	WorkloadPrivateKey string

	// TokenCachePath is where the workload bearer token is cached on disk;
	// "" selects an in-memory cache (lane daemons, git-action, doctor).
	TokenCachePath string

	// ContentCapture reports the content posture. Emit asks it on every event,
	// so a long-lived client (a lane daemon) follows a change to the setting
	// on the next event instead of at its next restart. Nil, or a resolver
	// that answers false, strips content before egress (INV-2). A resolver
	// that cannot read the setting must answer false: a failure errs toward
	// privacy.
	ContentCapture func() bool

	HTTP *http.Client // optional; a 30s-timeout client is built if nil

	// MaxRetries and RetryBase are *T so zero is expressible.
	MaxRetries *int
	RetryBase  *time.Duration

	Logger Logger // optional; default discards
	now    func() time.Time

	// tokens is a test seam beside now: substituting a fake tokenSource lets a
	// test drive a workload-token acquisition failure without a real
	// bootstrap/exchange round trip. Left nil, New builds a real
	// *workloadauth.Authenticator whenever WorkloadPrivateKey is set.
	tokens tokenSource
}

// tokenSource is the workload-identity acquisition seam attempt() and
// validateV3 use. *workloadauth.Authenticator satisfies it structurally.
type tokenSource interface {
	// Token returns a bearer token: fromCache=true for a cache hit, false for
	// a cold bootstrap+exchange. err is never an *httpError -- an acquisition
	// failure is not a judgment on any particular event, so it must never be
	// mistaken for one (isRefusal).
	Token(ctx context.Context) (token string, fromCache bool, err error)
	// Invalidate clears the cached token (file and/or memory), so the next
	// Token call goes cold.
	Invalidate() error
}

// Client is the shared /evaluate transport: authenticated on /api/v3 with a
// workload identity bearer.
type Client struct {
	queueBinding string
	queueCurrent func(string) bool
	baseURL      string
	apiKey       string
	tokens       tokenSource
	contentOn    func() bool
	http         *http.Client
	maxRetries   int
	retryBase    time.Duration
	log          Logger
	now          func() time.Time
}

// OnNew, when non-nil, is called at the top of every New. It is a test hook:
// New is the one constructor of a server client, so a test that sets OnNew to
// a failing function proves a code path never builds one. Production code
// never sets it; a test that does must restore nil before it returns.
var OnNew func()

// FixedContentCapture is a Config.ContentCapture resolver that always gives
// the same answer. It is for a short-lived process (one hook call) that
// resolved the setting once at its own start; a long-lived one must pass a
// resolver that reads the setting each time.
func FixedContentCapture(on bool) func() bool {
	return func() bool { return on }
}

// New builds a Client.
func New(cfg Config) (*Client, error) {
	if OnNew != nil {
		OnNew()
	}
	if cfg.BaseURL == "" {
		return nil, errors.New("client: BaseURL is required")
	}
	if err := checkBaseURL(cfg.BaseURL); err != nil {
		return nil, err
	}
	if cfg.APIKey == "" {
		return nil, errors.New("client: APIKey (obx_ runtime key) is required")
	}
	if cfg.WorkloadPrivateKey == "" {
		return nil, errors.New("client: WorkloadPrivateKey is required")
	}

	httpc := cfg.HTTP
	if httpc == nil {
		httpc = &http.Client{Timeout: defaultTimeout}
	}

	var tokens tokenSource
	if cfg.tokens != nil {
		tokens = cfg.tokens
	} else {
		// ParsePrivateKey runs inside NewAuthenticator, before any network
		// call: a malformed key fails New, never a later Emit.
		auth, aerr := workloadauth.NewAuthenticator(cfg.APIKey, cfg.WorkloadPrivateKey, cfg.TokenCachePath, cfg.BaseURL, httpc)
		if aerr != nil {
			return nil, aerr
		}
		tokens = auth
	}

	maxRetries := defaultMaxRetries
	if cfg.MaxRetries != nil {
		if *cfg.MaxRetries < 0 {
			return nil, errors.New("client: MaxRetries must not be negative")
		}
		maxRetries = *cfg.MaxRetries
	}
	retryBase := defaultRetryBase
	if cfg.RetryBase != nil {
		if *cfg.RetryBase < 0 {
			return nil, errors.New("client: RetryBase must not be negative")
		}
		retryBase = *cfg.RetryBase
	}
	var log Logger = nopLogger{}
	if cfg.Logger != nil {
		log = cfg.Logger
	}
	now := cfg.now
	if now == nil {
		now = time.Now
	}
	return &Client{
		queueBinding: cfg.QueueBinding,
		queueCurrent: cfg.QueueCurrent,
		baseURL:      strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:       cfg.APIKey,
		tokens:       tokens,
		contentOn:    cfg.ContentCapture,
		http:         workloadauth.NoRedirects(httpc),
		maxRetries:   maxRetries,
		retryBase:    retryBase,
		log:          log,
		now:          now,
	}, nil
}

// ErrDelivery reports that an event could not be delivered after retries. It
// is advisory (see Emit): the caller is never obliged to act on it, but a
// caller holding a durable copy should keep the event and retry rather than
// drop it.
var ErrDelivery = errors.New("client: event delivery failed")

// ErrUnbuildable reports that an event could not be serialized at all, so it
// was never sent and retrying it verbatim cannot help. It is distinct from
// ErrDelivery on purpose.
var ErrUnbuildable = errors.New("client: event could not be built")

// ErrRefused reports that the control plane refused this event ON ITS MERITS: a
// non-retryable 4xx that is neither 401 nor 429. Re-sending it verbatim will be
// refused again, so a durable caller may spend one of its delivery attempts on
// it. It rides ALONGSIDE ErrDelivery, never instead of it, so a caller that only
// knows ErrDelivery keeps working.
//
// It exists because the alternative -- treating every failure as a refusal --
// makes a retry cap into a timer: a transport fault or an outage would spend an
// event's whole allowance without the server ever having judged it, and the
// spool is the only copy.
//
// 401 is deliberately NOT a refusal. Core answers "invalid token or agent
// identity" for a genuinely rejected identity AND for any datastore failure
// while looking the token up, so the two are indistinguishable on the wire.
// Burning attempts on 401 would let a database hiccup delete governance
// evidence; a permanently rejected identity instead costs two cheap requests
// per event per sweep (the one cold retry post makes below), bounded by the
// retention age.
var ErrRefused = errors.New("client: control plane refused the event")

// isRefusal reports whether err is a proven, event-specific refusal. Anything
// this cannot prove -- a transport error, an exhausted 5xx, a 401, a context
// that expired mid-POST -- is not one.
func isRefusal(err error) bool {
	var he *httpError
	if !errors.As(err, &he) {
		return false // transport, or a budget that died inside the request
	}
	switch {
	case he.status == http.StatusUnauthorized: // see ErrRefused
		return false
	case he.status == http.StatusTooManyRequests: // retryable; exhausted, not refused
		return false
	default:
		return he.status >= 400 && he.status < 500
	}
}

// Emit builds the core payload from a normalized dev event and POSTs it,
// workload-identity-authenticated, to /evaluate. It is fail-open: the
// Evaluation it returns on
// any failure is the zero value, which every caller treats as allow, so a
// failure here can never block a tool call.
//   - A caller precondition (empty EventID/SessionID), which is a bug to fix;
//   - ErrDelivery, wrapping a transport failure after retries.
func (c *Client) Emit(ctx context.Context, ev DevEvent) (Evaluation, error) {
	// Both must be surfaced, not fail-open dropped; an empty one would silently
	// corrupt session grouping.
	if ev.EventID == "" {
		return Evaluation{}, errors.New("client: DevEvent.EventID is required (idempotency key)")
	}
	if ev.SessionID == "" {
		// Still required even on a continued run: runIDFor selects the minted
		// RunID when there is one and falls back to SessionID otherwise, so an
		// event with no session id has no run id either.
		return Evaluation{}, errors.New("client: DevEvent.SessionID is required (the run id falls back to it)")
	}

	// Asked per event, never cached here: the setting applies immediately.
	// stripContent copies, so the caller's event is never mutated.
	if c.contentOn == nil || !c.contentOn() {
		ev = stripContent(ev)
	}

	body, err := buildPayload(ev)
	if err != nil {
		// But it must not read as success: ErrUnbuildable tells a durable caller the
		// event is lost and not worth re-queueing, which returning nil could not.
		c.log.Printf("openbox: dropping event %s (%s): build payload: %v", ev.EventID, ev.EventType, err)
		return Evaluation{}, fmt.Errorf("%w: %v", ErrUnbuildable, err)
	}

	respBody, err := c.post(ctx, evaluatePath, body, ev.EventID)
	if err != nil {
		// Surfacing ErrDelivery lets a durable caller re-spool the event instead of
		// losing it; callers that cannot retry ignore it (see the doc comment).
		c.log.Printf("openbox: delivery failed for event %s (%s): %s", ev.EventID, ev.EventType, describeDrop(err))
		// err itself rides along wrapped (not just its describeDrop text), so
		// FailureClass can recover the *httpError/context deadline a single-attempt
		// caller (the hook spool) needs to pick a discard-ledger/halt-latch reason;
		// safe by the same INV-1 guarantee describeDrop relies on: neither
		// *httpError nor *workloadauth.Error ever carries a secret.
		if isRefusal(err) {
			// Both sentinels: ErrDelivery for every caller that re-spools, ErrRefused
			// for the one that also decides whether this cost an attempt.
			return Evaluation{}, fmt.Errorf("%w: %w: %w", ErrDelivery, ErrRefused, err)
		}
		return Evaluation{}, fmt.Errorf("%w: %w", ErrDelivery, err)
	}
	return parseEvaluation(respBody), nil
}

// retryBudget is what the linear schedule this replaced would have spent:
// sum(i*retryBase) for i in 1..maxRetries. Derived rather than configured, so
// the bound holds for whatever a caller sets and has no knob to grow through.
// It bounds delays only: counting request time would drop a retry against a
// slow control plane, which is when the retry is worth having.
func (c *Client) retryBudget() time.Duration {
	n := time.Duration(c.maxRetries)
	return n * (n + 1) / 2 * c.retryBase
}

// post delivers one signed request, retrying a retryable failure.
//
// Exponential with full jitter, not the arithmetic ramp it replaced: every hook
// on every session used to retry on the same 150/300ms schedule, so a
// recovering control plane met the whole fleet in lockstep.
//
// Retry-After is a stop signal, not a sleep. Asking for longer than the budget
// gets what the server actually wants -- no more requests -- while ErrDelivery
// re-spools the event. Waiting inline buys nothing the spool does not, and
// a hook must not hold the tool call open.
//
// A 401 gets exactly one further cold retry after the backoff loop above gives
// up, spent outside its delay budget: three parallel hooks each fetching a
// fresh token once saw core answer a spurious 401 on the first (core maps any
// datastore error during agent lookup to 401), then 200 twice more with an
// identical identity moments later. The retry forces the token cold
// (Invalidate, then one more attempt) rather than resending the same token
// verbatim, and it reuses the same idempotency key, since core rejects a 401
// before ever processing the event -- so a resend can never create a
// duplicate row. It is skipped once the caller's own ctx has already expired,
// since that retry could add nothing attempt's own ctx.Err() path does not
// already produce.
func (c *Client) post(ctx context.Context, path string, body []byte, idemKey string) ([]byte, error) {
	// Each delay is drawn from [0, 2*interval], and the intervals are
	// retryBase/2 then retryBase thereafter, so the worst-case sum is
	// base*(2n-1) against the ramp's base*n(n+1)/2 -- equal at the default two
	// retries, below it for more. The expected sum is half the old schedule.
	b := &budgetedBackOff{remaining: c.retryBudget(), inner: backoff.NewExponentialBackOff()}
	b.inner.InitialInterval = c.retryBase / 2
	b.inner.RandomizationFactor = 1
	b.inner.Multiplier = 2
	b.inner.MaxInterval = c.retryBase

	respBody, err := backoff.Retry(ctx, func() ([]byte, error) {
		respBody, retryable, err := c.attempt(ctx, path, body, idemKey)
		switch {
		case err == nil:
			return respBody, nil
		case !retryable:
			return nil, backoff.Permanent(err)
		}
		var he *httpError
		if errors.As(err, &he) && he.retryAfter > 0 {
			if he.retryAfter > b.remaining {
				// Longer than what is left of the budget. Giving up is the half of
				// Retry-After that protects the server, and it is the half that
				// matters: ErrDelivery re-spools the event for the next flush.
				return nil, backoff.Permanent(err)
			}
			b.remaining -= he.retryAfter
			return nil, &backoff.RetryAfterError{Duration: he.retryAfter}
		}
		return nil, err
	},
		backoff.WithBackOff(b),
		backoff.WithMaxTries(uint(c.maxRetries)+1),
		// Off explicitly. It bounds total elapsed, request time included, which
		// would drop a retry against a slow control plane -- when the retry is
		// worth having. The budget below bounds the delays and nothing else.
		backoff.WithMaxElapsedTime(0),
	)
	if err == nil {
		return respBody, nil
	}

	// One cold retry on a 401, outside the backoff budget: 3 parallel hooks
	// each fetching a fresh token once saw core answer a spurious 401 (core
	// maps any datastore error during agent lookup to 401) on the first, then
	// 200 twice more 0.3s later with an identical identity. Only when the
	// caller's own context is still alive -- a retry into an already-canceled
	// ctx would just re-derive the same "context canceled" failure attempt
	// already produces, spending a token invalidation for nothing.
	var he *httpError
	if errors.As(err, &he) && he.status == http.StatusUnauthorized && ctx.Err() == nil {
		_ = c.tokens.Invalidate()
		respBody2, _, err2 := c.attempt(ctx, path, body, idemKey)
		return respBody2, err2
	}
	return nil, err
}

// budgetedBackOff spends a fixed delay budget and then stops. The clamp has to
// be cumulative: checking each Retry-After against the whole budget lets a
// server spend it once per attempt, and backoff/v5 resets its ramp on every
// RetryAfterError. Retry-After is attacker-influenceable under an impersonated
// control plane, so this is the DoS bound, and a bound that resets is not one.
type budgetedBackOff struct {
	remaining time.Duration
	inner     *backoff.ExponentialBackOff
}

func (b *budgetedBackOff) Reset() { b.inner.Reset() }

// NextBackOff returns backoff.Stop once the budget cannot cover another delay,
// which ends the retry loop with the last error rather than waiting anyway.
func (b *budgetedBackOff) NextBackOff() time.Duration {
	next := b.inner.NextBackOff()
	if next == backoff.Stop || next > b.remaining {
		return backoff.Stop
	}
	b.remaining -= next
	return next
}

// attempt acquires a workload bearer token and POSTs the workload envelope. A
// token-acquisition failure is returned verbatim -- NEVER wrapped in an
// *httpError -- so isRefusal can never mistake it for a proven, event-specific
// refusal (it is not one: the control plane never saw the event). It is
// retryable iff the *workloadauth.Error says Transient.
//
// A 401 is never resent from inside this function's own retry classification:
// retryable is false here, cached token or not, which is what stops post's
// backoff loop from resending it on the same (possibly still-stale) token. A
// cached token's 401 invalidates the cache (file and memory) here so a
// resend, if any, goes cold; a fresh token's 401 invalidates nothing yet,
// since there is nothing stale to evict at this point. post itself still owns
// one further cold retry outside the backoff budget (see post's doc comment):
// it invalidates unconditionally and calls attempt a second time with a
// forced-cold token.
func (c *Client) attempt(ctx context.Context, path string, body []byte, idemKey string) (respBody []byte, retryable bool, err error) {
	tokenStart := time.Now()
	token, fromCache, terr := c.tokens.Token(ctx)
	observeToken(fromCache, tokenStart, terr)
	if terr != nil {
		var werr *workloadauth.Error
		retryable = errors.As(terr, &werr) && werr.Transient
		return nil, retryable, terr
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.setWorkloadHeaders(req.Header, token)
	if idemKey != "" {
		req.Header.Set(headerIdempotencyKey, idemKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, true, err // network/transport error; retryable
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return rb, false, nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		if fromCache {
			_ = c.tokens.Invalidate()
		}
		return nil, false, &httpError{path: path, status: resp.StatusCode, body: string(rb)}
	}
	retryable = resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests
	ra, _ := parseRetryAfter(resp.Header.Get("Retry-After"), c.now())
	return nil, retryable, &httpError{path: path, status: resp.StatusCode, body: string(rb), retryAfter: ra}
}

// parseRetryAfter reads both forms RFC 9110 allows: delta-seconds, and an
// HTTP-date. The header was read nowhere in this repo, so a 429 saying "come
// back in a minute" was retried 150ms later.
func parseRetryAfter(h string, now time.Time) (time.Duration, bool) {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(h); err == nil {
		if secs <= 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(h); err == nil {
		if d := t.Sub(now); d > 0 {
			return d, true
		}
		return 0, false
	}
	return 0, false
}

// ClassAgentInactive is the failure class of an agent core refuses as
// disabled (agents.status inactive): its bootstrap answers 403 with this
// reason_code, which is also the class's name. Not transient -- the agent stays
// off until an admin or a re-granted role restores it -- so it earns no
// in-pass retry. A gate's own escalation requeues its record like a 401; a
// drain records the failure and discards the event like any other.
const ClassAgentInactive = "agent_inactive"

// FailureClass classifies why Emit's error means core did not accept an
// event, coarse enough for a discard-ledger line or a halt-latch reason
// without ever naming request/response content (INV-2): "unbuildable" (never
// sent at all), "401", "429", "5xx", "4xx" (a proven refusal that is none of
// the above), "timeout" (the attempt's own deadline, not the caller's), or
// "agent_inactive" (core refuses the agent as disabled, at bootstrap), or
// "network" (anything else: DNS, dial, TLS, a token acquisition fault). "" for
// a nil err, which every caller treats as no failure.
//
// Order matters: ErrUnbuildable is checked before *httpError because a build
// failure never reaches the wire at all, and context.DeadlineExceeded is
// checked before the network fallback because a *url.Error wrapping it is
// still "no status code", the same shape a dial failure has.
func FailureClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrUnbuildable):
		return "unbuildable"
	}
	// Before the deadline and network fallbacks: a bootstrap refusal carries
	// no *httpError, and without this a disabled agent reads as an outage.
	var we *workloadauth.Error
	if errors.As(err, &we) && we.Stage == workloadauth.StageBootstrap && we.Reason == ClassAgentInactive {
		return ClassAgentInactive
	}
	var he *httpError
	if errors.As(err, &he) {
		switch {
		case he.status == http.StatusUnauthorized:
			return "401"
		case he.status == http.StatusTooManyRequests:
			return "429"
		case he.status >= 500:
			return "5xx"
		default:
			return "4xx"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "network"
}

// RetryableDelivery reports whether a failed Emit earns its event the one
// delivery retry a drainer allows before halting the run: only a transient
// fault, where core timed out, was unreachable, or answered 5xx. A 401, a
// 429, any other 4xx and an unbuildable event halt on the first failure.
// Only an ErrDelivery qualifies, so a caller's own precondition error is
// never resent.
func RetryableDelivery(err error) bool {
	if !errors.Is(err, ErrDelivery) {
		return false
	}
	switch FailureClass(err) {
	case "timeout", "network", "5xx":
		return true
	case ClassAgentInactive:
		// Explicit, not merely absent from the list above: the 60 s negative
		// bootstrap cache would answer a retry the same way.
		return false
	}
	return false
}

type httpError struct {
	path   string
	status int
	body   string
	// retryAfter is what the server asked for, zero when it asked for nothing.
	// It is never trusted as a duration to sleep: post clamps it against the
	// retry budget, which is also the bound on what an impersonated control
	// plane could make a hook wait.
	retryAfter time.Duration
}

func (e *httpError) Error() string {
	return e.path + " returned HTTP " + strconv.Itoa(e.status) + ": " + truncate(e.body, 256)
}

func checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("client: invalid BaseURL: %w", err)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
		return fmt.Errorf("client: refusing plaintext http:// to non-loopback host %q; "+
			"the bearer key would be sent in the clear (INV-1); use https", u.Hostname())
	default:
		return fmt.Errorf("client: BaseURL scheme must be https (or http on loopback), got %q", u.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	switch host {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// setWorkloadHeaders writes the request envelope: Accept, the obx_ API key on
// Authorization, the exchanged workload bearer, the SDK identity, and
// (separately, by the caller) an idempotency key when there is one. It sets
// no DID, signature or body-hash header -- pinned by
// TestEmitSendsWorkloadEnvelopeOnV3, since a request carries no attribution
// coordinate at all (the DID is derived in memory and never sent).
func (c *Client) setWorkloadHeaders(h http.Header, workloadToken string) {
	h.Set("Accept", "application/json")
	h.Set(headerAuthorization, "Bearer "+c.apiKey)
	h.Set(headerWorkloadToken, workloadToken)
	h.Set(headerSDKVersion, workloadauth.SDKVersion)
	h.Set(headerUserAgent, "OpenBox-SDK/"+workloadauth.SDKVersion)
}

// QueueBinding is the local-only deployment fingerprint pinned at construction.
func (c *Client) QueueBinding() string { return c.queueBinding }

// AcceptsQueued checks the local envelope before the delivery attempt.
func (c *Client) AcceptsQueued(binding, did string) bool {
	if c.queueCurrent == nil {
		return binding == "" && c.queueBinding == ""
	}
	return binding != "" && binding == c.queueBinding && c.queueCurrent(did)
}
