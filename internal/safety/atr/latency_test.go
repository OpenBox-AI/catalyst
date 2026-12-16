package atr

import (
	"fmt"
	"os"
	"sort"
	"testing"
	"time"
)

// Latency benchmarks with asserted bounds (REQ-ENG-008). They run only with
// OPENBOX_LATENCY=1, on an otherwise quiet machine, and print one LATENCY line
// each for the bench report.

func latencyEnabled(t *testing.T) {
	t.Helper()
	if os.Getenv("OPENBOX_LATENCY") != "1" {
		t.Skip("set OPENBOX_LATENCY=1 to run the latency benchmarks")
	}
}

// latencyLine prints the LATENCY line and returns the p95 and mean in ms.
func latencyLine(name string, d []time.Duration) (p95, mean float64) {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	ms := func(x time.Duration) float64 { return float64(x) / float64(time.Millisecond) }
	var sum time.Duration
	for _, x := range d {
		sum += x
	}
	p50 := ms(d[len(d)/2])
	p95 = ms(d[(len(d)*95+99)/100-1])
	mean = ms(sum) / float64(len(d))
	fmt.Printf("LATENCY %s runs=%d p50_ms=%.3f p95_ms=%.3f mean_ms=%.3f\n", name, len(d), p50, p95, mean)
	return p95, mean
}

func benchText(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/bench/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLatency_SyncBlocklist4K(t *testing.T) {
	latencyEnabled(t)
	ids := blocklist20(t)
	s, err := NewSync(ids)
	if err != nil {
		t.Fatal(err)
	}
	s.Compile()
	cmd := benchText(t, "bash-4k.txt")
	ev := Event{Type: EventToolCall, Content: cmd, Fields: map[string]string{"tool_name": "Bash", "tool_args": cmd}}
	var d []time.Duration
	for i := 0; i < 200; i++ {
		start := time.Now()
		s.Evaluate(ev)
		d = append(d, time.Since(start))
	}
	if p95, _ := latencyLine("sync_blocklist_4k", d); p95 > 5 {
		t.Errorf("sync block list p95 %.3f ms > 5", p95)
	}
}

func TestLatency_SyncLoad20(t *testing.T) {
	latencyEnabled(t)
	ids := blocklist20(t)
	if _, err := loadLaneTable(); err != nil {
		t.Fatal(err)
	}
	cmd := benchText(t, "bash-4k.txt")
	ev := Event{Type: EventToolCall, Content: cmd, Fields: map[string]string{"tool_name": "Bash", "tool_args": cmd}}
	var load, cold []time.Duration
	for i := 0; i < 50; i++ {
		start := time.Now()
		s, err := NewSync(ids)
		if err != nil {
			t.Fatal(err)
		}
		load = append(load, time.Since(start))
		// What a fresh hook process pays in all: load, prepare the lazy
		// patterns, and the first evaluation (reported, not bounded here).
		s.Evaluate(ev)
		cold = append(cold, time.Since(start))
	}
	if p95, _ := latencyLine("sync_load_20", load); p95 > 10 {
		t.Errorf("sync load p95 %.3f ms > 10", p95)
	}
	latencyLine("sync_cold_20", cold)
}

func TestLatency_ScannerToolResponse20K(t *testing.T) {
	latencyEnabled(t)
	InitBacktracking()
	e := New(testCorpus(t), Options{Workers: 4})
	text := benchText(t, "tool-response-20k.txt")
	blocks := []Block{{Field: "tool_response", Text: text}}
	e.ScanCheckpoint(bg, CheckpointToolResult, "WebFetch", blocks, nil) // warm
	var d []time.Duration
	for i := 0; i < 50; i++ {
		start := time.Now()
		e.ScanCheckpoint(bg, CheckpointToolResult, "WebFetch", blocks, nil)
		d = append(d, time.Since(start))
	}
	if _, mean := latencyLine("scanner_tool_response_20k", d); mean > 300 {
		t.Errorf("scanner 20 KiB tool response mean %.1f ms > 300", mean)
	}
}
