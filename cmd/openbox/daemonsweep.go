package main

import (
	"context"
	"io"
	"log"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// traceRawCapture is the gateway.WithRawObserver callback every relay lane
// (gateway.go, transport.go) wires: it is the one place a RAW,
// pre-redaction request/response body reaches the local trace. Capture is
// resolved for the attributed provider; unknown providers retain no content.
// The trace writer still redacts every retained string.
func traceRawCapture(c gateway.RawCapture) {
	session, run := rawSessionKey(c)
	p, _, attributed := attributeRelayed(hostOf(c.URL), c.RequestHeaders)
	if sessionRecordingExcluded(p, session) {
		return
	}
	if _, chat := sessionkey.BrowserKey(hostOf(c.URL), pathOf(c.URL), c.RequestBody, c.ConversationKey); chat {
		p = sessionkey.ChatProvider(session)
	} else if !attributed {
		p = ""
	}
	capture := timelineCaptureFor(string(p))
	record := trace.Record{
		Provider:  string(p),
		Stage:     trace.StageCapture,
		Outcome:   "raw",
		SessionID: session,
		RunID:     run,
		Detail: map[string]any{
			"request_id":       c.ResponseHeaders[upstreamRequestIDHeader],
			"method":           c.Method,
			"url":              trace.BodyWithCapture(c.URL, capture),
			"status":           c.Status,
			"request_headers":  trace.JSONWithCapture(c.RequestHeaders, capture),
			"response_headers": trace.JSONWithCapture(c.ResponseHeaders, capture),
			"request_body":     trace.BodyWithCapture(c.RequestBody, capture),
			"response_body":    trace.BodyWithCapture(c.ResponseBody, capture),
		},
	}
	if c.CaptureFailure != "" {
		record.Detail["capture_failure"] = c.CaptureFailure
	}
	trace.Emit(record)
}

// upstreamRequestIDHeader is the upstream's own id for a relayed call, the
// same one the lane emitters build a call's activity id from.
const upstreamRequestIDHeader = "Request-Id"

// rawSessionKey names the session a raw capture belongs to, and the run it
// belongs to now, by the same resolution the halt latch uses
// (haltDecorator.haltedRun): the provider's carrier header and that
// session's current run for a tool session, else a claude.ai conversation's
// key, which is both (a chat has no runs). "", "" when neither resolves,
// which leaves the record findable only by time.
func rawSessionKey(c gateway.RawCapture) (session, run string) {
	host, path := hostOf(c.URL), pathOf(c.URL)
	if key, ok := sessionkey.BrowserKey(host, path, c.RequestBody, c.ConversationKey); ok {
		key = sessionkey.CompletedChatKey(key, c.ResponseBody)
		return key, key
	}
	if _, sessionID, ok := attributeRelayed(host, c.RequestHeaders); ok {
		return sessionID, haltDecoratorRunID(sessionID)
	}
	return "", ""
}

// traceSweepInterval is every lane daemon's own periodic housekeeping tick:
// prune trace days past the configured local retention window (the safety
// net for a day the store never ingested; ingested days are deleted by the
// continuous ingest, readindex.RetireJournalsIfDue).
// A hook process never sweeps (its own 30s budget is too tight for I/O this
// package does not need on the hot path); a long-lived daemon is the one
// place a ticker like this is cheap and correct.
const traceSweepInterval = time.Hour

// indexIngestInterval is how often a lane daemon brings the read index up
// to date, so read verbs find a fresh heartbeat (readindex.HeartbeatFresh)
// and skip ingesting. A tick with nothing new stats the sources and opens
// none of them.
const indexIngestInterval = 2 * time.Second

// runTraceSweeps sweeps once at startup, then on the hour, and ingests the
// read index every indexIngestInterval, for the life of ctx. Errors are
// logged and swallowed -- background hygiene, never a reason to stop
// serving a lane -- and a trace directory that was never configured
// (trace.Dir() == "") sweeps a Writer whose Emit already no-ops, so this is
// safe to start unconditionally.
func runTraceSweeps(ctx context.Context, logger *log.Logger) {
	sweepOnce(logger, time.Now())
	ingester := &indexIngester{logger: logger}
	defer ingester.close()
	sweeps := time.NewTicker(traceSweepInterval)
	defer sweeps.Stop()
	ingests := time.NewTicker(indexIngestInterval)
	defer ingests.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ingests.C:
			ingester.tick(time.Now())
		case <-sweeps.C:
			sweepOnce(logger, time.Now())
		}
	}
}

// indexIngester is a daemon's continuous ingest. It keeps the store open
// between ticks and logs an error only when it differs from the last one:
// the daemon's log is traced, so a repeated line would grow the trace every
// tick.
type indexIngester struct {
	logger        *log.Logger
	db            *readindex.DB
	lastErr       string
	lastRetireErr string
	lastDocErr    string
}

// tick runs one ingest. After a pass that completed (it wrote the heartbeat,
// whatever sources it could not read), it deletes the journals the store has
// fully ingested, at most once a minute, and rebuilds the desktop's
// documents. Only the store itself failing closes it, to reopen next tick in
// case the file was replaced underneath. The hourly housekeeping and the
// trace sweep stay on sweepOnce.
func (g *indexIngester) tick(now time.Time) {
	home, err := devconfig.Home()
	if err != nil {
		indexNoHome.Do(func() { g.logger.Printf("openbox: local store: no home, skipping") })
		return
	}
	release, ok := transferMaintenance(home)
	if !ok {
		return
	}
	defer release()

	if g.db == nil {
		if g.db, err = readindex.Open(home); err != nil {
			g.db = nil
			g.report(err)
			return
		}
	}
	src := daemonIndexSources(home)
	ran, err := g.db.Ingest(src, now)
	g.report(err)
	if readindex.StoreFailed(err) {
		g.close()
		return
	}
	if ran && readindex.PassComplete(err) {
		g.retire(src, now)
		g.rebuildDocs(home, now)
	}
}

// rebuildDocs brings the desktop's cached documents up to date with this
// pass, logging an error only when it differs from the last one.
func (g *indexIngester) rebuildDocs(home string, now time.Time) {
	_, err := rebuildDocCache(g.db, home, now)
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg != g.lastDocErr && msg != "" {
		g.logger.Printf("openbox: local store: desktop documents: %v", err)
	}
	g.lastDocErr = msg
}

// retire deletes the journals the store has fully ingested when the last
// retirement, by this or any process, is a minute old (or the clock went
// back past it), and logs one line for a pass that deleted any.
func (g *indexIngester) retire(src readindex.Sources, now time.Time) {
	removed, err := g.db.RetireJournalsIfDue(src, now)
	if len(removed) > 0 {
		g.logger.Printf("openbox: local store: deleted %d ingested journal(s)", len(removed))
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg != g.lastRetireErr && msg != "" {
		g.logger.Printf("openbox: local store: deleting ingested journals: %v", err)
	}
	g.lastRetireErr = msg
}

func (g *indexIngester) report(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg != g.lastErr && msg != "" {
		g.logger.Printf("openbox: local store: %v", err)
	}
	g.lastErr = msg
}

func (g *indexIngester) close() {
	if g.db != nil {
		_ = g.db.Close()
		g.db = nil
	}
}

// daemonIndexSources is indexSources with the daemon's own trace directory,
// for a pass that writes the heartbeat.
func daemonIndexSources(home string) readindex.Sources {
	src := indexSources(home)
	src.Heartbeat = true
	if dir := trace.Dir(); dir != "" {
		src.TraceDir = dir
	}
	return src
}

// startTraceSweeps runs the sweeps in the background and returns a func that
// stops them and waits for an ingest or sweep in flight to finish, so a
// daemon never exits while the read index is still being written.
func startTraceSweeps(ctx context.Context, logger *log.Logger) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runTraceSweeps(ctx, logger)
	}()
	return func() {
		cancel()
		<-done
	}
}

// indexNoHome logs once per process that a daemon with no home skips the
// read index.
var indexNoHome sync.Once

// sweepOnce is one hourly tick: housekeeping, then bring the read index up
// to date, then sweep the trace. The index is ingested before the sweep so a
// day is stored before the sweep's retention prune can delete it. Every lane
// daemon ticks; the ingest lock lets one of them do the work.
func sweepOnce(logger *log.Logger, now time.Time) {
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	release, ok := transferMaintenance(home)
	if !ok {
		return
	}
	defer release()
	housekeeping(logger, now)
	ingestIndex(logger, now)
	w := &trace.Writer{Dir: trace.Dir()}
	if err := w.Sweep(devconfig.RetentionDays()); err != nil {
		logger.Printf("openbox: trace sweep: %v", err)
	}
}

// housekeeping is the hourly work beside the sweep: alignment reconcile,
// FinOps maintenance and the intervention sweep. A variable so a test can
// see which tick runs it.
var housekeeping = func(logger *log.Logger, now time.Time) {
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	if db, _, err := openIndex(home, now, readindex.IngestIfStale); err == nil {
		_, _ = reconcileAlignment(home, now, db)
		_ = db.Close()
	} else {
		logger.Printf("openbox: alignment reconcile: %v", err)
	}
	if store, err := finops.Open(home, finopsRetention()); err == nil {
		if err := store.Maintain(now); err != nil {
			logger.Printf("openbox: finops maintenance: %v", err)
		}
		_ = store.Close()
	}
	if err := intervention.Sweep(home, now, devconfig.RetentionWindow()); err != nil {
		logger.Printf("openbox: alignment sweep: %v", err)
	}
}

func ingestIndex(logger *log.Logger, now time.Time) {
	g := &indexIngester{logger: logger}
	defer g.close()
	g.tick(now)
}

// traceLogTee wraps a daemon's own log writer so every line it writes ALSO
// becomes a trace.StageLog record -- every existing logger.Printf call site
// is traced for free, with no change at the call site. w is still written
// exactly as before; tracing is additive and, like every trace.Emit, never
// blocks the caller on I/O failure.
type traceLogTee struct {
	w io.Writer
}

func (t traceLogTee) Write(p []byte) (int, error) {
	trace.Emit(trace.Record{
		Stage:  trace.StageLog,
		Detail: map[string]any{"line": string(p)},
	})
	return t.w.Write(p)
}

// tracedLogger is the one place a lane daemon builds its *log.Logger, so
// every daemon's warnings and diagnostics land in the trace the same way.
func tracedLogger(w io.Writer, prefix string, flag int) *log.Logger {
	return log.New(traceLogTee{w: w}, prefix, flag)
}
