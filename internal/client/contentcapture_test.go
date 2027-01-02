package client

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
)

const (
	captureRequestMarker  = "capture-request-body-marker"
	captureResponseMarker = "capture-response-body-marker"
)

// rawBodyServer records the bytes of every request it receives.
func rawBodyServer(t *testing.T) (*memhttptest.Server, func() [][]byte) {
	t.Helper()
	var mu sync.Mutex
	var bodies [][]byte
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"verdict":"allow"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() [][]byte {
		mu.Lock()
		defer mu.Unlock()
		return append([][]byte(nil), bodies...)
	}
}

func captureTestClient(t *testing.T, baseURL string, resolve func() bool) *Client {
	t.Helper()
	c, err := New(Config{
		BaseURL:            baseURL,
		APIKey:             testAPIKey,
		WorkloadPrivateKey: testWorkloadKey,
		tokens:             &fakeTokenSource{token: testWorkloadToken},
		ContentCapture:     resolve,
		RetryBase:          durPtr(time.Millisecond),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// emitCall sends one completed relayed call and returns its outbound bytes.
func emitCall(t *testing.T, c *Client, sent func() [][]byte, id int) []byte {
	t.Helper()
	ev := modelCallEvent(EventTurnCompleted,
		`{"prompt":"`+captureRequestMarker+`"}`, `{"reply":"`+captureResponseMarker+`"}`)
	ev.EventID = fmt.Sprintf("ev-capture-%d", id)
	if _, err := c.Emit(context.Background(), ev); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	all := sent()
	if len(all) != id+1 {
		t.Fatalf("server saw %d requests after event %d", len(all), id)
	}
	return all[id]
}

func carriesBody(raw []byte) bool {
	return bytes.Contains(raw, []byte(captureRequestMarker)) || bytes.Contains(raw, []byte(captureResponseMarker))
}

// TestEmitAsksContentCaptureOnEveryEvent: one client, built once, follows its
// resolver from one event to the next. That is what lets a long-lived lane
// daemon honour a change to content_capture without a restart.
func TestEmitAsksContentCaptureOnEveryEvent(t *testing.T) {
	srv, sent := rawBodyServer(t)
	var on atomic.Bool
	var asked atomic.Int32
	c := captureTestClient(t, srv.URL, func() bool {
		asked.Add(1)
		return on.Load()
	})

	for i, want := range []bool{true, false, true, false} {
		on.Store(want)
		raw := emitCall(t, c, sent, i)
		if got := carriesBody(raw); got != want {
			t.Errorf("event %d: capture %v, but body on the wire = %v: %s", i, want, got, raw)
		}
	}
	if n := asked.Load(); n != 4 {
		t.Errorf("resolver asked %d times for 4 events, want once per event", n)
	}
}

// BenchmarkEmitRelayedCall is the per-event baseline a lane pays without the
// setting lookup: building, signing and posting one completed relayed call to
// an in-memory core. A lane resolver's own cost is measured against it
// (cmd/openbox BenchmarkLaneContentCaptureResolve).
func BenchmarkEmitRelayedCall(b *testing.B) {
	srv := memhttptest.NewServer(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"verdict":"allow"}`))
	}))
	b.Cleanup(srv.Close)
	c, err := New(Config{
		BaseURL:            srv.URL,
		APIKey:             testAPIKey,
		WorkloadPrivateKey: testWorkloadKey,
		tokens:             &fakeTokenSource{token: testWorkloadToken},
		ContentCapture:     FixedContentCapture(true),
	})
	if err != nil {
		b.Fatal(err)
	}
	ev := modelCallEvent(EventTurnCompleted, `{"prompt":"p"}`, `{"reply":"r"}`)
	b.ResetTimer()
	for i := range b.N {
		ev.EventID = fmt.Sprintf("ev-bench-%d", i)
		if _, err := c.Emit(context.Background(), ev); err != nil {
			b.Fatal(err)
		}
	}
}

// TestEmitWithNoContentCaptureResolverStrips: a client built without a
// resolver never sends a body. Off is the zero value (INV-2).
func TestEmitWithNoContentCaptureResolverStrips(t *testing.T) {
	srv, sent := rawBodyServer(t)
	c := captureTestClient(t, srv.URL, nil)
	if raw := emitCall(t, c, sent, 0); carriesBody(raw) {
		t.Errorf("a client with no resolver sent a body: %s", raw)
	}
}

// A policy must be able to tell "nothing to read" from "not sent".
func TestAGatedCallSaysItsContentWasWithheld(t *testing.T) {
	ev := DevEvent{
		EventID: "e1", EventType: EventToolCall, SessionID: "s", DeveloperDID: "did:aip:x",
		Timestamp: "2026-07-15T00:00:00Z", Tool: Tool{Name: "Bash", Kind: ToolShell},
		Span:    &Span{SemanticType: "shell_command", Stage: "started"},
		Content: &Content{ToolInput: "rm -rf /"},
	}
	if _, marked := activityInput(t, ev)["content_withheld"]; marked {
		t.Error("a call sent with its command is marked withheld")
	}
	in := activityInput(t, stripContent(ev))
	if in["content_withheld"] != true || in["command"] != nil {
		t.Errorf("capture off: activity_input = %v", in)
	}
	if ev.ContentWithheld {
		t.Error("the caller's event was changed")
	}
	ev.Content = nil
	if _, marked := activityInput(t, stripContent(ev))["content_withheld"]; marked {
		t.Error("a call that had no content is marked withheld")
	}
}
