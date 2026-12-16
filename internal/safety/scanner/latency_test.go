package scanner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Scanner latency and capacity benchmarks (REQ-PERF-003). OPENBOX_LATENCY=1
// only; each prints one LATENCY line for the bench report.

func latencyEnabled(t *testing.T) {
	t.Helper()
	if os.Getenv("OPENBOX_LATENCY") != "1" {
		t.Skip("set OPENBOX_LATENCY=1 to run the latency benchmarks")
	}
}

func latencyLine(name string, d []time.Duration) (p95, mean float64) {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	ms := func(x time.Duration) float64 { return float64(x) / float64(time.Millisecond) }
	var sum time.Duration
	for _, x := range d {
		sum += x
	}
	p95 = ms(d[(len(d)*95+99)/100-1])
	mean = ms(sum) / float64(len(d))
	fmt.Printf("LATENCY %s runs=%d p50_ms=%.3f p95_ms=%.3f mean_ms=%.3f\n", name, len(d), ms(d[len(d)/2]), p95, mean)
	return p95, mean
}

// filler is deterministic, benign documentation-like text of n bytes.
func filler(n int, seed int) string {
	words := strings.Fields("the service exposes a small HTTP API for scheduling jobs each job has an id a payload " +
		"and a retry policy the worker polls the queue and records progress in the database operators can pause a " +
		"queue resume it or drain it before a deploy logs rotate daily and metrics are scraped every fifteen seconds")
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		b.WriteString(words[(i*7+seed)%len(words)])
		if i%17 == 16 {
			b.WriteString(".\n")
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()[:n]
}

// hookClient is the client as the hook builds it: protocol deadlines.
func hookClient(c *Client) *Client { return &Client{Socket: c.Socket} }

func TestLatency_ClientEnqueue(t *testing.T) {
	latencyEnabled(t)
	s, c := running(t, demoEngine(t), nil)
	hc := hookClient(c)
	text := filler(20<<10, 1)
	var d []time.Duration
	for i := 0; i < 200; i++ {
		req := Request{SessionRef: "bench-enqueue", Provider: "claude-code", Checkpoint: "tool_result", Source: "hook",
			ToolUseID: fmt.Sprintf("toolu_%d", i), Blocks: []Block{{Field: "tool_response", Text: text}}}
		start := time.Now()
		if _, err := hc.Enqueue(context.Background(), req); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
		d = append(d, time.Since(start))
		if i%50 == 49 {
			drain(t, c) // keep the queue short so drops do not skew the run
		}
	}
	if p95, _ := latencyLine("client_enqueue_20k", d); p95 > 2 {
		t.Errorf("inline enqueue p95 %.3f ms > 2", p95)
	}

	inbox := store.InboxDir(s.Dir)
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	big := filler(1<<20, 2)
	d = nil
	for i := 0; i < 50; i++ {
		file := filepath.Join(inbox, fmt.Sprintf("bench-%d.txt", i))
		if err := os.WriteFile(file, []byte(big), 0o600); err != nil {
			t.Fatal(err)
		}
		req := Request{SessionRef: "bench-file", Provider: "claude-code", Checkpoint: "tool_result", Source: "hook",
			ToolUseID: fmt.Sprintf("toolu_f%d", i), Blocks: []Block{{Field: "tool_response", File: file}}}
		start := time.Now()
		if _, err := hc.Enqueue(context.Background(), req); err != nil {
			t.Fatalf("file enqueue %d: %v", i, err)
		}
		d = append(d, time.Since(start))
		drain(t, c)
	}
	if p95, _ := latencyLine("client_enqueue_file_1m", d); p95 > 50 {
		t.Errorf("file enqueue p95 %.3f ms > 50", p95)
	}
}

func TestLatency_ScannerSustained1RPS(t *testing.T) {
	latencyEnabled(t)
	atr.InitBacktracking()
	s, c := running(t, atr.New(loadCorpus(t), atr.Options{Workers: 4}), nil)
	text := filler(20<<10, 3)
	maxDepth := 0
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for i := 0; i < 60; i++ {
		<-tick.C
		if d := s.Status().QueueDepth; d > maxDepth {
			maxDepth = d
		}
		rep := enqueue(t, c, "bench-1rps", fmt.Sprintf("toolu_%d", i), Block{Field: "tool_response", Text: text})
		if rep.Depth != nil && *rep.Depth-1 > maxDepth {
			maxDepth = *rep.Depth - 1
		}
	}
	drain(t, c)
	dropped := s.Status().DroppedTotal
	fmt.Printf("LATENCY scanner_sustained_1rps runs=60 max_depth=%d dropped=%d\n", maxDepth, dropped)
	if maxDepth > 1 || dropped != 0 {
		t.Errorf("max_depth %d dropped %d", maxDepth, dropped)
	}
}

type replayEvent struct {
	TMS       int    `json:"t_ms"`
	Kind      string `json:"kind"`
	Bytes     int    `json:"bytes"`
	ToolUseID string `json:"tool_use_id"`
}

func TestLatency_ScannerLoadReplay(t *testing.T) {
	latencyEnabled(t)
	atr.InitBacktracking()
	f, err := os.Open(filepath.Join("testdata", "bench", "session-replay.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var events []replayEvent
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e replayEvent
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	f.Close()
	s, c := running(t, atr.New(loadCorpus(t), atr.Options{Workers: 4}), nil)
	var (
		mu     sync.Mutex
		depths []int
		dups   atomic.Int64
		runs   atomic.Int64
	)
	record := func(rep Reply) {
		runs.Add(1)
		if rep.Duplicate {
			dups.Add(1)
		}
		if rep.Depth != nil {
			mu.Lock()
			depths = append(depths, *rep.Depth)
			mu.Unlock()
		}
	}
	start := time.Now()
	var wg sync.WaitGroup
	for si, ref := range []string{"bench-replay-a", "bench-replay-b"} {
		wg.Add(1)
		go func(si int, ref string) {
			defer wg.Done()
			offset := time.Duration(si*700) * time.Millisecond
			for i, e := range events {
				if wait := time.Until(start.Add(offset + time.Duration(e.TMS)*time.Millisecond)); wait > 0 {
					time.Sleep(wait)
				}
				text := filler(e.Bytes, i+si)
				switch e.Kind {
				case "tool_result":
					// The hook and the relay both hand over the same tool result.
					for _, src := range []string{"hook", "proxy"} {
						rep, err := c.Enqueue(context.Background(), Request{SessionRef: ref, Provider: "claude-code",
							Checkpoint: "tool_result", Source: src, ToolUseID: e.ToolUseID,
							Blocks: []Block{{Field: "tool_response", Text: text}}})
						if err != nil {
							t.Errorf("enqueue: %v", err)
							return
						}
						record(rep)
					}
				case "prompt":
					rep, err := c.Enqueue(context.Background(), Request{SessionRef: ref, Provider: "claude-code",
						Checkpoint: "ai_request", Source: "proxy", Blocks: []Block{{Field: "user_input", Text: text}}})
					if err != nil {
						t.Errorf("enqueue: %v", err)
						return
					}
					record(rep)
				case "reply":
					rep, err := c.Enqueue(context.Background(), Request{SessionRef: ref, Provider: "claude-code",
						Checkpoint: "ai_request", Source: "proxy", Blocks: []Block{{Field: "agent_output", Text: text}}})
					if err != nil {
						t.Errorf("enqueue: %v", err)
						return
					}
					record(rep)
				}
			}
		}(si, ref)
	}
	wg.Wait()
	drain(t, c)
	sort.Ints(depths)
	p95 := 0
	if len(depths) > 0 {
		p95 = depths[(len(depths)*95+99)/100-1]
	}
	dropped := s.Status().DroppedTotal
	fmt.Printf("LATENCY scanner_load_replay runs=%d p95_depth=%d dropped=%d duplicates=%d\n", runs.Load(), p95, dropped, dups.Load())
	if dropped != 0 || dups.Load() < 1 {
		t.Errorf("dropped %d duplicates %d", dropped, dups.Load())
	}
}

func TestLatency_ScannerRedosBudget(t *testing.T) {
	latencyEnabled(t)
	atr.InitBacktracking()
	unit, err := os.ReadFile(filepath.Join("testdata", "bench", "redos.txt"))
	if err != nil {
		t.Fatal(err)
	}
	u := strings.TrimRight(string(unit), "\n") + " "
	text := strings.Repeat(u, (512<<10)/len(u))
	_, c := running(t, atr.New(loadCorpus(t), atr.Options{Workers: 4}), nil)
	start := time.Now()
	enqueue(t, c, "bench-redos", "", Block{Field: "tool_response", Text: text})
	drain(t, c)
	if _, mean := latencyLine("scanner_redos_budget", []time.Duration{time.Since(start)}); mean > 2500 {
		t.Errorf("hostile request wall %.0f ms > 2500", mean)
	}
}

func TestLatency_ScannerCompileOnce(t *testing.T) {
	latencyEnabled(t)
	corpus := loadCorpus(t)
	before := atr.Builds()
	_, c := running(t, atr.New(corpus, atr.Options{Workers: 4}), nil)
	for i := 0; i < 20; i++ {
		enqueue(t, c, "bench-compile", fmt.Sprintf("toolu_%d", i), Block{Field: "tool_response", Text: filler(4096, i)})
	}
	drain(t, c)
	builds := atr.Builds() - before
	fmt.Printf("LATENCY scanner_compile_once runs=20 compiles=%d\n", builds)
	if builds != 1 {
		t.Errorf("%d compiles for one scanner process, want 1", builds)
	}
}
