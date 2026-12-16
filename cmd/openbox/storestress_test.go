package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// p99 is the 99th percentile of ds.
func p99(ds []time.Duration) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	i := (len(s)*99+99)/100 - 1
	return s[min(max(i, 0), len(s)-1)]
}

// storeBusy reports whether err is SQLite refusing for a lock held elsewhere.
func storeBusy(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "SQLITE_BUSY") || strings.Contains(err.Error(), "database is locked"))
}

// Hooks never open the store: they append the journals the ingester reads.
// With 50 concurrent hook-like appenders (the real append paths: the
// enforcement segment, the findings file, the trace writer), the continuous
// ingester and a read verb all running, no caller sees SQLITE_BUSY, every
// appended record reaches the store, and the appenders' p99 is reported with
// and without the ingester. The ingester and the reader start together on a
// store that does not exist yet, as a daemon and a read verb can on a new
// machine. The BUSY check is strict in every mode. OPENBOX_STRESS=1 runs
// longer and holds the p99 to within 5% of the baseline; the short run only
// reports it, because a shared or loaded machine's CPU contention (a full
// -race run above all) is noise at that scale.
func TestStoreStressHooksIngesterAndReader(t *testing.T) {
	home := todayHome(t)
	traceDir := filepath.Join(t.TempDir(), "trace")
	t.Setenv(trace.EnvDir, traceDir)
	long := os.Getenv("OPENBOX_STRESS") == "1"
	// Each appender stands for one hook process after another: an agent's
	// tool calls are milliseconds apart at their busiest, never a tight loop.
	const appenders, pace = 50, 10 * time.Millisecond
	phase, rounds := 600*time.Millisecond, 2
	if long {
		phase, rounds = 5*time.Second, 4
	}
	enfPath := hookflow.DefaultEnforcementPath()
	safetyDir := store.Dir(home)
	writers := make([]*trace.Writer, appenders)
	for i := range writers {
		writers[i] = &trace.Writer{Dir: traceDir, Proc: "hook"}
	}
	var seq atomic.Int64
	appendOnce := func(g int) time.Duration {
		n := seq.Add(1)
		ref := fmt.Sprintf("stress-%02d", g)
		start := time.Now()
		line := fmt.Sprintf(`{"ts":%q,"verdict":"BLOCK","session_id":%q,"policy_id":"p%d"}`, start.UTC().Format(time.RFC3339Nano), ref, n)
		if err := hookflow.AppendSegment(enfPath, []byte(line)); err != nil {
			t.Errorf("enforcement append: %v", err)
		}
		sum := sha256.Sum256([]byte(fmt.Sprintf("stress-%d", n)))
		fp := hex.EncodeToString(sum[:])
		const rule = "dangerous_commands/stress"
		rec := store.Record{V: store.RecordVersion, TS: start.UTC(), SessionRef: ref, Provider: "claude-code", RequestID: fp[:16],
			Safety: map[string]any{"finding_id": store.FindingID(ref, "hook", rule, fp, fp[:16]), "rule_id": rule,
				"corpus_version": "builtin-1", "category": "excessive-autonomy", "severity": "high", "checkpoint": "tool_call",
				"mode": "enforce", "outcome": "blocked", "truncated": false, "source": "hook", "fingerprint": fp, "key_id": "630dcd2966c43366"},
			DedupeKey: store.DedupeKey(ref, rule, fp)}
		if err := store.AppendAll(safetyDir, ref, []store.Record{rec}); err != nil {
			t.Errorf("findings append: %v", err)
		}
		writers[g].Emit(trace.Record{Provider: "claude-code", SessionID: ref, Stage: trace.StageHookIn, Outcome: "ok"})
		return time.Since(start)
	}
	runAppenders := func() []time.Duration {
		var mu sync.Mutex
		var all []time.Duration
		var wg sync.WaitGroup
		deadline := time.Now().Add(phase)
		for g := range appenders {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var local []time.Duration
				for time.Now().Before(deadline) {
					local = append(local, appendOnce(g))
					time.Sleep(pace)
				}
				mu.Lock()
				all = append(all, local...)
				mu.Unlock()
			}()
		}
		wg.Wait()
		return all
	}

	var base, loaded []time.Duration
	var ingests, reads atomic.Int64
	// busy names each caller SQLite refused, with its error, the loaded
	// phase and how far into it.
	var busyMu sync.Mutex
	var busyCallers []string
	var loadedPhase int
	var phaseStart time.Time
	busy := func(caller string, err error) {
		busyMu.Lock()
		defer busyMu.Unlock()
		busyCallers = append(busyCallers, fmt.Sprintf("%s (loaded phase %d, +%v): %v", caller, loadedPhase, time.Since(phaseStart).Round(time.Millisecond), err))
	}
	// The ingester paces itself as the daemon does, though far tighter than
	// its 2 s tick, so every phase holds many passes.
	const ingestEvery = 50 * time.Millisecond
	withStoreLoad := func() []time.Duration {
		busyMu.Lock()
		loadedPhase++
		phaseStart = time.Now()
		busyMu.Unlock()
		stop := make(chan struct{})
		var bg sync.WaitGroup
		var ready sync.WaitGroup
		bg.Add(2)
		ready.Add(2)
		go func() { // the daemon's continuous ingest
			defer bg.Done()
			var started sync.Once
			defer started.Do(ready.Done)
			db, err := readindex.Open(home)
			if err != nil {
				t.Errorf("ingester open: %v", err)
				return
			}
			defer db.Close()
			src := indexSources(home)
			src.Heartbeat = true
			for {
				select {
				case <-stop:
					return
				default:
				}
				// Hooks append to today's files throughout: a pass commits
				// what each held when opened and fails on nothing else. A
				// trace file left over the pass's budget is continued by the
				// next pass.
				started.Do(ready.Done)
				_, err := db.Ingest(src, time.Now())
				switch {
				case storeBusy(err):
					busy("ingest", err)
				case err != nil && !readindex.OnlyTraceIncomplete(err):
					t.Errorf("ingest under load: %v", err)
				}
				ingests.Add(1)
				time.Sleep(ingestEvery)
			}
		}()
		go func() { // a read verb that does not ingest
			defer bg.Done()
			var started sync.Once
			defer started.Do(ready.Done)
			for {
				select {
				case <-stop:
					return
				default:
				}
				db, _, err := openIndex(home, time.Now(), readindex.NoIngest)
				if storeBusy(err) {
					busy("reader open", err)
					continue
				}
				if err != nil {
					t.Errorf("reader open: %v", err)
					return
				}
				started.Do(ready.Done)
				_, err1 := db.FindingsSince(time.Time{})
				err2 := db.EachTrace(readindex.TraceScan{Newest: true, Headers: true}, func([]byte) bool { return true })
				_, err3 := db.NewestEnforcementLines(10)
				db.Close()
				for i, err := range []error{err1, err2, err3} {
					if storeBusy(err) {
						busy([]string{"reader findings", "reader trace", "reader enforcements"}[i], err)
					} else if err != nil {
						t.Errorf("read: %v", err)
					}
				}
				reads.Add(1)
				time.Sleep(ingestEvery)
			}
		}()
		// Opening a fresh store can outlast the short measurement window on
		// a loaded runner. Begin only when both background operations can run.
		ready.Wait()
		ds := runAppenders()
		close(stop)
		bg.Wait()
		return ds
	}
	runAppenders() // warm up: the first appends create every file
	base, loaded = nil, nil
	for r := range rounds {
		// Alternate which phase goes first, so drift favours neither.
		if r%2 == 0 {
			base = append(base, runAppenders()...)
			loaded = append(loaded, withStoreLoad()...)
		} else {
			loaded = append(loaded, withStoreLoad()...)
			base = append(base, runAppenders()...)
		}
	}

	pBase, pLoaded := p99(base), p99(loaded)
	t.Logf("appenders=%d phase=%v rounds=%d: %d appends without the ingester, p99 %v; %d with it, p99 %v (%+.1f%%); %d ingests, %d reads",
		appenders, phase, rounds, len(base), pBase, len(loaded), pLoaded, 100*(float64(pLoaded)/float64(pBase)-1), ingests.Load(), reads.Load())
	if len(busyCallers) > 0 {
		t.Fatalf("SQLITE_BUSY reached a caller %d time(s):\n%s", len(busyCallers), strings.Join(busyCallers, "\n"))
	}
	if ingests.Load() == 0 || reads.Load() == 0 {
		t.Fatalf("the ingester (%d) or the reader (%d) never ran", ingests.Load(), reads.Load())
	}
	want := int(seq.Load())
	db := testStore(t, home, time.Now())
	rows, err := db.FindingsSince(time.Time{})
	if err != nil || len(rows) != want {
		t.Fatalf("stored findings = %d, %v; want every one appended (%d)", len(rows), err, want)
	}
	if lines, err := db.EnforcementLinesSince(time.Time{}); err != nil || len(lines) != want {
		t.Fatalf("stored enforcement records = %d, %v; want %d", len(lines), err, want)
	}
	if long && float64(pLoaded) > float64(pBase)*1.05 {
		t.Errorf("appender p99 rose from %v to %v with the ingester running, past the 5%% target", pBase, pLoaded)
	}
}
