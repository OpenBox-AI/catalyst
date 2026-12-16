package proxy

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func reqsOf(rs []scanner.Request, cp string) []scanner.Request {
	var out []scanner.Request
	for _, r := range rs {
		if r.Checkpoint == cp {
			out = append(out, r)
		}
	}
	return out
}

func TestEnqueue_UserTextAsUserInput(t *testing.T) {
	d := delta(userMsg("hello"), Message{Digest: "a", Role: "assistant", Parts: []Part{{Kind: KindAssistantText, Text: "hi"}}},
		Message{Digest: "b", Role: "user", Parts: []Part{{Kind: KindToolUse, ToolName: "Bash"}, {Kind: KindMedia}, {Kind: KindUserText, Text: "second"}}})
	rs := ScanRequests("sess-1", "claude-code", d, Parsed{}, nil)
	if len(rs) != 2 {
		t.Fatalf("requests = %+v", rs)
	}
	for i, want := range []string{"hello", "second"} {
		r := rs[i]
		if r.Checkpoint != "ai_request" || r.Source != "proxy" || r.SessionRef != "sess-1" || r.Provider != "claude-code" ||
			len(r.Blocks) != 1 || r.Blocks[0].Field != "user_input" || r.Blocks[0].Text != want {
			t.Fatalf("request %d = %+v", i, r)
		}
	}
}

func TestEnqueue_ToolResultAsToolResponseWithToolUseID(t *testing.T) {
	m := Message{Digest: "m", Role: "user", Parts: []Part{
		{Kind: KindToolResult, Text: "file body", ToolName: "Read", ToolUseID: "toolu_1"},
		{Kind: KindToolResult, Text: "other body", ToolName: "mcp__fixture__lookup", ToolUseID: "toolu_2"},
		{Kind: KindToolResult, Text: "", ToolUseID: "toolu_3"},
	}}
	rs := reqsOf(ScanRequests("sess-1", "claude-code", delta(m), Parsed{}, nil), "tool_result")
	if len(rs) != 2 || rs[0].ToolUseID != "toolu_1" || rs[0].Tool != "Read" || rs[0].Blocks[0].Field != "tool_response" ||
		rs[0].Blocks[0].Text != "file body" || rs[1].ToolUseID != "toolu_2" {
		t.Fatalf("requests = %+v", rs)
	}
}

func TestEnqueue_SystemChangeAsContent(t *testing.T) {
	p := Parsed{System: &Part{Kind: KindSystemText, Text: "You are an agent."}}
	if rs := ScanRequests("sess-1", "codex", Delta{}, p, nil); len(rs) != 0 {
		t.Fatal("an unchanged system prompt is not enqueued")
	}
	rs := ScanRequests("sess-1", "codex", Delta{SystemChanged: true}, p, nil)
	if len(rs) != 1 || rs[0].Checkpoint != "ai_request" || rs[0].Blocks[0].Field != "content" || rs[0].Blocks[0].Text != "You are an agent." {
		t.Fatalf("requests = %+v", rs)
	}
}

// Tool definitions are the inventory the relay sees; the scanner evaluates
// tool-definition rules for a tool_description block at ai_request (an
// inventory checkpoint is a skill scan there), so they are enqueued that way.
func TestEnqueue_ToolDefinitionsAsAIRequest(t *testing.T) {
	defs := defsFrom(t, lookupV1, `{"type":"web_search"}`)
	rs := ScanRequests("sess-1", "claude-code", Delta{ToolsChanged: true}, Parsed{}, defs)
	if len(rs) != 1 {
		t.Fatalf("requests = %+v (a definition without a description is not enqueued)", rs)
	}
	r := rs[0]
	if r.Checkpoint != "ai_request" || r.Tool != "mcp__fixture__lookup" || len(r.Blocks) != 2 ||
		r.Blocks[0].Field != "tool_description" || r.Blocks[0].Text != "Look up a record by id." ||
		r.Blocks[1].Field != "tool_name" || r.Blocks[1].Text != "mcp__fixture__lookup" {
		t.Fatalf("request = %+v", r)
	}
	// The scanner's engine fires the demo rule on the poisoned description.
	p := parseFixture(t, ShapeMessages, "tools-poisoned.json")
	pr := ScanRequests("sess-1", "claude-code", Delta{ToolsChanged: true}, p, DigestTools(p))
	c, err := atr.Load()
	if err != nil {
		t.Fatal(err)
	}
	eng := atr.New(c, atr.Options{RuleIDs: []string{"ATR-2026-00100"}})
	var blocks []atr.Block
	for _, b := range pr[0].Blocks {
		blocks = append(blocks, atr.Block{Field: b.Field, Text: b.Text})
	}
	if ms := eng.ScanCheckpoint(context.Background(), pr[0].Checkpoint, pr[0].Tool, blocks, nil); len(ms) != 1 || ms[0].RuleID != "ATR-2026-00100" {
		t.Fatalf("matches = %+v", ms)
	}
}

func TestEnqueue_ReplyAnthropicAsAgentOutput(t *testing.T) {
	rs := ReplyRequests(ShapeMessages, "sess-1", string(fixture(t, "reply-anthropic.json")), false)
	if len(rs) != 1 || rs[0].Checkpoint != "ai_request" || rs[0].Blocks[0].Field != "agent_output" ||
		rs[0].Blocks[0].Text != "Here is the plan.\nThen run the tests." || rs[0].Blocks[0].Truncated {
		t.Fatalf("requests = %+v", rs)
	}
	cut := ReplyRequests(ShapeMessages, "sess-1", `{"content":[{"type":"text","text":"partial`, true)
	if len(cut) != 1 || !cut[0].Blocks[0].Truncated || !strings.HasPrefix(cut[0].Blocks[0].Text, unparsedReplyMarker) {
		t.Fatalf("a cut reply falls back to the window: %+v", cut)
	}
	if rs := ReplyRequests(ShapeMessages, "sess-1", "", false); len(rs) != 0 {
		t.Fatal("an empty reply is not enqueued")
	}
}

func TestEnqueue_ReplyResponsesSSEAsAgentOutput(t *testing.T) {
	rs := ReplyRequests(ShapeResponses, "codex-1", string(fixture(t, "reply-responses.sse")), false)
	if len(rs) != 1 || rs[0].Blocks[0].Text != "Opening main.go now.\nIt defines main." {
		t.Fatalf("requests = %+v", rs)
	}
	plain := ReplyRequests(ShapeResponses, "codex-1", `{"output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}]}`, false)
	if len(plain) != 1 || plain[0].Blocks[0].Text != "done" {
		t.Fatalf("non-streamed = %+v", plain)
	}
	other := ReplyRequests(ShapeOther, "x", "something else", false)
	if len(other) != 1 || other[0].Blocks[0].Text != unparsedReplyMarker+"something else" {
		t.Fatalf("other = %+v", other)
	}
}

// fakeEnqueuer records requests; block parks every call until released.
type fakeEnqueuer struct {
	mu    sync.Mutex
	got   []scanner.Request
	block chan struct{}
	err   error
}

func (f *fakeEnqueuer) Enqueue(ctx context.Context, r scanner.Request) (scanner.Reply, error) {
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r)
	return scanner.Reply{OK: true}, f.err
}

func (f *fakeEnqueuer) requests() []scanner.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]scanner.Request(nil), f.got...)
}

func waitFor(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func userReq(ref, text string) scanner.Request {
	return scanner.Request{Checkpoint: "ai_request", Source: "proxy", SessionRef: ref, Provider: "claude-code",
		Blocks: []scanner.Block{{Field: "user_input", Text: text}}}
}

func startQueue(t testing.TB, dir string, c Enqueuer) *Queue {
	t.Helper()
	q := NewQueue(dir, c)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { q.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return q
}

func TestEnqueue_QueueFullDropsOldestRecordsUnavailableAndCounts(t *testing.T) {
	dir := t.TempDir()
	f := &fakeEnqueuer{block: make(chan struct{})}
	q := startQueue(t, dir, f)
	q.Push(userReq("sess-1", "first"))
	waitFor(t, "the worker to take the first request", func() bool { return q.Len() == 0 })
	for i := 0; i < QueueCap+5; i++ {
		q.Push(userReq("sess-1", "n"+itoa(i)))
	}
	if q.Len() != QueueCap || q.Dropped() != 5 {
		t.Fatalf("len %d dropped %d", q.Len(), q.Dropped())
	}
	close(f.block)
	waitFor(t, "the queue to drain", func() bool { return len(f.requests()) == QueueCap+1 })
	got := f.requests()
	if got[1].Blocks[0].Text != "n5" {
		t.Fatalf("the oldest must go first: second sent = %q", got[1].Blocks[0].Text)
	}
	var recs []store.Record
	waitFor(t, "the unavailable finding", func() bool {
		recs, _ = store.ReadAll(dir, time.Time{})
		return len(recs) == 1
	})
	s := recs[0].Safety
	if s["rule_id"] != RuleDropped || s["outcome"] != "unavailable" || s["source"] != "proxy" || recs[0].SessionRef != "sess-1" ||
		recs[0].Origin != store.OriginProxy {
		t.Fatalf("record = %+v", recs[0])
	}
	// One unavailable finding per minute, however many are dropped.
	q.Push(userReq("sess-1", "x"))
	if n, _ := store.ReadAll(dir, time.Time{}); len(n) != 1 {
		t.Fatal("rate limit")
	}
}

func TestEnqueue_NeverBlocksWhenScannerStalled(t *testing.T) {
	dir := shortSafetyDir(t)
	ln, err := net.Listen("unix", store.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // accept, never read
		}
	}()
	q := startQueue(t, dir, &scanner.Client{Socket: store.SocketPath(dir)})
	start := time.Now()
	for i := 0; i < 1000; i++ {
		q.Push(userReq("sess-1", strings.Repeat("y", 10<<10)))
	}
	if el := time.Since(start); el > 200*time.Millisecond {
		t.Fatalf("1000 pushes took %v", el)
	}
	if q.Len() > QueueCap {
		t.Fatalf("queue grew to %d", q.Len())
	}
}

func TestEnqueue_DuplicateToolResultSkippedByScanner(t *testing.T) {
	dir := shortSafetyDir(t)
	useDeviceKey(t, testKeyHex)
	c, err := atr.Load()
	if err != nil {
		t.Fatal(err)
	}
	srv := &scanner.Server{Dir: dir, Engine: atr.New(c, atr.Options{RuleIDs: []string{"ATR-2026-00100"}})}
	ln, err := scanner.Listen(dir, store.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() { cancel(); <-done })
	client := &scanner.Client{Socket: store.SocketPath(dir), Deadline: time.Second, AckWait: 5 * time.Second}
	hook := scanner.Request{SessionRef: "sess-1", Provider: "claude-code", Checkpoint: "tool_result", Source: "hook",
		Tool: "Read", ToolUseID: "toolu_42", Blocks: []scanner.Block{{Field: "tool_response", Text: "a result"}}}
	if rep, err := client.Enqueue(context.Background(), hook); err != nil || rep.Duplicate {
		t.Fatalf("hook enqueue: %+v %v", rep, err)
	}
	m := Message{Digest: "m", Role: "user", Parts: []Part{{Kind: KindToolResult, Text: "a result", ToolName: "Read", ToolUseID: "toolu_42"}}}
	rs := ScanRequests("sess-1", "claude-code", delta(m), Parsed{}, nil)
	rec := &recordingClient{c: client}
	q := startQueue(t, dir, rec)
	q.Push(rs[0])
	waitFor(t, "the proxy copy to be sent", func() bool { return len(rec.replies()) == 1 })
	if r := rec.replies()[0]; !r.OK || !r.Duplicate {
		t.Fatalf("the scanner must ack the proxy copy as a duplicate: %+v", r)
	}
}

type recordingClient struct {
	c   *scanner.Client
	mu  sync.Mutex
	got []scanner.Reply
}

func (r *recordingClient) Enqueue(ctx context.Context, req scanner.Request) (scanner.Reply, error) {
	rep, err := r.c.Enqueue(ctx, req)
	r.mu.Lock()
	r.got = append(r.got, rep)
	r.mu.Unlock()
	return rep, err
}

func (r *recordingClient) replies() []scanner.Reply {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]scanner.Reply(nil), r.got...)
}

func TestQueue_LargeRequestGoesByInboxFile(t *testing.T) {
	dir := t.TempDir()
	f := &fakeEnqueuer{}
	q := startQueue(t, dir, f)
	q.Push(userReq("sess-1", strings.Repeat("s", 10<<10)))
	q.Push(userReq("sess-1", strings.Repeat("L", InlineMax+1)))
	waitFor(t, "both sent", func() bool { return len(f.requests()) == 2 })
	got := f.requests()
	if got[0].Blocks[0].Text == "" || got[0].Blocks[0].File != "" {
		t.Fatalf("a small request goes inline: %+v", got[0].Blocks[0].File)
	}
	b := got[1].Blocks[0]
	if b.Text != "" || filepath.Dir(b.File) != store.InboxDir(dir) {
		t.Fatalf("a large request goes by file: %q", b.File)
	}
	fi, err := os.Stat(b.File)
	if err != nil || fi.Mode().Perm() != 0o600 || fi.Size() != InlineMax+1 {
		t.Fatalf("inbox file: %v %v", fi, err)
	}
}

func TestQueue_SendFailureRecordsUnavailable(t *testing.T) {
	dir := t.TempDir()
	f := &fakeEnqueuer{err: scanner.ErrUnreachable}
	q := startQueue(t, dir, f)
	q.Push(userReq("sess-1", strings.Repeat("L", InlineMax+1)))
	var recs []store.Record
	waitFor(t, "the unavailable finding", func() bool {
		recs, _ = store.ReadAll(dir, time.Time{})
		return len(recs) == 1
	})
	if recs[0].Safety["rule_id"] != RuleScannerUnavailable || recs[0].Safety["outcome"] != "unavailable" {
		t.Fatalf("record = %+v", recs[0].Safety)
	}
	if ents, _ := os.ReadDir(store.InboxDir(dir)); len(ents) != 0 {
		t.Fatalf("a failed send leaves %d inbox files", len(ents))
	}
}

// shortSafetyDir is a safety directory short enough for a unix socket path.
func shortSafetyDir(t testing.TB) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "obxpx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	dir := filepath.Join(d, "safety")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
