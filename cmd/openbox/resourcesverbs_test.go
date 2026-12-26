//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
)

type verbLane struct {
	mu    sync.Mutex
	asked []api.Req
	paths []string
}

func (l *verbLane) HandleCtx(_ context.Context, path string, _ int, req api.Req) (any, error) {
	l.mu.Lock()
	l.paths, l.asked = append(l.paths, path), append(l.asked, req)
	l.mu.Unlock()
	switch path {
	case "/acquire":
		return &api.AcquireResp{Reason: "3.0 GB is not there now. You are number 1 in the queue.", Queue: 1}, nil
	case "/review":
		return &api.ReviewResp{FalseRate: -1}, nil
	case "/config":
		return map[string]any{"dry_run": true}, nil
	}
	return &api.CountResp{N: 1, Note: "ok"}, nil
}

// serveVerbLane serves a fake lane in a short directory and returns it.
func serveVerbLane(t *testing.T, l lane.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "obcv")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lane.Serve(ctx, dir, l) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serving test resource lane: %v", err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("removing test resource lane: %v", err)
		}
	})
	// bind creates the socket file before listen allows a client to connect.
	socket := lane.SocketPath(dir)
	deadline := time.Now().Add(time.Second)
	for {
		conn, err := net.DialTimeout("unix", socket, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return dir
		}
		if time.Now().After(deadline) {
			t.Fatalf("resource lane never listened on %s: %v", socket, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The verbs the desktop and scripts use speak the lane's API, and --json is
// the lane's answer on one line.
func TestResourcesVerbs(t *testing.T) {
	l := &verbLane{}
	dir := serveVerbLane(t, l)

	a, out, errb := testApp(nil)
	if code := a.runResources([]string{"acquire", "--dir", dir, "--kind", "compose", "--purpose", "integration tests", "--json"}); code != exitUsage {
		t.Fatalf("acquire exit %d, stderr %q", code, errb.String())
	}
	var r api.AcquireResp
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Granted || r.Queue != 1 {
		t.Fatalf("acquire --json = %q (%v)", out.String(), err)
	}

	a, out, _ = testApp(nil)
	if code := a.runResources([]string{"release", "L1", "--dir", dir}); code != exitOK || !strings.Contains(out.String(), "released 1") {
		t.Fatalf("release exit %d: %q", code, out.String())
	}
	a, out, _ = testApp(nil)
	if code := a.runResources([]string{"review", "mark", "D1", "wrong", "--dir", dir, "--note", "I was using it"}); code != exitOK {
		t.Fatalf("review mark exit %d: %q", code, out.String())
	}
	a, _, errb = testApp(nil)
	if code := a.runResources([]string{"config", "--dir", dir, "--auto-stop", "owner_gone=maybe"}); code != exitUsage {
		t.Fatalf("a bad --auto-stop was sent: exit %d %q", code, errb.String())
	}

	for _, bad := range [][]string{{"config", "--runaway-stop", "maybe"}, {"incident", "ra07"}, {"incident", "ra07", "maybe"}} {
		a, _, errb = testApp(nil)
		if code := a.runResources(append(bad, "--dir", dir)); code != exitUsage {
			t.Fatalf("%v was sent: exit %d %q", bad, code, errb.String())
		}
	}
	for _, good := range [][]string{{"config", "--runaway-stop=false"}, {"incident", "ra07", "allow"}, {"incident", "ra07", "block"}} {
		a, _, errb = testApp(nil)
		if code := a.runResources(append(good, "--dir", dir)); code != exitOK {
			t.Fatalf("%v: exit %d %q", good, code, errb.String())
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if got := strings.Join(l.paths, " "); got != "/acquire /release /review /config /incident /incident" {
		t.Fatalf("asked %s", got)
	}
	if q := l.asked[0]; q.Kind != "compose" || q.Purpose != "integration tests" || q.Via != "cli" {
		t.Fatalf("acquire sent %+v", q)
	}
	if q := l.asked[3]; q.RunawayStop == nil || *q.RunawayStop {
		t.Fatalf("config sent %+v", q)
	}
	for i, allow := range map[int]bool{4: true, 5: false} {
		if q := l.asked[i]; q.IncidentID != "ra07" || q.Approve == nil || *q.Approve != allow {
			t.Fatalf("incident sent %+v", q)
		}
	}
	if q := l.asked[2]; q.DecisionID != "D1" || q.Verdict != "wrong" || q.Note != "I was using it" {
		t.Fatalf("review sent %+v", q)
	}
}

// With no lane the verbs say so and exit 3, which the desktop reads as
// "not running".
func TestResourcesVerbsWithNoLane(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "obcv")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	a, _, errb := testApp(nil)
	if code := a.runResources([]string{"inbox", "--dir", dir}); code != exitUnreachable || !strings.Contains(errb.String(), "not running") {
		t.Fatalf("exit %d: %q", code, errb.String())
	}
}
