package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
)

// constraintServer answers the three constraint endpoints and checks that
// each carries the same workload credentials as /evaluate.
func constraintServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte)) *memhttptest.Server {
	t.Helper()
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get(headerAuthorization); h != "Bearer "+testAPIKey {
			t.Errorf("Authorization = %q", h)
		}
		if h := r.Header.Get(headerWorkloadToken); h != testWorkloadToken {
			t.Errorf("workload token = %q", h)
		}
		body, _ := io.ReadAll(r.Body)
		handle(w, r, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchConstraintPack_StatusMeanings(t *testing.T) {
	status, etag := http.StatusOK, `"`+strings.Repeat("e", 64)+`"`
	srv := constraintServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.URL.Path != constraintPackPath || r.URL.Query().Get("repo") != "github.com/o/r" {
			t.Errorf("url = %s", r.URL)
		}
		if status == http.StatusOK {
			w.Header().Set("ETag", etag)
		}
		w.WriteHeader(status)
		if status == http.StatusServiceUnavailable {
			_, _ = w.Write([]byte(`{"readiness":"stale","retryable":true}`))
		} else if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"pack_version":1}`))
		}
	})
	c, _ := newTestClient(t, srv.URL, false)
	ctx := context.Background()
	p, err := c.FetchConstraintPack(ctx, "github.com/o/r", "", "")
	if err != nil || p.ETag != etag || string(p.Body) != `{"pack_version":1}` {
		t.Fatalf("200 = %+v %v", p, err)
	}
	status = http.StatusNotModified
	if p, err := c.FetchConstraintPack(ctx, "github.com/o/r", "", etag); err != nil || !p.NotModified {
		t.Fatalf("304 = %+v %v", p, err)
	}
	status = http.StatusServiceUnavailable
	if p, err := c.FetchConstraintPack(ctx, "github.com/o/r", "", ""); err != nil || !p.Unready || p.Readiness != "stale" {
		t.Fatalf("503 = %+v %v", p, err)
	}
	status = http.StatusNotFound
	if _, err := c.FetchConstraintPack(ctx, "github.com/o/r", "", ""); err == nil {
		t.Fatal("404 must be an error")
	}
}

// A compressing proxy re-labels Core's strong ETag weak. The pack must still
// carry the strong form, the only one the facts schema accepts; otherwise
// Core refuses every set of facts as malformed and no rule is ever checked.
func TestFetchConstraintPack_WeakETagFromProxyIsMadeStrong(t *testing.T) {
	strong := `"` + strings.Repeat("a", 64) + `"`
	srv := constraintServer(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("ETag", "W/"+strong)
		_, _ = w.Write([]byte(`{"pack_version":1}`))
	})
	c, _ := newTestClient(t, srv.URL, false)
	p, err := c.FetchConstraintPack(context.Background(), "github.com/o/r", "", "")
	if err != nil || p.ETag != strong {
		t.Fatalf("ETag = %q (%v), want %q", p.ETag, err, strong)
	}
}

func TestAcknowledge_RefusalIsTypedAndBodyIsExact(t *testing.T) {
	refuse := false
	srv := constraintServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		var got map[string]any
		_ = json.Unmarshal(body, &got)
		if r.URL.Path != acknowledgementsPath || got["session_id"] != "run-1" || got["channel"] != "prompt" {
			t.Errorf("request = %s %s", r.URL.Path, body)
		}
		if refuse {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"session_mismatch","finding_id":"f-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"request_id":"r","acknowledgements":[{"finding_id":"f-1","grant":"once"}],"continuation":"tok"}`))
	})
	c, _ := newTestClient(t, srv.URL, false)
	req := AckRequest{RequestID: "r", SessionID: "run-1", Channel: "prompt", Items: []AckItem{{FindingID: "f-1", Type: "exception"}}}
	resp, err := c.Acknowledge(context.Background(), req)
	if err != nil || resp.Continuation != "tok" || resp.Acknowledgements[0].Grant != "once" {
		t.Fatalf("ack = %+v %v", resp, err)
	}
	refuse = true
	_, err = c.Acknowledge(context.Background(), req)
	var refusal *AckRefusal
	if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden || refusal.Code != "session_mismatch" {
		t.Fatalf("refusal = %v", err)
	}
}

func TestIssueClaimNonce(t *testing.T) {
	srv := constraintServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.Method != http.MethodPost || r.URL.Path != claimNoncePath {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"agent_id":"a","nonce":"n-1","expires_at":"2026-11-05T01:05:00Z"}`))
	})
	c, _ := newTestClient(t, srv.URL, false)
	n, err := c.IssueClaimNonce(context.Background())
	if err != nil || n.Nonce != "n-1" || n.AgentID != "a" {
		t.Fatalf("nonce = %+v %v", n, err)
	}
}

func TestParseEvaluation_ReadsTheConstraintDecision(t *testing.T) {
	e := parseEvaluation([]byte(`{"verdict":"require_approval","action":"require_approval",
	  "constraint_decision":{"decision_id":"d","readiness":"ready","unresolved":[{"finding_id":"f","label":"x","result":"violation","approver":"self","replies":["exception","wrong"]}]},
	  "approval":{"approver":"self","finding_id":"f"}}`))
	if !e.SelfApproval() || e.ConstraintDecision == nil || e.ConstraintDecision.Unresolved[0].FindingID != "f" {
		t.Fatalf("evaluation = %+v", e)
	}
	if parseEvaluation([]byte(`{"verdict":"require_approval","approval":{"approver":"admin"}}`)).SelfApproval() {
		t.Fatal("an admin approval is not a self approval")
	}
	if parseEvaluation([]byte(`{"verdict":"require_approval"}`)).SelfApproval() {
		t.Fatal("no route means the existing admin hold")
	}
}

func TestCoreRedirectNeverReplaysWorkloadHeaders(t *testing.T) {
	var hits, attempts atomic.Int32
	target := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	source := constraintServer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		attempts.Add(1)
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	})
	c, _ := newTestClient(t, source.URL, false)
	if _, err := c.Emit(t.Context(), sampleEvent()); err == nil {
		t.Error("accepted redirect")
	}
	if attempts.Load() != 1 || hits.Load() != 0 {
		t.Fatalf("source %d target %d", attempts.Load(), hits.Load())
	}
}
