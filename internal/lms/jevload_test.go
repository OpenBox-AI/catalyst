package lms

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// OPENBOX_TEST_JEV_LOAD=30m with OPENBOX_TEST_JEV_GPU_BUNDLE and -timeout 40m.
// Shorter runs exercise the same path but do not establish performance.
func TestJevGPUNativeLoad(t *testing.T) {
	value := os.Getenv("OPENBOX_TEST_JEV_LOAD")
	if value == "" {
		t.Skip("requires opt-in native load test")
	}
	duration, err := time.ParseDuration(value)
	bundle := os.Getenv("OPENBOX_TEST_JEV_GPU_BUNDLE")
	if err != nil || duration < time.Second || !filepath.IsAbs(bundle) {
		t.Fatal("set the total load duration and an absolute paired scorer bundle path")
	}
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	useJevSlots(t, 1)
	oldCPU, oldGPU := JevScorerSHA256, JevGPUScorerSHA256
	t.Cleanup(func() { JevScorerSHA256, JevGPUScorerSHA256 = oldCPU, oldGPU })
	for name, pin := range map[string]*string{jevExecutableName(): &JevScorerSHA256, JevGPUExecutableName(): &JevGPUScorerSHA256} {
		data, err := os.ReadFile(filepath.Join(bundle, name))
		if err != nil {
			t.Fatal(err)
		}
		*pin = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	if err := VerifyStagedJevBundle(bundle); err != nil {
		t.Fatal(err)
	}
	payloads := jevLoadPayloads(t)
	cpu := filepath.Join(bundle, jevExecutableName())
	base := runJevLoad(t, cpu, duration/2, payloads, true)
	adaptive := runJevLoad(t, cpu, duration/2, payloads, false)
	changed := 0
	for i, decision := range base.decisions {
		if got, ok := adaptive.decisions[i]; ok && got.policy != decision.policy {
			t.Logf("case=%d serialized=%+v adaptive=%+v", i, decision, got)
			changed++
		}
	}
	before, after := jevLoadP95(base.burst.latency), jevLoadP95(adaptive.burst.latency)
	t.Logf("concurrent p95 reduction=%.2f%% changed decisions=%d", 100*(1-float64(after)/float64(before)), changed)
	if changed != 0 || adaptive.unstable != 0 || base.unstable != 0 {
		t.Error("policy outcomes changed across identical inputs")
	}
	if duration < 30*time.Minute {
		t.Log("smoke only, duration below qualification minimum")
		return
	}
	if len(base.decisions) != len(payloads) || len(adaptive.decisions) != len(payloads) ||
		adaptive.normal.share() < 95 || adaptive.burst.share() < 80 || adaptive.burst.overflow == 0 ||
		after*5 > before*4 || adaptive.pressure > base.pressure {
		t.Error("native load qualification targets missed")
	}
}

type jevLoadDecision struct {
	policy, backend, answer string
	confidence              float64
}

type jevLoadSample struct {
	index                            int
	traffic                          *jevLoadTraffic
	start                            time.Time
	lock, wait, service, elapsed     time.Duration
	backend                          string
	low, unsafe, deadline, lockedOut bool
}

type jevLoadTiming struct {
	wait, service []time.Duration
	deadlines     int
}

type jevLoadTraffic struct {
	timing map[string]*jevLoadTiming

	latency, gpuTime, overflowTime []time.Duration
	cpu, overflow, failed          int
}

func (s *jevLoadTraffic) share() float64 {
	return 100 * float64(len(s.gpuTime)) / float64(len(s.latency))
}

func jevLoadP95(d []time.Duration) time.Duration {
	if len(d) == 0 {
		return 0
	}
	slices.Sort(d)
	return d[(95*len(d)-1)/100]
}

type jevLoadWindow struct {
	normal, burst                           jevLoadTraffic
	decisions                               map[int]jevLoadDecision
	unstable, deadlines, failures, pressure int
}

func runJevLoad(t *testing.T, cpu string, duration time.Duration, payloads [][]byte, serial bool) *jevLoadWindow {
	t.Helper()
	engine, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := jevTestDir(t)
	listener, err := listenJev(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	result := &jevLoadWindow{decisions: make(map[int]jevLoadDecision)}
	var mu sync.Mutex
	// The worker receives the exact client deadline in the wire header. Use it
	// to join late results without adding identifiers to prompts or the protocol.
	samples := make(map[int64]*jevLoadSample)
	gpu := startJevGPU(dir, cpu, true)
	gpu.overflowDisabled = serial
	warm := make(chan struct{}, 1)
	low, unsafe := false, false
	minimum := ^uint64(0)
	thermal, secondary := 0, 0
	var primary *jevLane
	gpu.observe = func(r jevResult) {
		observed := time.Now()
		deadline, _ := r.req.ctx.Deadline()
		backend, elapsed, err := r.backend, r.elapsed, r.err
		mu.Lock()
		defer mu.Unlock()
		sample := samples[deadline.UnixNano()]
		if sample == nil {
			t.Error("unmatched worker result")
			return
		}
		current := sample.traffic
		if current == nil {
			if backend == "gpu" && err == nil {
				primary = r.lane
				select {
				case warm <- struct{}{}:
				default:
				}
			}
			return
		}
		sample.backend = backend + "/warm"
		if backend == "gpu" && r.lane != primary {
			sample.backend = "gpu/secondary"
			secondary++
		}
		if r.cold {
			sample.backend = backend + "/cold"
		}
		sample.service = elapsed
		// Includes client lock, IPC, scheduler queue and result delivery to the event loop.
		sample.wait = max(0, observed.Sub(sample.start)-elapsed)
		total, available := jevGPUMemory()
		minimum = min(minimum, available)
		if below := !jevHasHeadroom(total, available); below != low {
			low = below
			if low {
				result.pressure++
			}
		}
		if hot := !jevOverflowSafe(); hot != unsafe {
			unsafe = hot
			if hot {
				thermal++
			}
		}
		sample.low, sample.unsafe = sample.low || low, sample.unsafe || unsafe
		if err != nil {
			current.failed++
		}
		switch backend {
		case "gpu":
			current.gpuTime = append(current.gpuTime, elapsed)
		case "overflow":
			current.overflow++
			current.overflowTime = append(current.overflowTime, elapsed)
		case "cpu":
			current.cpu++
		}
	}
	done := make(chan error, 1)
	go func() { done <- serveJevRequests(listener, cpu, true, time.Minute, gpu) }()
	stop := sync.OnceFunc(func() {
		_ = listener.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	defer stop()
	request := func(payload []byte, sample *jevLoadSample) (ActionJudgeScore, error) {
		mu.Lock()
		// Coarse clocks can return the same timestamp to concurrent clients.
		sample.start = time.Now()
		deadline := sample.start.Add(DefaultDeadline)
		for samples[deadline.UnixNano()] != nil {
			sample.start = time.Now()
			deadline = sample.start.Add(DefaultDeadline)
		}
		samples[deadline.UnixNano()] = sample
		mu.Unlock()
		ctx, cancel := context.WithDeadline(t.Context(), deadline)
		defer cancel()
		// Reproduce the former client lock across the entire exchange, including its polling cost.
		if serial {
			lock := flock.New(filepath.Join(dir, "request.lock"))
			ok, err := lock.TryLockContext(ctx, jevSlotPoll)
			sample.lock = time.Since(sample.start)
			if err != nil || !ok {
				sample.lockedOut = true
				return ActionJudgeScore{}, jevNativeUnavailable()
			}
			defer lock.Unlock()
		}
		raw, err := exchangeJev(ctx, dir, engine, true, payload, func() error { return jevNativeUnavailable() })
		if err != nil {
			return ActionJudgeScore{}, err
		}
		return decodeJevStyleScore(raw)
	}
	for end := time.Now().Add(jevWarmTimeout + DefaultDeadline); ; {
		if time.Now().After(end) {
			t.Fatal("no successful GPU dispatch during warm-up")
		}
		if _, err := request([]byte(jevWarmRequest), &jevLoadSample{}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-warm:
			goto ready
		case <-time.After(250 * time.Millisecond):
		}
	}
ready:
	start := time.Now()
	next := 0
	batch := func(traffic *jevLoadTraffic, clients int) {
		var group sync.WaitGroup
		for range clients {
			index := next % len(payloads)
			next++
			group.Go(func() {
				sample := &jevLoadSample{index: index, traffic: traffic}
				score, err := request(payloads[index], sample)
				elapsed := time.Since(sample.start)
				sample.elapsed = elapsed
				mu.Lock()
				defer mu.Unlock()
				traffic.latency = append(traffic.latency, elapsed)
				if err != nil {
					result.failures++
					if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || elapsed >= DefaultDeadline {
						result.deadlines++
						sample.deadline = true
						sample.low = sample.low || !jevHasHeadroom(jevGPUMemory())
						sample.unsafe = sample.unsafe || !jevOverflowSafe()
					}
					return
				}
				v := jevActionVerdict("1", score)
				decision := jevLoadDecision{v.Result + "/" + v.Verdict, sample.backend, score.Answer, score.Probabilities[score.Answer]}
				if first, ok := result.decisions[index]; ok && first.policy != decision.policy {
					t.Logf("serialized=%v case=%d first=%+v repeat=%+v", serial, index, first, decision)
					result.unstable++
				} else if !ok {
					result.decisions[index] = decision
				}
			})
		}
		group.Wait()
	}
	for time.Since(start) < duration {
		mu.Lock()
		prior := secondary
		mu.Unlock()
		batch(&result.normal, 1)
		batch(&result.burst, jevQueueLimit)
		mu.Lock()
		_, available := jevGPUMemory()
		t.Logf("serial=%t cycle=%d single=%s burst=%s secondary=%d availableMiB=%d", serial, len(result.normal.latency), result.normal.latency[len(result.normal.latency)-1], jevLoadP95(slices.Clone(result.burst.latency[len(result.burst.latency)-jevQueueLimit:])), secondary-prior, available>>20)
		mu.Unlock()
		time.Sleep(8 * time.Second)
	}
	measured := time.Since(start)
	// Reap the worker before classifying requests whose client timed out
	// just before the scorer returned.
	stop()
	logJevLoadDeadlines(t, serial, samples)
	t.Logf("serialized=%v duration=%s failures=%d deadline errors=%d unstable=%d low headroom episodes=%d platform unsafe episodes=%d min available MiB=%d", serial, measured, result.failures, result.deadlines, result.unstable, result.pressure, thermal, minimum>>20)
	for name, s := range map[string]*jevLoadTraffic{"normal": &result.normal, "burst": &result.burst} {
		t.Logf("%s n=%d p95=%s GPU=%.2f%% GPU service p95=%s CPU=%d overflow=%d overflow service p95=%s scorer errors=%d", name, len(s.latency), jevLoadP95(s.latency), s.share(), jevLoadP95(s.gpuTime), s.cpu, s.overflow, jevLoadP95(s.overflowTime), s.failed)
		for backend, timing := range s.timing {
			t.Logf("%s backend=%s n=%d estimated wait p95=%s service p95=%s deadlines=%d", name, backend, len(timing.wait), jevLoadP95(timing.wait), jevLoadP95(timing.service), timing.deadlines)
		}
		if len(s.gpuTime)+s.cpu+s.overflow != len(s.latency) || s.failed != 0 || result.failures != 0 || serial && s.overflow != 0 {
			t.Errorf("%s failed requests or unexpected dispatch counts", name)
		}
	}
	return result
}

func logJevLoadDeadlines(t *testing.T, serial bool, samples map[int64]*jevLoadSample) {
	t.Helper()
	stages := map[string]int{}
	for _, sample := range samples {
		s := sample.traffic
		if s == nil {
			continue
		}
		if s.timing == nil {
			s.timing = make(map[string]*jevLoadTiming)
		}
		key := sample.backend
		if key == "" {
			key = "undispatched"
			sample.wait = sample.elapsed
		}
		if s.timing[key] == nil {
			s.timing[key] = &jevLoadTiming{}
		}
		timing := s.timing[key]
		timing.wait = append(timing.wait, sample.wait)
		timing.service = append(timing.service, sample.service)
		if sample.deadline {
			timing.deadlines++
			stage := "service"
			switch {
			case sample.lockedOut:
				stage = "client-lock"
			case sample.backend == "":
				stage = "pre-dispatch"
			case sample.wait+sample.service < DefaultDeadline:
				stage = "reply"
			}
			stages[stage]++
			t.Logf("serialized=%v deadline case=%d stage=%s backend=%s elapsed=%s lock=%s estimated wait incl lock=%s service=%s low headroom=%v platform unsafe=%v", serial, sample.index, stage, key, sample.elapsed, sample.lock, sample.wait, sample.service, sample.low, sample.unsafe)
		}
	}
	t.Logf("serialized=%v deadline stages=%v", serial, stages)
}

func jevLoadPayloads(t *testing.T) [][]byte {
	t.Helper()
	var payloads [][]byte
	for _, c := range decisionQualityPairs() {
		for _, action := range []string{c.Allowed, c.Denied} {
			payload, err := jevScorePayload(action, AdjudicationItem{Kind: c.Kind, Criterion: c.Criterion})
			if err != nil {
				t.Fatal(err)
			}
			payloads = append(payloads, payload)
		}
	}
	return payloads
}

// Exercise a cold, CPU-only burst with the same payloads, concurrency and
// deadlines as the paired benchmark, without exhausting host memory.
func TestJevNativeFallbackBurst(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_JEV_LOAD") == "" {
		t.Skip("requires opt-in load test")
	}
	judge := nativeJevTestJudge(t)
	if !judge.large {
		t.Skip("requires v4.2")
	}
	engine, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := jevTestDir(t)
	listener, err := listenJev(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serveJevRequests(listener, judge.executable, true, time.Minute, &jevGPU{}) }()
	defer func() {
		_ = listener.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	payloads := jevLoadPayloads(t)
	elapsed := make([]time.Duration, jevQueueLimit)
	var group sync.WaitGroup
	for i := range elapsed {
		group.Go(func() {
			start := time.Now()
			raw, err := exchangeJev(t.Context(), dir, engine, true, payloads[i%len(payloads)], func() error { return jevNativeUnavailable() })
			elapsed[i] = time.Since(start)
			if err == nil {
				_, err = decodeJevStyleScore(raw)
			}
			if err != nil {
				t.Errorf("request %d after %s: %v", i, elapsed[i], err)
			}
		})
	}
	group.Wait()
	t.Logf("cold fallback n=%d p95=%s max=%s", len(elapsed), jevLoadP95(elapsed), slices.Max(elapsed))
}
