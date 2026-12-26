package scanner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// DefaultRegexp2Budget is the regexp2 time one request may spend.
const DefaultRegexp2Budget = 2 * time.Second

// Scanner-authored rule ids for unavailable findings.
const (
	RuleDropped = "openbox.scanner.dropped"
	RuleTimeout = "openbox.scanner.timeout"
	RuleBudget  = "openbox.scanner.budget"
)

// Server is the resident scanner.
type Server struct {
	Dir           string
	Engine        *atr.Engine
	Logger        *slog.Logger
	BinaryVersion string
	CompileMS     int64
	// RecordCoverage receives terminal tool-result claim outcomes for local reporting.
	RecordCoverage func(provider, sessionRef string, outcome ScanOutcome)
	// Regexp2Budget overrides DefaultRegexp2Budget.
	Regexp2Budget time.Duration
	// UID is the only peer uid accepted; nil means the current account.
	// Windows verifies the account SID before mapping it to os.Getuid().
	UID *int
	// IdleRelease, when positive, hands the heap's free pages back to the OS
	// once the queue has been empty this long after a scan. Zero leaves it
	// to the Go runtime's background scavenger, which returns little.
	IdleRelease time.Duration
	// ReleaseMemory is what IdleRelease calls; nil means debug.FreeOSMemory.
	ReleaseMemory func()

	once         sync.Once
	q            *queue
	dd           *dedupe
	started      time.Time
	engine       *atr.Engine
	regexpBudget time.Duration
	device       *store.Device
	admitMu      sync.Mutex
	enqSeq       int64
	pending      map[int64]struct{}
	doneMu       sync.Mutex
	doneCond     *sync.Cond
	dropped      atomic.Int64
	overspent    atomic.Int64
	written      atomic.Int64
	workerWG     sync.WaitGroup
	stopWork     context.CancelFunc
	lastWork     atomic.Int64 // unix nanos when the worker last finished a job
	unreleased   atomic.Bool  // a job ran since the last idle release
	scanning     atomic.Bool  // the worker is inside process
}

func (s *Server) init() {
	s.once.Do(func() {
		s.q = newQueue()
		s.dd = newDedupe(time.Now)
		s.started = time.Now()
		s.engine, s.regexpBudget = s.Engine, s.budget()
		if s.engine != nil && s.engine.Tag() != "" {
			s.dd.version = s.engine.CorpusVersion()
		}
		s.pending = make(map[int64]struct{}, MaxQueueJobs+2)
		s.doneCond = sync.NewCond(&s.doneMu)
		if s.Logger == nil {
			s.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		}
	})
}

func (s *Server) uid() int {
	if s.UID != nil {
		return *s.UID
	}
	return os.Getuid()
}

func (s *Server) budget() time.Duration {
	if s.Regexp2Budget > 0 {
		return s.Regexp2Budget
	}
	return DefaultRegexp2Budget
}

// Listen prepares account-private safety state (0700/0600 on Unix, inherited
// private DACLs on Windows). A socket is removed only when nothing answers.
func Listen(dir, socket string) (net.Listener, error) {
	if err := ValidateSocketPath(socket); err != nil {
		return nil, err
	}
	if err := store.EnsurePrivateDir(dir); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(socket); err == nil {
		if c, err := net.DialTimeout("unix", socket, 200*time.Millisecond); err == nil {
			c.Close()
			return nil, fmt.Errorf("scanner: %s is already served by another process", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, fmt.Errorf("scanner: remove stale socket: %w", err)
		}
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("scanner: listen %s: %w", socket, err)
	}
	// Windows inherits the safety directory DACL; chmod cannot restrict accounts.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(socket, 0o600); err != nil {
			ln.Close()
			return nil, fmt.Errorf("scanner: chmod socket: %w", err)
		}
	}
	return ln, nil
}

// Serve accepts connections until ctx is done, then stops accepting. Queued
// work keeps running; Wait finishes it.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.init()
	if s.engine == nil {
		return errors.New("scanner: no engine")
	}
	device, err := store.EnsureDevice(s.Dir)
	if err != nil {
		return err
	}
	s.device = device
	workCtx, stopWork := context.WithCancel(context.Background())
	s.stopWork = stopWork
	s.workerWG.Add(1)
	go func() {
		defer s.workerWG.Done()
		s.work(workCtx)
	}()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	if s.IdleRelease > 0 {
		go s.releaseWhenIdle(ctx)
	}
	var conns sync.WaitGroup
	defer func() {
		conns.Wait()
		s.q.close() // the worker stops once the queue is empty
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			stopWork()
			return fmt.Errorf("scanner: accept: %w", err)
		}
		conns.Add(1)
		go func() {
			defer conns.Done()
			s.serveConn(ctx, c)
		}()
	}
}

// Wait finishes queued work until ctx is done.
func (s *Server) Wait(ctx context.Context) error {
	s.init()
	done := make(chan struct{})
	go func() {
		s.workerWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		// Grace spent: abandon what is still queued.
		if s.stopWork != nil {
			s.stopWork()
		}
		s.q.wake()
		return ctx.Err()
	}
	if s.stopWork != nil {
		s.stopWork()
	}
	return nil
}

func (s *Server) serveConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	// A stop closes idle connections at once instead of waiting out their
	// read deadline.
	closed := make(chan struct{})
	defer close(closed)
	go func() {
		select {
		case <-ctx.Done():
			c.Close()
		case <-closed:
		}
	}()
	uc, ok := c.(*net.UnixConn)
	if !ok {
		s.Logger.Warn("scanner: refused a non-unix connection")
		return
	}
	uid, err := peerUID(uc)
	if err != nil || uid != s.uid() {
		s.Logger.Warn("scanner: refused a peer", "peer_uid", uid, "err", err)
		return
	}
	r := bufio.NewReaderSize(c, 64<<10)
	w := bufio.NewWriter(c)
	for {
		_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
		line, err := readLine(r, MaxLine)
		if errors.Is(err, errTooLarge) {
			s.reply(w, Reply{V: ProtocolVersion, OK: false, Error: &ErrorBody{Code: CodeTooLarge, Message: "request line over 8 MiB"}})
			return
		}
		if err != nil {
			return
		}
		rep := s.handle(ctx, line)
		if !s.reply(w, rep) {
			return
		}
	}
}

var errTooLarge = errors.New("line too large")

// readLine reads one newline-terminated line of at most max bytes.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > max+1 {
			return nil, errTooLarge
		}
		buf = append(buf, chunk...)
		if err == nil {
			return bytes.TrimRight(buf, "\r\n"), nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			if len(buf) > 0 && errors.Is(err, io.EOF) {
				return bytes.TrimRight(buf, "\r\n"), nil
			}
			return nil, err
		}
	}
}

func (s *Server) reply(w *bufio.Writer, rep Reply) bool {
	b, err := json.Marshal(rep)
	if err != nil {
		return false
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		return false
	}
	return w.Flush() == nil
}

func (s *Server) handle(ctx context.Context, line []byte) Reply {
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return Reply{V: ProtocolVersion, Error: &ErrorBody{Code: CodeBadRequest, Message: "not a JSON request"}}
	}
	rep := Reply{V: ProtocolVersion, ID: req.ID}
	if !idPattern.MatchString(req.ID) {
		rep.ID = ""
	}
	if err := req.Validate(); err != nil {
		rep.Error = &ErrorBody{Code: CodeBadRequest, Message: truncate(err.Error(), 128)}
		return rep
	}
	switch req.Op {
	case OpStatus:
		st := s.Status()
		rep.OK, rep.Status = true, &st
	case OpDrain:
		wait := time.Duration(req.DeadlineMS) * time.Millisecond
		if req.CoverageRef != "" {
			outcome := s.dd.wait(ctx, req.SessionRef, req.CoverageRef, wait)
			rep.OK, rep.Coverage = true, &outcome
		} else if s.waitDone(ctx, s.latestSeq(), wait) {
			rep.OK = true
		} else {
			rep.Error = &ErrorBody{Code: CodeInternal, Message: "deadline passed with work unfinished"}
		}
	case OpEnqueue:
		return s.enqueue(req, rep)
	}
	return rep
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func (s *Server) enqueue(req Request, rep Reply) Reply {
	j, err := s.resolveJob(req)
	if err != nil {
		code := CodeBadRequest
		if errors.Is(err, errTooLarge) {
			code = CodeTooLarge
		}
		rep.Error = &ErrorBody{Code: code, Message: truncate(err.Error(), 128)}
		return rep
	}
	var key coverageKey
	if s.engine != nil {
		key = s.dd.key(j)
	}
	// The queue and sequence registry share admission order. A dropped
	// job releases its claim before any new admission can discover it.
	s.admitMu.Lock()
	claim, outcome, duplicate := s.dd.admit(req.SessionRef, key)
	if req.WantCoverage {
		rep.Coverage = &outcome
	}
	if duplicate {
		s.admitMu.Unlock()
		rep.OK, rep.Duplicate = true, true
		return rep
	}
	j.claim = claim
	s.begin(j)
	dropped, depth := s.q.push(j)
	droppedOutcomes := make([]ScanOutcome, len(dropped))
	for i, d := range dropped {
		s.dropped.Add(1)
		droppedOutcomes[i] = s.dd.finish(d.claim, ScanDropped, nil)
		s.markDone(d.seq)
	}
	s.admitMu.Unlock()
	for i, d := range dropped {
		s.recordCoverage(d, droppedOutcomes[i])
		s.writeUnavailable(d, RuleDropped)
	}
	rep.OK, rep.Queued, rep.Depth = true, true, &depth
	return rep
}

// resolveJob resolves each bounded block before a claim can be made. On
// error, the sender owns any inbox files the scanner has not opened.
func (s *Server) resolveJob(req Request) (*job, error) {
	j := &job{req: req}
	for _, b := range req.Blocks {
		text := b.Text
		if b.File != "" {
			var err error
			text, err = s.readInbox(b.File)
			if err != nil {
				return nil, err
			}
		}
		if j.size+len(text) > MaxQueueBytes {
			return nil, fmt.Errorf("%w: resolved blocks exceed the queue byte limit", errTooLarge)
		}
		j.blocks = append(j.blocks, atr.Block{Field: b.Field, Text: text, Truncated: b.Truncated})
		j.size += len(text)
	}
	j.req.Blocks = nil // the text is held once, in j.blocks
	return j, nil
}

// readInbox reads and deletes a block file. It must sit directly in this
// scanner's inbox, be a regular file owned by the scanner's uid and hold at
// most 4 MiB.
func (s *Server) readInbox(path string) (string, error) {
	clean := filepath.Clean(path)
	if filepath.Dir(clean) != filepath.Clean(store.InboxDir(s.Dir)) {
		return "", fmt.Errorf("file %s is not in this scanner's inbox", filepath.Base(clean))
	}
	fi, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("inbox file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("inbox file is not a regular file")
	}
	f, err := os.Open(clean)
	if err != nil {
		return "", fmt.Errorf("inbox file: %w", err)
	}
	defer f.Close()
	if owner, err := fileOwner(f); err != nil || owner != s.uid() {
		return "", errors.New("inbox file is not owned by the scanner's user")
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(fi, opened) {
		return "", errors.New("inbox file changed during open")
	}
	defer func() {
		// Windows cannot delete a file while this read handle is open.
		_ = f.Close()
		if current, err := os.Lstat(clean); err == nil && os.SameFile(opened, current) {
			_ = os.Remove(clean)
		}
	}()
	size := opened.Size()
	if size > MaxBlockText {
		return "", errors.New("inbox file over 4 MiB")
	}
	// The extra byte detects a file growing after Stat while keeping the
	// allocation bounded. Producers close a complete inbox file before sending.
	b := make([]byte, int(size)+1)
	n, err := f.ReadAt(b, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("inbox file: %w", err)
	}
	if int64(n) != size {
		return "", errors.New("inbox file changed during read")
	}
	return string(b[:n]), nil
}

func (s *Server) begin(j *job) {
	s.doneMu.Lock()
	defer s.doneMu.Unlock()
	s.enqSeq++
	j.seq = s.enqSeq
	s.pending[j.seq] = struct{}{}
}

func (s *Server) latestSeq() int64 {
	s.doneMu.Lock()
	defer s.doneMu.Unlock()
	return s.enqSeq
}

func (s *Server) markDone(seq int64) {
	s.doneMu.Lock()
	defer s.doneMu.Unlock()
	delete(s.pending, seq)
	s.doneCond.Broadcast()
}

// waitDone waits until every job up to seq has finished, or d passes.
func (s *Server) waitDone(ctx context.Context, seq int64, d time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		s.doneMu.Lock()
		defer s.doneMu.Unlock()
		s.doneCond.Broadcast()
	})
	defer stop()
	s.doneMu.Lock()
	defer s.doneMu.Unlock()
	for s.hasEarlierWork(seq) {
		if ctx.Err() != nil {
			return false
		}
		s.doneCond.Wait()
	}
	return true
}

func (s *Server) hasEarlierWork(seq int64) bool {
	for pending := range s.pending {
		if pending <= seq {
			return true
		}
	}
	return false
}

// work is the single worker: one job at a time, each fanned out by the
// engine's own workers.
func (s *Server) work(ctx context.Context) {
	for {
		j := s.q.pop(ctx)
		if j == nil {
			return
		}
		s.scanning.Store(true)
		s.process(ctx, j)
		s.scanning.Store(false)
		s.lastWork.Store(time.Now().UnixNano())
		s.unreleased.Store(true)
		s.markDone(j.seq)
	}
}

// releaseWhenIdle returns freed heap to the OS once per idle period. A busy
// session grows the heap to its GC goal, and the runtime's scavenger keeps
// most of that resident after the work ends; one forced release after the
// queue has drained brings the footprint back near the live set (the
// compiled rules). It costs one full GC, paid while nothing is waiting.
func (s *Server) releaseWhenIdle(ctx context.Context) {
	release := s.ReleaseMemory
	if release == nil {
		release = debug.FreeOSMemory
	}
	tick := s.IdleRelease / 4
	if tick < 10*time.Millisecond {
		tick = 10 * time.Millisecond
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !s.unreleased.Load() || s.scanning.Load() || s.q.depth() > 0 {
			continue
		}
		last := s.lastWork.Load()
		if time.Since(time.Unix(0, last)) < s.IdleRelease {
			continue
		}
		s.unreleased.Store(false)
		if s.lastWork.Load() != last {
			// A job finished in between: its garbage waits for the next period.
			s.unreleased.Store(true)
			continue
		}
		release()
	}
}

func (s *Server) process(ctx context.Context, j *job) {
	if ctx.Err() != nil {
		s.recordCoverage(j, s.dd.finish(j.claim, ScanFailed, nil))
		return
	}
	budget := atr.NewBudget(s.regexpBudget)
	scan := s.engine.ScanCheckpointWithCoverage(atr.WithBudget(ctx, budget), j.req.Checkpoint, j.req.Tool, j.blocks, j.req.SkipCategories)
	state := ScanCompleted
	if scan.Truncated {
		state = ScanPartial
	}
	if scan.Unavailable || budget.Exceeded() || ctx.Err() != nil {
		state = ScanFailed
	}
	var recs []store.Record
	var rules []string
	for _, m := range scan.Matches {
		if m.Unavailable {
			continue
		}
		rule := s.engine.Rule(m.RuleID)
		if rule == nil || s.device == nil {
			state = ScanFailed
			continue
		}
		fp, keyID := s.device.Fingerprint("atr", m.Text)
		rules = append(rules, m.RuleID)
		recs = append(recs, s.record(j, m.RuleID, rule.Category, rule.Severity, "watched", fp, keyID, m.Truncated))
	}
	if scan.TimedOut {
		recs = append(recs, s.unavailableRecord(j, RuleTimeout))
	}
	if budget.Exceeded() {
		s.overspent.Add(1)
		recs = append(recs, s.unavailableRecord(j, RuleBudget))
	}
	if err := s.append(j.req.SessionRef, recs, j.req.ToolUseID != "" && j.req.Checkpoint == atr.CheckpointToolResult); err != nil {
		state, rules = ScanFailed, nil
	}
	if ctx.Err() != nil {
		state = ScanFailed
	}
	s.recordCoverage(j, s.dd.finish(j.claim, state, rules))
}

func (s *Server) recordCoverage(j *job, outcome ScanOutcome) {
	if s.RecordCoverage != nil && outcome.Ref != "" && j.req.Checkpoint == atr.CheckpointToolResult {
		s.RecordCoverage(j.req.Provider, j.req.SessionRef, outcome)
	}
}

// record builds one finding record; it carries ids and a keyed fingerprint,
// never the matched text.
func (s *Server) record(j *job, ruleID, category, severity, outcome, fp, keyID string, truncated bool) store.Record {
	ref := j.req.SessionRef
	dedupeFP := fp
	if dedupeFP == "" {
		// An unavailable verdict has no match to fingerprint; keying it by the
		// request keeps one per request instead of one per session.
		dedupeFP = j.req.ID
	}
	safety := map[string]any{
		"finding_id":     store.FindingID(ref, "scanner", ruleID, dedupeFP, j.req.ID),
		"rule_id":        ruleID,
		"corpus_version": s.engine.CorpusVersion(),
		"category":       category,
		"severity":       severity,
		"checkpoint":     j.req.Checkpoint,
		"mode":           "monitor",
		"outcome":        outcome,
		"truncated":      truncated || anyTruncated(j.blocks),
		"source":         "scanner",
	}
	if fp != "" {
		safety["fingerprint"], safety["key_id"] = fp, keyID
	}
	if j.req.Tool != "" {
		safety["tool"] = truncateRunes(j.req.Tool, 128)
	}
	if j.req.Path != "" {
		safety["path"] = store.TailPath(j.req.Path)
	}
	journalKey := dedupeFP
	if fp != "" && j.req.ToolUseID != "" && j.req.Checkpoint == atr.CheckpointToolResult {
		// Separate occurrences still produce fresh session evidence.
		journalKey = fmt.Sprintf("%q|%q|%q|%q|%s", j.req.Provider, j.req.Checkpoint, j.req.Tool, j.req.ToolUseID, fp)
	}
	return store.Record{
		V: store.RecordVersion, TS: time.Now().UTC(), SessionRef: ref, Provider: j.req.Provider,
		RequestID: j.req.ID, Safety: safety, DedupeKey: store.DedupeKey(ref, ruleID, journalKey),
		Origin: store.OriginScanner,
	}
}

func (s *Server) unavailableRecord(j *job, rule string) store.Record {
	return s.record(j, rule, "scanner", "informational", "unavailable", "", "", false)
}

func (s *Server) writeUnavailable(j *job, rule string) {
	_ = s.append(j.req.SessionRef, []store.Record{s.unavailableRecord(j, rule)}, false)
}

func (s *Server) append(ref string, recs []store.Record, unique bool) error {
	// One verdict per job. The scanner only observes work after the fact.
	in := decision.Input{Lane: "scanner", Modes: map[string]decision.Mode{"scanner": {Mode: "monitor"}}}
	for _, rec := range recs {
		id, _ := rec.Safety["rule_id"].(string)
		severity, _ := rec.Safety["severity"].(string)
		class := "finding"
		if rec.Safety["outcome"] == "unavailable" {
			class = "unavailable"
		}
		in.Findings = append(in.Findings, decision.Finding{Source: "scanner", Check: "scanner", Class: class, RuleID: id, Severity: severity})
	}
	v := decision.Evaluate(in)
	if s.Dir != "" {
		if err := decision.Write(s.Dir, in, v); err != nil && s.Logger != nil {
			s.Logger.Error("scanner: write decision", "err", err)
		}
	}
	if v.Action == decision.Allow || len(recs) == 0 {
		return nil
	}
	count := len(recs)
	var err error
	if unique {
		count, err = store.AppendUniqueCount(s.Dir, ref, recs)
	} else if err = store.AppendAll(s.Dir, ref, recs); err != nil {
		count = 0
	}
	s.written.Add(int64(count))
	if err != nil {
		s.Logger.Error("scanner: write findings", "err", err)
	}
	return err
}

func anyTruncated(bs []atr.Block) bool {
	for _, b := range bs {
		if b.Truncated {
			return true
		}
	}
	return false
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// Status reports the scanner's state.
func (s *Server) Status() Status {
	s.init()
	re2, re2b := s.engine.LaneCounts()
	return Status{
		CorpusVersion:       s.engine.CorpusVersion(),
		BinaryVersion:       s.BinaryVersion,
		Rules:               len(s.engine.Rules()),
		Lanes:               &LaneCounts{RE2: re2, Regexp2: re2b},
		CompileMS:           s.CompileMS,
		QueueDepth:          s.q.depth(),
		DroppedTotal:        s.dropped.Load(),
		BudgetExceededTotal: s.overspent.Load(),
		FindingsWritten:     s.written.Load(),
		UptimeS:             int64(time.Since(s.started).Seconds()),
	}
}
