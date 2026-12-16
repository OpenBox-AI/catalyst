package memhttptest_test

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
)

// TestRequestContextSurvivesKeepAlive pins that a live request's context is
// never cancelled by the transport. net/http aborts its background read after
// each response by setting a read deadline in the past; bufconn fires that
// deadline from an asynchronous timer, and when the client's next request on
// the same keep-alive conn wins the race, the timer lands after the deadline
// was cleared and leaves the conn permanently "timed out". The next request's
// context is then cancelled while the client is still waiting, and a handler
// that honours it (fakecore's scripted Delay) answers 200 with an empty body.
func TestRequestContextSurvivesKeepAlive(t *testing.T) {
	const want = "ok"
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(time.Millisecond):
		case <-r.Context().Done():
			return // the same early return fakecore's held response takes
		}
		_, _ = io.WriteString(w, want)
	}))
	client := srv.Client()

	for i := 0; i < 500; i++ {
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("request %d: read body: %v", i, err)
		}
		if string(body) != want {
			t.Fatalf("request %d: body = %q, want %q: the request context was cancelled while the client was still waiting", i, body, want)
		}
	}
}
