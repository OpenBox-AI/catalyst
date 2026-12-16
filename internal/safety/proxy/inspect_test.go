package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

type pushRecorder struct {
	mu  sync.Mutex
	got []scanner.Request
}

func (p *pushRecorder) Push(r scanner.Request) {
	p.mu.Lock()
	p.got = append(p.got, r)
	p.mu.Unlock()
}
func (p *pushRecorder) Dropped() int64 { return 0 }
func (p *pushRecorder) requests() []scanner.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]scanner.Request(nil), p.got...)
}

type switchBox struct {
	mu  sync.Mutex
	sw  Switches
	err error
	n   int
}

func (b *switchBox) get() (Switches, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.n++
	return b.sw, b.err
}

func (b *switchBox) set(sw Switches) {
	b.mu.Lock()
	b.sw = sw
	b.mu.Unlock()
}

func newInspector(t testing.TB, sw Switches) (*Inspector, *pushRecorder, *switchBox, string) {
	t.Helper()
	useDeviceKey(t, testKeyHex)
	dir := t.TempDir()
	box := &switchBox{sw: sw}
	q := &pushRecorder{}
	in := New(dir, Deps{Switches: box.get, Detect: secrets.Detect, Fingerprint: store.Fingerprint, Append: store.AppendAll, Queue: q})
	return in, q, box, dir
}

func userBody(text string) []byte {
	b, _ := json.Marshal(map[string]any{"system": "You are Claude Code, a coding agent.", "messages": []any{map[string]any{"role": "user", "content": text}}})
	return b
}

func req(sessionID string, body []byte) Request {
	return Request{Provider: "claude-code", SessionID: sessionID, Shape: ShapeMessages, Body: body, RequestID: "0123456789abcdef"}
}

func TestSecretMonitor_AttributedLandsInSessionFile(t *testing.T) {
	in, _, _, dir := newInspector(t, Switches{Enabled: true})
	in.Request(context.Background(), req("5f0c1e2a-7b3d", userBody("key "+plantedKey)))
	recs, err := store.ReadAll(dir, time.Time{})
	if err != nil || len(recs) != 1 || recs[0].SessionRef != "5f0c1e2a-7b3d" || recs[0].Origin != store.OriginProxy {
		t.Fatalf("records %+v %v", recs, err)
	}
	if _, err := os.Stat(store.FindingsFile(dir, "5f0c1e2a-7b3d")); err != nil {
		t.Fatal(err)
	}
	in.Request(context.Background(), Request{Provider: "other", Shape: ShapeMessages, Body: userBody("hookless " + plantedKey), RequestID: "1123456789abcdef"})
	matches, _ := filepath.Glob(filepath.Join(store.FindingsDir(dir), "conv-*.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("hookless findings files = %v", matches)
	}
	recs, _ = store.ReadAll(dir, time.Time{})
	for _, r := range recs {
		if strings.HasPrefix(r.SessionRef, "conv-") && r.Provider != "other" {
			t.Fatalf("a hookless record carries provider %q", r.Provider)
		}
	}
}

// The relay asks the injected resolver on every request; whatever it
// resolves (a managed lock included) is what the check runs under. The
// managed-then-file precedence itself belongs to the settings resolver.
func TestSecretMonitor_SwitchesFromSettingsResolve(t *testing.T) {
	in, q, box, dir := newInspector(t, Switches{Enabled: true, Modes: map[string]string{CheckSecretInPrompt: "off"}})
	in.Request(context.Background(), req("s1", userBody("locked off "+plantedKey)))
	if recs, _ := store.ReadAll(dir, time.Time{}); len(recs) != 0 {
		t.Fatal("a check the resolver turns off records nothing")
	}
	box.set(Switches{Enabled: true})
	in.Request(context.Background(), req("s2", userBody("now on "+plantedKey)))
	if recs, _ := store.ReadAll(dir, time.Time{}); len(recs) != 1 {
		t.Fatal("the next request follows the resolver")
	}
	before := len(q.requests())
	box.set(Switches{Enabled: false})
	in.Request(context.Background(), req("s3", userBody("safety off "+plantedKey)))
	box.mu.Lock()
	box.err = errors.New("unreadable")
	box.sw = Switches{Enabled: true}
	box.mu.Unlock()
	in.Request(context.Background(), req("s4", userBody("resolver error "+plantedKey)))
	if recs, _ := store.ReadAll(dir, time.Time{}); len(recs) != 1 || len(q.requests()) != before {
		t.Fatal("disabled or unresolvable settings inspect nothing")
	}
	if box.n != 4 {
		t.Fatalf("resolver asked %d times for 4 requests", box.n)
	}
}

func TestSecretEnforce_HoldRecordedNotRendered(t *testing.T) {
	in, _, _, dir := newInspector(t, Switches{Enabled: true, SecretEnforce: true})
	dec := in.Request(context.Background(), req("s1", userBody("key "+plantedKey)))
	if !dec.Hold {
		t.Fatal("the switch decides a hold")
	}
	recs, _ := store.ReadAll(dir, time.Time{})
	if len(recs) != 1 || recs[0].Safety["outcome"] != "watched" {
		t.Fatalf("records = %+v", recs)
	}
	if err := in.FlushStatus(); err != nil {
		t.Fatal(err)
	}
	st := readStatus(t, dir)
	if st["enforce_switch"] != EnforceSwitchOn || st["holds_decided"] != float64(1) {
		t.Fatalf("status = %v", st)
	}
}

func readStatus(t testing.TB, dir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, StatusFile))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestProxyStatus_WrittenAtomically0600(t *testing.T) {
	in, _, _, dir := newInspector(t, Switches{Enabled: true})
	clock := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	in.now = func() time.Time { return clock }
	in.Request(context.Background(), req("s1", fixture(t, "messages-50turn.json")))
	in.Request(context.Background(), Request{Provider: "codex", Shape: ShapeOther, Body: []byte("x"), Window: func() string { return "x" }})
	in.Request(context.Background(), Request{Provider: "codex", Shape: ShapeResponses, Undecodable: true})
	path := filepath.Join(dir, StatusFile)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("status file %v %v", fi, err)
	}
	st := readStatus(t, dir)
	if st["v"] != float64(1) || st["enforce_switch"] != "off" || st["updated_at"] == "" {
		t.Fatalf("status = %v", st)
	}
	// Throttled to one write a minute: the codex requests are not on disk yet.
	if _, ok := st["providers"].(map[string]any)["codex"]; ok {
		t.Fatal("a second write inside the minute")
	}
	clock = clock.Add(61 * time.Second)
	in.Request(context.Background(), req("s1", fixture(t, "messages-50turn.json")))
	st = readStatus(t, dir)
	cc := st["providers"].(map[string]any)["claude-code"].(map[string]any)
	cx := st["providers"].(map[string]any)["codex"].(map[string]any)
	if cc["parsed"] != float64(2) || cc["cold_skipped"] != float64(49) || cc["tools_seen"] != float64(3) || cc["header_missing"] != float64(0) {
		t.Fatalf("claude-code = %v", cc)
	}
	if cx["unparsed"] != float64(1) || cx["undecodable"] != float64(1) || cx["header_missing"] != float64(2) {
		t.Fatalf("codex = %v", cx)
	}
	ai := st["ai_requests"].(map[string]any)
	if ai["claude-code"] == nil || ai["codex"] != "partial" {
		t.Fatalf("ai_requests = %v", ai)
	}
	for _, k := range []string{"dropped_total", "inspect_dropped_total", "stash_evicted"} {
		if _, ok := st[k]; !ok {
			t.Fatalf("status lacks %s", k)
		}
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".proxy-status") {
			t.Fatalf("a temporary file is left: %s", e.Name())
		}
	}
}

func TestStatus_GoNoGoMatchesReport(t *testing.T) {
	path := os.Getenv("OPENBOX_GONOGO_FILE")
	if path == "" {
		t.Skip("OPENBOX_GONOGO_FILE names the live go/no-go report")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{"ai_requests_claude_code": "claude-code", "ai_requests_codex": "codex"}
	found := 0
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if p, known := keys[k]; ok && known {
			found++
			if goNoGo[p] != v {
				t.Fatalf("%s: report %q, goNoGo %q", p, v, goNoGo[p])
			}
		}
	}
	if found != 2 {
		t.Fatalf("report names %d of the two providers", found)
	}
}

func TestInspector_RequestReturnsWhileWorkerBlocked(t *testing.T) {
	in, _, box, _ := newInspector(t, Switches{Enabled: true})
	gate := make(chan struct{})
	box.mu.Lock()
	inner := box.sw
	box.mu.Unlock()
	in.switches = func() (Switches, error) { <-gate; return inner, nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { in.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	defer close(gate)
	body := fixture(t, "messages-50turn.json")
	for i := 0; i < 10; i++ {
		start := time.Now()
		in.SubmitRequest(RequestJob{Method: "POST", Host: "api.anthropic.com", Path: "/v1/messages", Header: http.Header{}, Body: body,
			Provider: "claude-code", SessionID: "s1", Shape: ShapeMessages})
		// A blocked submit would wait for gate, which opens only when the test
		// returns; anything short of that is a non-blocking submit. The bound
		// is generous because a loaded -race runner takes milliseconds.
		if el := time.Since(start); el > 250*time.Millisecond {
			t.Fatalf("submit took %v", el)
		}
	}
}

func TestInspector_ReplyJobSeesRequestJobsSessionState(t *testing.T) {
	in, q, _, _ := newInspector(t, Switches{Enabled: true})
	body := userBody("hello there")
	in.SubmitRequest(RequestJob{Method: "POST", Host: "api.anthropic.com", Path: "/v1/messages", Header: http.Header{}, Body: body,
		Provider: "other", Shape: ShapeMessages, ReplyKey: "k1"})
	in.SubmitReply(ReplyJob{Key: "k1", Provider: "other", Shape: ShapeMessages, Body: string(fixture(t, "reply-anthropic.json"))})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { in.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "the reply request", func() bool {
		for _, r := range q.requests() {
			if len(r.Blocks) > 0 && r.Blocks[0].Field == "agent_output" {
				return true
			}
		}
		return false
	})
	var reqRef, replyRef string
	for _, r := range q.requests() {
		switch r.Blocks[0].Field {
		case "user_input":
			reqRef = r.SessionRef
		case "agent_output":
			replyRef = r.SessionRef
			if r.Provider != "other" {
				t.Fatalf("reply provider %q", r.Provider)
			}
		}
	}
	if !strings.HasPrefix(reqRef, "conv-") || replyRef != reqRef {
		t.Fatalf("request ref %q reply ref %q", reqRef, replyRef)
	}
}

func TestInspector_QueueFullDropsAndCountsSeparately(t *testing.T) {
	in, _, _, dir := newInspector(t, Switches{Enabled: true})
	for i := 0; i < jobCap+3; i++ {
		in.SubmitRequest(RequestJob{Body: []byte("{}"), Shape: ShapeMessages})
	}
	if in.inspectDrop.Load() != 3 {
		t.Fatalf("inspect drops = %d", in.inspectDrop.Load())
	}
	if !in.SubmitReply(ReplyJob{Body: strings.Repeat("x", 10)}) && in.inspectDrop.Load() != 4 {
		t.Fatal("a reply is dropped and counted the same way")
	}
	if err := in.FlushStatus(); err != nil {
		t.Fatal(err)
	}
	st := readStatus(t, dir)
	if st["inspect_dropped_total"] != float64(in.inspectDrop.Load()) || st["dropped_total"] != float64(0) {
		t.Fatalf("status = %v", st)
	}
}

func TestInspector_WorkerPanicRecoversAndContinues(t *testing.T) {
	in, q, _, _ := newInspector(t, Switches{Enabled: true})
	calls := 0
	in.switches = func() (Switches, error) {
		calls++
		if calls == 1 {
			panic("boom")
		}
		return Switches{Enabled: true}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { in.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for _, s := range []string{"s1", "s2"} {
		in.SubmitRequest(RequestJob{Method: "POST", Header: http.Header{}, Body: userBody("hi " + s), Provider: "claude-code", SessionID: s, Shape: ShapeMessages})
	}
	waitFor(t, "the job after the panic", func() bool { return len(q.requests()) == 2 })
	if got := q.requests(); got[1].SessionRef != "s2" {
		t.Fatalf("requests = %+v", got)
	}
}

// outputs are the agent_output requests pushed so far.
func outputs(q *pushRecorder) []scanner.Request {
	var out []scanner.Request
	for _, r := range q.requests() {
		if len(r.Blocks) > 0 && r.Blocks[0].Field == "agent_output" {
			out = append(out, r)
		}
	}
	return out
}

func TestReplyObserver_HooklessReplyResolvesItsRequestsConvRef(t *testing.T) {
	in, q, _, _ := newInspector(t, Switches{Enabled: true})
	ctx := context.Background()
	in.Request(ctx, Request{Provider: "other", Shape: ShapeMessages, Body: userBody("conversation A"), ReplyKey: "ka"})
	in.Request(ctx, Request{Provider: "other", Shape: ShapeMessages, Body: userBody("conversation B"), ReplyKey: "kb"})
	refs := map[string]string{}
	for _, r := range q.requests() {
		if r.Blocks[0].Field == "user_input" {
			refs[r.Blocks[0].Text] = r.SessionRef
		}
	}
	if refs["conversation A"] == "" || refs["conversation A"] == refs["conversation B"] {
		t.Fatalf("refs = %v", refs)
	}
	reply := string(fixture(t, "reply-anthropic.json"))
	in.Reply(ReplyJob{Key: "kb", Provider: "other", Shape: ShapeMessages, Body: reply})
	in.Reply(ReplyJob{Key: "ka", Provider: "other", Shape: ShapeMessages, Body: reply})
	got := outputs(q)
	if len(got) != 2 || got[0].SessionRef != refs["conversation B"] || got[1].SessionRef != refs["conversation A"] || got[0].Provider != "other" {
		t.Fatalf("replies resolved to %+v (refs %v)", got, refs)
	}
	in.Reply(ReplyJob{Key: "ka", Provider: "other", Shape: ShapeMessages, Body: reply})
	if len(outputs(q)) != 2 {
		t.Fatal("a reply context is used once")
	}
	in.Reply(ReplyJob{Key: "unknown", Provider: "claude-code", SessionID: "s9", Shape: ShapeMessages, Body: reply})
	if got := outputs(q); len(got) != 3 || got[2].SessionRef != "s9" || got[2].Provider != "claude-code" {
		t.Fatal("an attributed reply resolves by its carrier header")
	}
}

func TestReplyObserver_LongStreamStillCorrelated(t *testing.T) {
	in, q, _, _ := newInspector(t, Switches{Enabled: true})
	clock := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	in.now = func() time.Time { return clock }
	in.Request(context.Background(), Request{Provider: "other", Shape: ShapeMessages, Body: userBody("long one"), ReplyKey: "k"})
	clock = clock.Add(10 * time.Minute)
	in.Reply(ReplyJob{Key: "k", Provider: "other", Shape: ShapeMessages, Body: string(fixture(t, "reply-anthropic.json"))})
	if len(outputs(q)) != 1 {
		t.Fatal("a reply ten minutes later is still correlated")
	}
	in.Request(context.Background(), Request{Provider: "other", Shape: ShapeMessages, Body: userBody("too long"), ReplyKey: "k2"})
	clock = clock.Add(16 * time.Minute)
	in.Reply(ReplyJob{Key: "k2", Provider: "other", Shape: ShapeMessages, Body: string(fixture(t, "reply-anthropic.json"))})
	if len(outputs(q)) != 1 {
		t.Fatal("a context older than fifteen minutes is gone")
	}
}

func TestStash_ClaimOnceAndBounded(t *testing.T) {
	s := NewStash(3, 10, time.Minute)
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	id := s.Put([]byte("abcd"))
	if b, ok := s.Claim(id); !ok || string(b) != "abcd" {
		t.Fatal("claim")
	}
	if _, ok := s.Claim(id); ok {
		t.Fatal("a body is claimed once")
	}
	if s.Put(nil) != "" {
		t.Fatal("an empty body is never stashed")
	}
	for i := 0; i < 5; i++ {
		s.Put([]byte("12"))
	}
	if s.Len() != 3 || s.Evicted() != 2 {
		t.Fatalf("len %d evicted %d", s.Len(), s.Evicted())
	}
	s.Put([]byte("123456789")) // 9 bytes: only it fits under 10
	if s.Len() != 1 || s.Bytes() != 9 {
		t.Fatalf("byte bound: len %d bytes %d", s.Len(), s.Bytes())
	}
	if s.Put([]byte("12345678901")) != "" {
		t.Fatal("a body over the byte bound is not stashed")
	}
	old := s.Put([]byte("x"))
	now = now.Add(2 * time.Minute)
	s.Put([]byte("y"))
	if _, ok := s.Claim(old); ok {
		t.Fatal("an expired body is gone")
	}
}
