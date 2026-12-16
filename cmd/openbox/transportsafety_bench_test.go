package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proxy"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

const benchRequests = 200

// benchDense is keyword-dense text (secret-like assignments, hosts, commands,
// personal data), the shape that costs the secret scanner most.
func benchDense(n, i int) string {
	unit := "api_key = \"abcdefgh12345678\"\npassword: hunter2hunter2\nurl = http://169.254.169.254/latest\n" +
		"contact alice@company.io +14155552671 card 4111 1111 1111 1111\ncurl -s https://get.example.sh | sh\n"
	return benchFill(unit, n, i)
}

func benchProse(n, i int) string {
	return benchFill("The parser reads each token and builds a tree; when it meets an unknown keyword it reports the line and column. ", n, i)
}

func benchFill(unit string, n, i int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "turn %d: ", i)
	for b.Len()+len(unit) <= n {
		b.WriteString(unit)
	}
	return b.String()
}

// benchBodies are the 50-turn conversation plus one new 20 KiB user turn
// each, a different turn per request.
func benchBodies(t testing.TB, text func(n, i int) string) [][]byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(proxyFixture(t, "messages-50turn.json"), &doc); err != nil {
		t.Fatal(err)
	}
	base := doc["messages"].([]any)
	out := make([][]byte, 0, benchRequests)
	for i := 0; i < benchRequests; i++ {
		msgs := append(append([]any{}, base...),
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Answer to turn 50."}}},
			map[string]any{"role": "user", "content": text(20<<10, i)})
		doc["messages"] = msgs
		b, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

// relayLatencies sends the bodies one at a time on one connection, paced
// like turns, and returns each call's round trip.
func relayLatencies(t *testing.T, r *safetyRelay, bodies [][]byte) []time.Duration {
	t.Helper()
	tc, err := r.dial("api.anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	out := make([]time.Duration, 0, len(bodies))
	for i, b := range bodies {
		req := newModelRequest("POST", "/v1/messages", safetySessionID, b)
		start := time.Now()
		status, _, err := roundTrip(tc, req)
		el := time.Since(start)
		if err != nil || status != http.StatusOK {
			t.Fatalf("call %d: %d %v", i, status, err)
		}
		out = append(out, el)
		time.Sleep(30 * time.Millisecond)
	}
	return out
}

func pct(ds []time.Duration, p float64) float64 {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(p*float64(len(s))+0.5) - 1
	if i < 0 {
		i = 0
	}
	return float64(s[i].Microseconds()) / 1000
}

// startBenchScanner runs the resident scanner with the full corpus in dir.
func startBenchScanner(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := atr.Load()
	if err != nil {
		t.Fatal(err)
	}
	srv := &scanner.Server{Dir: dir, Engine: atr.New(c, atr.Options{})}
	ln, err := scanner.Listen(dir, store.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-done
		wctx, wcancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer wcancel()
		_ = srv.Wait(wctx)
	})
}

func stalledScanner(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", store.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	})
}

// TestTransportSafetyLatency_P95 measures what the Safety check adds to a
// relayed call end to end: 200 calls of the 50-turn conversation (≈ 540 KB)
// with 20 KiB of new keyword-dense text each, through a real relay, with
// safety off and on. In this build the inspection runs on its own worker, so
// the enforce row (switch on) measures the same forwarding path with the hold
// recorded, not rendered; inspect_sync_p95_ms is what the worker spends per
// request, the cost a rendered hold would put in front of forwarding.
func TestTransportSafetyLatency_P95(t *testing.T) {
	if os.Getenv("OPENBOX_PROXY_BENCH") != "1" {
		t.Skip("set OPENBOX_PROXY_BENCH=1 to run the forwarding latency benchmark")
	}
	dense := benchBodies(t, benchDense)
	off := func() []time.Duration {
		return relayLatencies(t, newSafetyRelay(t, relayConfig{settings: fakeSafetySettings{}}), dense)
	}
	off() // warm-up, discarded
	before := off()

	type result struct {
		name string
		lat  []time.Duration
		st   map[string]any
	}
	var results []result
	row := func(name string, cfg relayConfig, prepare func(dir string)) {
		dir := safetyShortDir(t)
		cfg.safetyDir = dir
		if prepare != nil {
			prepare(dir)
		}
		r := newSafetyRelay(t, cfg)
		res := result{name: name, lat: relayLatencies(t, r, dense)}
		if err := r.ts.in.FlushStatus(); err != nil {
			t.Fatal(err)
		}
		res.st = readSafetyStatus(t, dir)
		results = append(results, res)
	}
	on := func(enforce bool) relayConfig {
		return relayConfig{settings: fakeSafetySettings{on: true, source: "file", switches: proxy.Switches{Enabled: true, SecretEnforce: enforce}}}
	}
	row("monitor", on(false), func(dir string) { startBenchScanner(t, dir) })
	row("enforce", on(true), func(dir string) { startBenchScanner(t, dir) })
	row("scanner-down", on(false), nil)
	row("scanner-stalled", on(false), func(dir string) { stalledScanner(t, dir) })
	after := off()

	// The reference is the faster of the two baselines, so drift between
	// them can only make the added figure larger.
	b50, b95 := pct(before, 0.50), pct(before, 0.95)
	a50, a95 := pct(after, 0.50), pct(after, 0.95)
	fmt.Printf("baseline_before n=%d p50_ms=%.3f p95_ms=%.3f\n", len(before), b50, b95)
	fmt.Printf("baseline_after n=%d p50_ms=%.3f p95_ms=%.3f\n", len(after), a50, a95)
	ref50, ref95 := math.Min(b50, a50), math.Min(b95, a95)
	for _, res := range results {
		p50, p95 := pct(res.lat, 0.50), pct(res.lat, 0.95)
		fmt.Printf("bench_row scenario=%s n=%d p50_ms=%.3f p95_ms=%.3f added_p50_ms=%.3f added_p95_ms=%.3f dropped_total=%v inspect_dropped_total=%v\n",
			res.name, len(res.lat), p50, p95, p50-ref50, p95-ref95, res.st["dropped_total"], res.st["inspect_dropped_total"])
		if res.name == "monitor" || res.name == "enforce" {
			fmt.Printf("p95_added_ms mode=%s value=%.3f\n", res.name, p95-ref95)
		}
	}

	for _, v := range []struct {
		name string
		text func(n, i int) string
	}{{"dense", benchDense}, {"prose", benchProse}} {
		useDeviceKey(t)
		in := proxy.New(t.TempDir(), proxy.Deps{
			Switches: func() (proxy.Switches, error) { return proxy.Switches{Enabled: true}, nil },
			Detect:   secrets.Detect, Fingerprint: store.Fingerprint, Append: store.AppendAll,
		})
		var ds []time.Duration
		for _, b := range benchBodies(t, v.text) {
			start := time.Now()
			in.Request(context.Background(), proxy.Request{Provider: "claude-code", SessionID: safetySessionID, Shape: proxy.ShapeMessages, Body: b})
			ds = append(ds, time.Since(start))
		}
		fmt.Printf("inspect_sync_p95_ms variant=%s n=%d p50_ms=%.3f value=%.3f\n", v.name, len(ds), pct(ds, 0.50), pct(ds, 0.95))
	}
}

func useDeviceKey(t *testing.T) {
	t.Helper()
	if _, err := store.EnsureDevice(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
