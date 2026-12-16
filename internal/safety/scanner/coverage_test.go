package scanner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func coverageRequest() Request {
	return Request{Op: OpEnqueue, SessionRef: "sess-coverage", Provider: "codex", Checkpoint: "tool_result", Source: "hook", Tool: "Read",
		ToolUseID: "call", Blocks: []Block{{Field: "tool_response", Text: "first result line"}}, WantCoverage: true}
}

func coverageEnqueue(t *testing.T, c *Client, req Request) Reply {
	t.Helper()
	rep, err := c.Enqueue(t.Context(), req)
	if err != nil || rep.Coverage == nil || rep.Coverage.Ref == "" {
		t.Fatalf("enqueue coverage: %+v, %v", rep, err)
	}
	return rep
}

func coverageState(t *testing.T, c *Client, session, ref string, deadline time.Duration, want ScanState) ScanOutcome {
	t.Helper()
	out, err := c.Coverage(t.Context(), session, ref, deadline)
	if err != nil || out.State != want {
		t.Fatalf("coverage: %+v, %v, want %s", out, err, want)
	}
	return out
}

func TestCoverage_EquivalentResolvedBlocksShareAdmission(t *testing.T) {
	s, c := running(t, demoEngine(t), nil)
	req := coverageRequest()
	req.SkipCategories = []string{"model-abuse", "data-poisoning"}
	first := coverageEnqueue(t, c, req)
	coverageState(t, c, req.SessionRef, first.Coverage.Ref, time.Second, ScanCompleted)
	inbox := store.InboxDir(s.Dir)
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(inbox, "equivalent")
	if err := os.WriteFile(path, []byte(req.Blocks[0].Text), 0o600); err != nil {
		t.Fatal(err)
	}
	proxy := req
	proxy.Source = "proxy"
	proxy.SkipCategories = []string{"data-poisoning", "model-abuse"}
	proxy.Blocks = []Block{{Field: "tool_response", File: path}}
	second := coverageEnqueue(t, c, proxy)
	if !second.Duplicate || second.Coverage.Ref != first.Coverage.Ref || second.Coverage.State != ScanCompleted {
		t.Fatalf("equivalent inbox copy: %+v", second.Coverage)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolved inbox file was not deleted: %v", err)
	}
	coverageState(t, c, "another-session", first.Coverage.Ref, time.Millisecond, ScanUnavailable)
	for label, change := range map[string]func(*Request){
		"provider":   func(r *Request) { r.Provider = "claude-code" },
		"session":    func(r *Request) { r.SessionRef = "another-session" },
		"checkpoint": func(r *Request) { r.Checkpoint = "ai_request" },
		"tool":       func(r *Request) { r.Tool = "Glob" },
		"rules":      func(r *Request) { r.SkipCategories = []string{"model-abuse"} },
		"content":    func(r *Request) { r.Blocks = []Block{{Field: "tool_response", Text: "other result line"}} },
	} {
		t.Run(label, func(t *testing.T) {
			next := req
			change(&next)
			got := coverageEnqueue(t, c, next)
			if !got.Queued || got.Duplicate || got.Coverage.Ref == first.Coverage.Ref {
				t.Fatalf("different coverage shared an admission: %+v", got)
			}
		})
	}
}

func TestCoverage_PartialAndAnonymousResultsDoNotSuppressCoverage(t *testing.T) {
	_, c := running(t, demoEngine(t), nil)
	req := coverageRequest()
	req.Blocks[0].Text = strings.Repeat("a", atr.ChunkSize) + " first tail"
	first := coverageEnqueue(t, c, req)
	req.Source = "proxy"
	req.Blocks[0].Text = strings.Repeat("a", atr.ChunkSize) + " second tail"
	second := coverageEnqueue(t, c, req)
	if !second.Queued || second.Coverage.Ref == first.Coverage.Ref {
		t.Fatalf("different tail suppressed: %+v", second)
	}
	req.Blocks[0].Truncated = true
	partial := coverageEnqueue(t, c, req)
	coverageState(t, c, req.SessionRef, partial.Coverage.Ref, time.Second, ScanPartial)
	retry := coverageEnqueue(t, c, req)
	if !retry.Queued || retry.Coverage.Ref == partial.Coverage.Ref {
		t.Fatalf("partial work suppressed a retry: %+v", retry)
	}
	req.ToolUseID = ""
	req.Blocks[0].Truncated = false
	a := coverageEnqueue(t, c, req)
	b := coverageEnqueue(t, c, req)
	if a.Duplicate || b.Duplicate || a.Coverage.Ref == b.Coverage.Ref {
		t.Fatal("anonymous requests unexpectedly shared coverage")
	}
}

func TestCoverage_ConcurrentDuplicatesShareOnePendingAdmission(t *testing.T) {
	_, c := running(t, demoEngine(t), nil)
	req := coverageRequest()
	const peers = 16
	var wg sync.WaitGroup
	out := make(chan Reply, peers)
	for range peers {
		wg.Go(func() {
			rep, err := c.Enqueue(t.Context(), req)
			if err != nil {
				t.Errorf("enqueue: %v", err)
			}
			out <- rep
		})
	}
	wg.Wait()
	close(out)
	queued, ref := 0, ""
	for rep := range out {
		if rep.Coverage == nil {
			t.Fatal("missing coverage")
		}
		if rep.Queued {
			queued++
		}
		if ref == "" {
			ref = rep.Coverage.Ref
		} else if ref != rep.Coverage.Ref {
			t.Fatal("equivalent requests acquired different references")
		}
	}
	if queued != 1 {
		t.Fatalf("got %d actual admissions", queued)
	}
	coverageState(t, c, req.SessionRef, ref, time.Second, ScanCompleted)
}

func TestCoverage_FindingIsVisibleOnlyAfterPublication(t *testing.T) {
	s, c := running(t, demoEngine(t), nil)
	req := coverageRequest()
	req.Blocks[0].Text = camouflage
	lock := holdFindingPublication(t, s.Dir, req.SessionRef)
	rep := coverageEnqueue(t, c, req)
	pending := coverageState(t, c, req.SessionRef, rep.Coverage.Ref, 2*time.Millisecond, ScanPending)
	if len(pending.RuleIDs) != 0 {
		t.Fatal("pending acknowledgement carried an unpublished finding")
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	completed := coverageState(t, c, req.SessionRef, rep.Coverage.Ref, time.Second, ScanCompleted)
	if len(completed.RuleIDs) != 1 || len(findings(t, s.Dir, req.SessionRef)) != 1 {
		t.Fatal("the pending reference did not expose its later published finding")
	}
}

func TestCoverage_InterruptedAdmissionIsUnavailableAfterRestart(t *testing.T) {
	dir := shortDir(t)
	s := &Server{Dir: dir, Engine: demoEngine(t)}
	c, stop := startScanner(t, s)
	req := coverageRequest()
	req.Blocks[0].Text = camouflage
	lock := holdFindingPublication(t, dir, req.SessionRef)
	first := coverageEnqueue(t, c, req)
	coverageState(t, c, req.SessionRef, first.Coverage.Ref, 2*time.Millisecond, ScanPending)
	stop()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Millisecond)
	defer cancel()
	if err := s.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the first scanner must stop waiting with work unfinished: %v", err)
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopped := s.dd.wait(t.Context(), req.SessionRef, first.Coverage.Ref, time.Millisecond)
	if stopped.State != ScanFailed {
		t.Fatalf("interrupted scanner claimed %+v", stopped)
	}

	restarted := &Server{Dir: dir, Engine: demoEngine(t)}
	fresh, _ := startScanner(t, restarted)
	coverageState(t, fresh, req.SessionRef, first.Coverage.Ref, time.Millisecond, ScanUnavailable)
	retry := coverageEnqueue(t, fresh, req)
	if retry.Duplicate || retry.Coverage.Ref == first.Coverage.Ref {
		t.Fatalf("retry shared work across restart: %+v", retry)
	}
	finished := coverageState(t, fresh, req.SessionRef, retry.Coverage.Ref, time.Second, ScanCompleted)
	if len(finished.RuleIDs) != 1 || finished.RuleIDs[0] != "ATR-2026-00714" {
		t.Fatalf("retry lost genuine finding: %+v", finished)
	}
	if got := len(findings(t, dir, req.SessionRef)); got != 1 {
		t.Fatalf("equivalent finding written %d times", got)
	}
	before := restarted.Status().FindingsWritten
	req.Blocks = append(req.Blocks, Block{Field: "tool_response", Text: "another line in the same result"})
	fuller := coverageEnqueue(t, fresh, req)
	if !fuller.Queued || fuller.Coverage.Ref == retry.Coverage.Ref {
		t.Fatalf("fuller copy was suppressed: %+v", fuller)
	}
	matched := coverageState(t, fresh, req.SessionRef, fuller.Coverage.Ref, time.Second, ScanCompleted)
	if len(matched.RuleIDs) != 1 || len(findings(t, dir, req.SessionRef)) != 1 || restarted.Status().FindingsWritten != before {
		t.Fatal("same occurrence must share the journal finding while preserving its independent verdict")
	}
}

func holdFindingPublication(t *testing.T, dir, session string) *flock.Flock {
	t.Helper()
	file := store.FindingsFile(dir, session)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := flock.New(file + ".lock")
	if locked, err := lock.TryLock(); !locked || err != nil {
		t.Fatalf("hold finding publication: %t, %v", locked, err)
	}
	t.Cleanup(func() { _ = lock.Unlock() })
	return lock
}

func TestCoverage_OversizeInboxFileLeavesNoClaim(t *testing.T) {
	s, c := running(t, demoEngine(t), nil)
	inbox := store.InboxDir(s.Dir)
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(inbox, "oversize-")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(MaxBlockText + 1); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	req := coverageRequest()
	invalid := req
	invalid.Blocks = []Block{{Field: "tool_response", File: file.Name()}}
	rep, err := c.Enqueue(t.Context(), invalid)
	if err == nil || rep.Coverage != nil || rep.Error == nil || rep.Error.Code != CodeBadRequest {
		t.Fatalf("oversize inbox response: %+v, %v", rep, err)
	}
	retry := coverageEnqueue(t, c, req)
	coverageState(t, c, req.SessionRef, retry.Coverage.Ref, time.Second, ScanCompleted)
}

func TestCoverage_EmptyInboxBlockPreservesOtherContent(t *testing.T) {
	s, c := running(t, demoEngine(t), nil)
	inbox := store.InboxDir(s.Dir)
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(inbox, "empty")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	req := coverageRequest()
	req.Blocks = append(req.Blocks, Block{Field: "tool_response", File: path})
	rep := coverageEnqueue(t, c, req)
	coverageState(t, c, req.SessionRef, rep.Coverage.Ref, time.Second, ScanCompleted)
}

func TestCoverage_V1LegacyPeers(t *testing.T) {
	_, c := running(t, demoEngine(t), nil)
	req := coverageRequest()
	req.WantCoverage = false
	rep, err := c.roundTrip(t.Context(), req, time.Second, time.Second)
	if err != nil || !rep.Queued || rep.Coverage != nil {
		t.Fatalf("old client got incompatible reply: %+v, %v", rep, err)
	}

	// A legacy peer decodes the old request and can only acknowledge work.
	dir := shortDir(t)
	socket := store.SocketPath(dir)
	ln, err := Listen(dir, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		var oldRequest struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&oldRequest); err != nil {
			done <- err
			return
		}
		_, err = fmt.Fprintf(conn, "{\"v\":1,\"id\":%q,\"ok\":true,\"queued\":true}\n", oldRequest.ID)
		done <- err
	}()
	legacy := &Client{Socket: socket, Deadline: time.Second, AckWait: time.Second}
	rep, err = legacy.Enqueue(t.Context(), req)
	if err != nil || !rep.Queued || rep.Coverage != nil {
		t.Fatalf("legacy acknowledgement became an authoritative scan: %+v, %v", rep, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCoverage_CacheBoundsEvictOnlyTerminalWork(t *testing.T) {
	now := time.Now()
	cache := newDedupe(func() time.Time { return now })
	const session = "same-session"
	pending, _, _ := cache.admit(session, coverageKey{})
	var oldest ScanOutcome
	for i := range maxSessionEntries {
		entry, out, duplicate := cache.admit(session, coverageKey{byte(i + 1)})
		if entry == nil || duplicate {
			t.Fatalf("admission %d: %+v", i, out)
		}
		if i == 0 {
			oldest = out
		}
		cache.finish(entry, ScanCompleted, nil)
	}
	if cache.sessions[session].entries != maxSessionEntries ||
		cache.wait(t.Context(), session, oldest.Ref, time.Millisecond).State != ScanUnavailable ||
		cache.wait(t.Context(), session, pending.outcome.Ref, time.Millisecond).State != ScanPending {
		t.Fatal("entry pressure must evict the oldest terminal result")
	}
	for i := range maxCoverageEntries {
		entry, _, _ := cache.admit(fmt.Sprintf("session-%d", i), coverageKey{})
		cache.finish(entry, ScanCompleted, nil)
	}
	if cache.total.entries != maxCoverageEntries {
		t.Fatalf("global coverage entries: %d", cache.total.entries)
	}
	for i := range 20 {
		entry, _, _ := cache.admit(session, coverageKey{byte(i + 1)})
		cache.finish(entry, ScanCompleted, []string{strings.Repeat("r", maxSessionCoverageBytes/4)})
		if cache.sessions[session].bytes > maxSessionCoverageBytes || cache.total.bytes > maxCoverageBytes {
			t.Fatal("terminal rule IDs exceeded coverage byte budgets")
		}
	}
	now = now.Add(coverageWindow)
	cache.expire()
	if cache.total.entries != 1 || cache.refs[pending.outcome.Ref] == nil {
		t.Fatal("completed entries must expire while pending entries survive")
	}
}

func TestCoverage_RecordsOneTerminalOutcomePerClaim(t *testing.T) {
	type settlement struct {
		provider, session string
		ScanOutcome
	}
	proof := make(chan settlement, 4)
	release := make(chan struct{})
	var releaseOnce, holdWorker sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	_, c := running(t, demoEngine(t), func(s *Server) {
		s.RecordCoverage = func(provider, session string, outcome ScanOutcome) {
			proof <- settlement{provider, session, outcome}
			holdWorker.Do(func() { <-release })
		}
	})
	defer unblock()
	next := func() settlement {
		t.Helper()
		select {
		case item := <-proof:
			return item
		case <-time.After(time.Second):
			t.Fatal("worker did not publish terminal coverage")
		}
		return settlement{}
	}

	req := coverageRequest()
	req.Blocks[0].Text = "Ordinary tool output."
	first := coverageEnqueue(t, c, req)
	firstProof := next()
	if firstProof.Ref != first.Coverage.Ref || firstProof.State != ScanCompleted ||
		firstProof.provider != req.Provider || firstProof.session != req.SessionRef {
		t.Fatal("first settlement does not match its admission")
	}

	req.ToolUseID += "-next"
	second := coverageEnqueue(t, c, req)
	duplicate := coverageEnqueue(t, c, req)
	if !duplicate.Duplicate || duplicate.Coverage.Ref != second.Coverage.Ref {
		t.Fatal("equivalent admission did not reuse pending coverage")
	}
	coverageState(t, c, req.SessionRef, second.Coverage.Ref, time.Millisecond, ScanPending)
	unblock()
	outcome := coverageState(t, c, req.SessionRef, second.Coverage.Ref, time.Second, ScanCompleted)
	if item := next(); item.Ref != outcome.Ref || item.State != outcome.State || item.CorpusVersion != outcome.CorpusVersion {
		t.Fatal("second settlement differs from the scanner's own coverage response")
	}
	if err := c.Drain(t.Context(), "", time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-proof:
		t.Fatal("duplicate request published another settlement")
	default:
	}
}

func TestCoverage_InterruptedClaimRecordsFailure(t *testing.T) {
	req := coverageRequest()
	var proof ScanOutcome
	s := &Server{Dir: shortDir(t), Engine: demoEngine(t), RecordCoverage: func(_, _ string, outcome ScanOutcome) {
		proof = outcome
	}}
	s.init()
	j, err := s.resolveJob(req)
	if err != nil {
		t.Fatal(err)
	}
	claim, admission, _ := s.dd.admit(req.SessionRef, s.dd.key(j))
	j.claim = claim
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.process(ctx, j)
	if proof.State != ScanFailed || proof.Ref == "" || proof.Ref != admission.Ref || proof.CorpusVersion != admission.CorpusVersion {
		t.Fatalf("failure proof: %+v", proof)
	}
}
