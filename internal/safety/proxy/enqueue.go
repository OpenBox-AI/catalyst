package proxy

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Queue bounds.
const (
	// QueueCap is how many scanner requests wait; the oldest is dropped.
	QueueCap = 64
	// queueBytes bounds the text waiting in the queue.
	queueBytes = 32 << 20
	// InlineMax is the largest request sent inline; above it every block
	// goes to the scanner by an inbox file.
	InlineMax = 256 << 10
	// unavailableEvery rate-limits unavailable findings.
	unavailableEvery = time.Minute
)

// Relay-authored rule ids for unavailable findings.
const (
	RuleDropped            = "openbox.proxy.dropped"
	RuleScannerUnavailable = "openbox.proxy.scanner_unavailable"
)

// Enqueuer hands one request to the scanner (scanner.Client).
type Enqueuer interface {
	Enqueue(ctx context.Context, req scanner.Request) (scanner.Reply, error)
}

// Queue sends scanner requests from one worker. Push never blocks: when the
// queue is full the oldest request is dropped, counted, and one unavailable
// finding per minute records the gap.
type Queue struct {
	dir string
	c   Enqueuer
	// Append and Now are overridable for tests.
	Append func(dir, sessionRef string, recs []store.Record) error
	Now    func() time.Time

	mu          sync.Mutex
	items       []scanner.Request
	size        int
	pending     []store.Record
	lastUnavail time.Time
	wake        chan struct{}
	dropped     atomic.Int64
	sent        atomic.Int64
}

// NewQueue returns a queue sending to c; findings go under dir.
func NewQueue(dir string, c Enqueuer) *Queue {
	return &Queue{dir: dir, c: c, Append: store.AppendAll, Now: time.Now, wake: make(chan struct{}, 1)}
}

// Dropped is how many requests the queue has dropped.
func (q *Queue) Dropped() int64 { return q.dropped.Load() }

// Len is how many requests wait.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

func textSize(r scanner.Request) int {
	n := 0
	for _, b := range r.Blocks {
		n += len(b.Text)
	}
	return n
}

// Push queues r without blocking.
func (q *Queue) Push(r scanner.Request) {
	n := textSize(r)
	q.mu.Lock()
	for len(q.items) > 0 && (len(q.items) >= QueueCap || q.size+n > queueBytes) {
		q.dropLocked(q.items[0])
		q.size -= textSize(q.items[0])
		q.items = q.items[1:]
	}
	if n > queueBytes {
		q.dropLocked(r)
	} else {
		q.items = append(q.items, r)
		q.size += n
	}
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *Queue) dropLocked(r scanner.Request) {
	q.dropped.Add(1)
	q.noteUnavailableLocked(r, RuleDropped)
}

// noteUnavailableLocked queues an unavailable finding for the worker to
// write, at most one per minute.
func (q *Queue) noteUnavailableLocked(r scanner.Request, rule string) {
	now := q.Now()
	if !q.lastUnavail.IsZero() && now.Sub(q.lastUnavail) < unavailableEvery {
		return
	}
	q.lastUnavail = now
	q.pending = append(q.pending, unavailableRecord(r, rule, now))
}

func unavailableRecord(r scanner.Request, rule string, now time.Time) store.Record {
	id := scanner.NewRequestID()
	cp := r.Checkpoint
	if cp == "" {
		cp = "ai_request"
	}
	return store.Record{V: store.RecordVersion, TS: now.UTC(), SessionRef: r.SessionRef, Provider: r.Provider, RequestID: id,
		DedupeKey: store.DedupeKey(r.SessionRef, rule, id), Origin: store.OriginProxy,
		Safety: map[string]any{
			"finding_id": store.FindingID(r.SessionRef, "proxy", rule, id, id), "rule_id": rule, "corpus_version": corpusVersion,
			"category": "scanner", "severity": "informational", "checkpoint": cp, "mode": "monitor", "outcome": "unavailable",
			"truncated": false, "source": "proxy",
		}}
}

// Run sends queued requests until ctx is done.
func (q *Queue) Run(ctx context.Context) {
	for {
		q.mu.Lock()
		pending := q.pending
		q.pending = nil
		var next *scanner.Request
		if len(q.items) > 0 {
			r := q.items[0]
			q.items = q.items[1:]
			q.size -= textSize(r)
			next = &r
		}
		q.mu.Unlock()
		for _, rec := range pending {
			_ = q.Append(q.dir, rec.SessionRef, []store.Record{rec})
		}
		if next != nil {
			q.send(ctx, *next)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		}
	}
}

// send hands r to the scanner, inline below InlineMax and by inbox files
// above. Any failure (unreachable, send timeout, refused) is unavailable.
func (q *Queue) send(ctx context.Context, r scanner.Request) {
	var files []string
	if textSize(r) > InlineMax {
		blocks := make([]scanner.Block, 0, len(r.Blocks))
		for _, b := range r.Blocks {
			path, err := q.writeInbox(b.Text)
			if err != nil {
				for _, f := range files {
					_ = os.Remove(f)
				}
				q.failed(r)
				return
			}
			files = append(files, path)
			blocks = append(blocks, scanner.Block{Field: b.Field, File: path, Truncated: b.Truncated})
		}
		r.Blocks = blocks
	}
	if _, err := q.c.Enqueue(ctx, r); err != nil {
		for _, f := range files {
			_ = os.Remove(f)
		}
		q.failed(r)
		return
	}
	q.sent.Add(1)
}

func (q *Queue) failed(r scanner.Request) {
	q.mu.Lock()
	q.noteUnavailableLocked(r, RuleScannerUnavailable)
	pending := q.pending
	q.pending = nil
	q.mu.Unlock()
	for _, rec := range pending {
		_ = q.Append(q.dir, rec.SessionRef, []store.Record{rec})
	}
}

// writeInbox leaves text in the scanner's inbox (0600, owned by this user).
func (q *Queue) writeInbox(text string) (string, error) {
	f, err := store.CreateInboxFile(q.dir)
	if err != nil {
		return "", fmt.Errorf("proxy: create inbox file: %w", err)
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", fmt.Errorf("proxy: write inbox file: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("proxy: close inbox file: %w", err)
	}
	return f.Name(), nil
}

// maxBlock keeps a block within the protocol's per-block limit.
const maxBlock = scanner.MaxBlockText

func block(field, text string) scanner.Block {
	if len(text) <= maxBlock {
		return scanner.Block{Field: field, Text: text}
	}
	cut := text[:maxBlock]
	for len(cut) > 0 && !utf8.RuneStart(text[len(cut)]) {
		cut = cut[:len(cut)-1]
	}
	return scanner.Block{Field: field, Text: cut, Truncated: true}
}

// ScanRequests maps one request's delta to scanner requests: new user text
// as user_input and new system text as content at ai_request, each tool
// result as tool_response at tool_result with its tool_use_id (the scanner
// can recognize equivalent hook coverage), a changed system prompt as content,
// and each changed tool definition's description as tool_description at
// ai_request, where the scanner runs tool-definition rules. Tool calls and
// assistant text in a request are not enqueued: replies are scanned instead.
func ScanRequests(ref, provider string, d Delta, p Parsed, changed []ToolDef) []scanner.Request {
	base := scanner.Request{SessionRef: ref, Provider: provider, Source: "proxy"}
	var out []scanner.Request
	if d.SystemChanged && p.System != nil && p.System.Text != "" {
		r := base
		r.Checkpoint, r.Blocks = "ai_request", []scanner.Block{block("content", p.System.Text)}
		out = append(out, r)
	}
	for _, def := range changed {
		if def.Description == "" {
			continue
		}
		r := base
		r.Checkpoint, r.Tool = "ai_request", clip(def.Wire, 128)
		r.Blocks = []scanner.Block{block("tool_description", def.Description), block("tool_name", def.Wire)}
		out = append(out, r)
	}
	for _, m := range d.New {
		var text []scanner.Block
		for _, part := range m.Parts {
			if part.Text == "" {
				continue
			}
			switch part.Kind {
			case KindUserText:
				text = append(text, block("user_input", part.Text))
			case KindSystemText:
				text = append(text, block("content", part.Text))
			case KindToolResult:
				r := base
				r.Checkpoint, r.Tool, r.ToolUseID = "tool_result", clip(part.ToolName, 128), scanner.ToolUseRef(part.ToolUseID)
				if len(part.resultTexts) == 0 {
					r.Blocks = []scanner.Block{block("tool_response", part.Text)}
				} else {
					for _, text := range part.resultTexts {
						r.Blocks = append(r.Blocks, block("tool_response", text))
					}
				}
				out = append(out, r)
			}
		}
		if len(text) > 0 {
			r := base
			r.Checkpoint, r.Blocks = "ai_request", text
			out = append(out, r)
		}
	}
	return out
}
