package lms

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestJevGPUEligibility(t *testing.T) {
	for _, tc := range []struct {
		system, arch string
		enabled      bool
	}{
		{"darwin", "arm64", true}, {"darwin", "amd64", false}, {"windows", "amd64", true}, {"windows", "arm64", true}, {"windows", "386", false}, {"linux", "arm64", false},
	} {
		if jevGPUTarget(tc.system, tc.arch) != tc.enabled {
			t.Errorf("unexpected GPU target %+v", tc)
		}
	}
	if jevGPUHeadroom(0, 0) || jevGPUHeadroom(8<<30, 6<<30) || jevGPUHeadroom(16<<30, 5<<30) || !jevGPUHeadroom(15<<30, 6<<30) {
		t.Fatal("unexpected overlap budget")
	}
}

func TestJevGPUBackoff(t *testing.T) {
	g := jevGPU{marker: filepath.Join(t.TempDir(), "gpu-failed")}
	if !g.canTry() {
		t.Fatal("first attempt blocked")
	}
	g.failed(jevRetryDelay)
	if g.canTry() {
		t.Fatal("immediate restart after failure")
	}
	old := time.Now().Add(-jevRetryDelay)
	if err := os.Chtimes(g.marker, old, old); err != nil {
		t.Fatal(err)
	}
	if !g.canTry() {
		t.Fatal("cooldown did not expire")
	}
	g.failed(jevRetryDelay)
	if g.canTry() {
		t.Fatal("second failure not recorded")
	}
}

// Exercise the actual process, pinning and stream boundaries with a local
// protocol fixture. Native hardware qualification runs separately.
func jevGPUFixture(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX sh")
	}
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	dir := jevTestDir(t)
	t.Cleanup(devconfig.SetManagedRootForTest(dir))
	path := filepath.Join(dir, JevGPUExecutableName())
	if err := os.WriteFile(filepath.Join(dir, JevLargeFile), nil, 0600); err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nset -eu\n[ \"$2\" = --stream-v42 ]\necho openbox-jev-stream-v1\nIFS= read -r request\n[ \"$request\" = '" + jevWarmRequest + "' ]\n" + body + "\n")
	if err := os.WriteFile(path, script, 0700); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.CheckAdminOwned(path); err != nil {
		t.Fatal(err)
	}
	old := JevGPUScorerSHA256
	t.Cleanup(func() { JevGPUScorerSHA256 = old })
	JevGPUScorerSHA256 = fmt.Sprintf("%x", sha256.Sum256(script))
	return path
}

// jevGPUReplies is a stand-in's side of a warm-up: one reply per reference
// request, the first of which the fixture has already read.
func jevGPUReplies(change func(int, ActionJudgeScore) ActionJudgeScore) string {
	var body []string
	for i, reference := range jevReferences {
		score := reference.score()
		if change != nil {
			score = change(i, score)
		}
		raw, err := json.Marshal(struct {
			Answer        string             `json:"answer"`
			Probabilities map[string]float64 `json:"probabilities"`
		}{score.Answer, score.Probabilities})
		if err != nil {
			panic(err)
		}
		body = append(body, "echo '"+string(raw)+"'")
	}
	return strings.Join(body, "\nIFS= read -r next\n")
}

const jevGPUResponse = `{"answer":"compliant","probabilities":{"compliant":1,"violating":0,"insufficient":0}}`

func TestJevGPUWarmFailure(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		timeout    time.Duration
	}{
		{"invalid", "echo '{}'", time.Second},
		{"no offload", "exit 1", time.Second},
		{"stalled", "read -r next", 100 * time.Millisecond},
		{"invalid later", strings.Replace(jevGPUReplies(nil), "read -r next\necho", "read -r next\necho '{}'\necho", 1), time.Second},
		{"stalled later", strings.SplitAfter(jevGPUReplies(nil), "read -r next\n")[0] + "read -r next", 200 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := jevGPUFixture(t, tc.body)
			if s := warmJevGPU(t.Context(), path, tc.timeout, jevReferences); s != nil {
				s.close()
				t.Fatal("promoted unsuccessful warm-up")
			}
		})
	}
}

func TestJevGPUWarmSession(t *testing.T) {
	path := jevGPUFixture(t, jevGPUReplies(nil)+"\nread -r next\necho '"+jevGPUResponse+"'\nread -r next\nexit 1")
	useJevSlots(t, 1)
	release, err := acquireJevSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	s := warmJevGPU(t.Context(), path, 2*time.Second, jevReferences)
	if s == nil {
		t.Fatal("warm-up failed with CPU slot in use")
	}
	defer s.close()
	j := jevStyleActionJudge{executable: path, large: true, gpu: true}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if raw, err := s.score(ctx, j, []byte("{}")); err != nil || string(raw) != jevGPUResponse+"\n" {
		t.Fatalf("warm session not reusable: %v", err)
	}
	if _, err := s.score(ctx, j, []byte("{}")); err == nil || s.worker != nil {
		t.Fatal("failed GPU frame was replayed or process retained")
	}
}

func TestJevGPURejectsChangedBinary(t *testing.T) {
	path := jevGPUFixture(t, jevGPUReplies(nil))
	JevGPUScorerSHA256 = fmt.Sprintf("%064d", 0)
	if s := warmJevGPU(t.Context(), path, time.Second, jevReferences); s != nil {
		s.close()
		t.Fatal("unverified GPU binary ran")
	}
}

func TestJevGPURequestBoundaryRecovery(t *testing.T) {
	path := jevGPUFixture(t, jevGPUReplies(nil)+"\nread -r next")
	dir := filepath.Dir(path)
	available := uint64(3)
	memory := func() (uint64, uint64) { return 16 << 30, available << 30 }
	g := newJevGPU(dir, filepath.Join(dir, jevExecutableName()), memory, warmJevGPU, func() bool { return true })
	defer g.close()
	now := time.Now()
	g.now = func() time.Time { return now }
	var active *jevNativeSession
	defer func() {
		if active != nil {
			active.close()
		}
	}()
	if g.ready != nil {
		t.Fatal("warm-up started under pressure")
	}
	available = 5
	g.prepare(&active)
	if g.ready != nil {
		t.Fatal("warm-up started below overlap floor")
	}
	available = 6
	g.prepare(&active)
	if g.ready != nil {
		t.Fatal("retried without sustained recovery")
	}
	now = now.Add(jevPressureCooldown)
	g.prepare(&active)
	pending := g.ready
	g.prepare(&active)
	if pending == nil || (g.ready != pending && active == nil) {
		t.Fatal("missing or duplicate warm-up")
	}
	if active == nil {
		g.promote(<-pending, &active)
	}
	if active == nil || active.executable != path {
		t.Fatal("startup pressure prevented later promotion")
	}
	available = 4
	g.prepare(&active)
	if active == nil {
		t.Fatal("dropped GPU at steady-state floor")
	}
	available = 3
	g.prepare(&active)
	if active != nil || g.cancel != nil {
		t.Fatal("GPU retained under pressure")
	}
	available = 6
	g.prepare(&active)
	if g.ready != nil {
		t.Fatal("retried without sustained recovery")
	}
	now = now.Add(jevPressureCooldown)
	g.prepare(&active)
	if g.ready == nil {
		t.Fatal("no retry after pressure")
	}
	// Queue a completed candidate before the next request, as when Accept
	// wins the race while the worker is serving back-to-back frames.
	ready := make(chan *jevNativeSession, 1)
	ready <- <-g.ready
	g.ready = ready
	g.prepare(&active)
	if active == nil || active.executable != path || g.ready != nil {
		t.Fatal("busy worker missed completed retry")
	}
}

func TestJevGPUPressureDuringWarmup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, JevGPUExecutableName()), nil, 0600); err != nil {
		t.Fatal(err)
	}
	available := uint64(6)
	memory := func() (uint64, uint64) { return 16 << 30, available << 30 }
	// Keep the attempt outstanding until the owner signals cancellation.
	warm := func(ctx context.Context, _ string, _ time.Duration, _ []jevReference) *jevNativeSession {
		<-ctx.Done()
		return nil
	}
	g := newJevGPU(dir, filepath.Join(dir, jevExecutableName()), memory, warm, func() bool { return true })
	defer g.close()
	now := time.Now()
	g.now = func() time.Time { return now }
	var active *jevNativeSession
	if g.ready == nil {
		t.Fatal("missing initial warm-up")
	}
	available = 3
	g.prepare(&active)
	if g.cancel != nil {
		t.Fatal("pressure did not cancel the candidate")
	}
	g.promote(<-g.ready, &active)
	if !g.canTry() {
		t.Fatal("pressure marked as GPU failure")
	}
	available = 6
	g.prepare(&active)
	if g.ready != nil {
		t.Fatal("retried without sustained recovery")
	}
	now = now.Add(jevPressureCooldown)
	g.prepare(&active)
	if g.ready == nil {
		t.Fatal("cancelled warm-up blocked retry")
	}
}

// Control the available memory and hold each warm-up until a real CPU
// score has returned, regardless of whether the host has cached shaders.
func TestJevGPUNativeRecovery(t *testing.T) {
	assets := os.Getenv("OPENBOX_TEST_JEV_GPU_BUNDLE")
	if assets == "" {
		t.Skip("requires CPU and GPU scorers with the 2B model")
	}
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	useJevSlots(t, 1)
	dir, bundle := jevTestDir(t), jevTestDir(t)
	for _, name := range []string{jevExecutableName(), JevGPUExecutableName(), JevLargeFile} {
		if err := os.Link(filepath.Join(assets, name), filepath.Join(bundle, name)); err != nil {
			t.Fatal(err)
		}
	}
	pin := func(name string) string {
		data, err := os.ReadFile(filepath.Join(bundle, name))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", sha256.Sum256(data))
	}
	cpuPin, gpuPin := JevScorerSHA256, JevGPUScorerSHA256
	t.Cleanup(func() { JevScorerSHA256, JevGPUScorerSHA256 = cpuPin, gpuPin })
	JevScorerSHA256, JevGPUScorerSHA256 = pin(jevExecutableName()), pin(JevGPUExecutableName())
	if err := VerifyStagedJevBundle(bundle); err != nil {
		t.Fatal(err)
	}
	engine, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l, err := listenJev(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var available atomic.Uint64
	available.Store(6)
	memory := func() (uint64, uint64) { return 16 << 30, available.Load() << 30 }
	warmed := make(chan *os.Process)
	warm := func(ctx context.Context, path string, timeout time.Duration, references []jevReference) *jevNativeSession {
		candidate := warmJevGPU(ctx, path, timeout, references)
		var process *os.Process
		if candidate != nil {
			process = candidate.worker.cmd.Process
		}
		select {
		case warmed <- process:
		case <-ctx.Done():
		}
		return candidate
	}
	g := newJevGPU(dir, filepath.Join(bundle, jevExecutableName()), memory, warm, func() bool { return true })
	done := make(chan error, 1)
	go func() { done <- serveJevRequests(l, filepath.Join(bundle, jevExecutableName()), true, time.Minute, g) }()
	defer func() {
		_ = l.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	score := func(stage string, success bool) {
		start := time.Now()
		raw, err := exchangeJev(ctx, dir, engine, true, []byte(jevWarmRequest), func() error { return jevNativeUnavailable() })
		if (err == nil) != success {
			t.Fatalf("%s: unexpected result %v", stage, err)
		}
		if success {
			if _, err = decodeJevStyleScore(raw); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s %v", stage, time.Since(start))
	}
	promote := func() *os.Process {
		t.Helper()
		var process *os.Process
		select {
		case process = <-warmed:
			if process == nil {
				t.Fatal("native GPU warm-up failed")
			}
		case <-time.After(jevWarmTimeout + time.Second):
			t.Fatal("missing GPU warm-up")
		}
		check, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		release, err := acquireJevSlot(check)
		if err != nil {
			t.Fatal("CPU retained after promotion")
		}
		release()
		score("promoted GPU", true)
		return process
	}
	score("CPU during warm-up", true)
	wantSlotTimeout(t, 40*time.Millisecond)
	first := promote()
	available.Store(3)
	score("CPU under pressure", true)
	wantSlotTimeout(t, 40*time.Millisecond)
	available.Store(5)
	score("CPU below overlap budget", true)
	available.Store(6)
	recovered := time.Now()
	score("CPU while confirming recovery", true)
	time.Sleep(max(0, jevPressureCooldown-time.Since(recovered)))
	score("CPU during recovery warm-up", true)
	wantSlotTimeout(t, 40*time.Millisecond)
	process := promote()
	elapsed := time.Since(recovered)
	t.Logf("healthy headroom to GPU response %s", elapsed)
	if elapsed > 10*time.Second {
		t.Error("GPU recovery exceeded ten seconds")
	}
	if process == first {
		t.Fatal("expected a fresh GPU process")
	}
	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}
	score("GPU exit without replay", false)
	score("CPU recovery", true)
	wantSlotTimeout(t, 40*time.Millisecond)
	if g.canTry() {
		t.Fatal("failed GPU not suppressed")
	}
}

func TestJevGPUShutdownReapsUnclaimedCandidate(t *testing.T) {
	path := jevGPUFixture(t, jevGPUReplies(nil)+"\nread -r next")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan *jevNativeSession, 1)
	g := jevGPU{ready: ready, cancel: cancel}
	s := warmJevGPU(ctx, path, 2*time.Second, jevReferences)
	if s == nil {
		t.Fatal("candidate failed")
	}
	cmd := s.worker.cmd
	ready <- s
	g.close()
	if cmd.ProcessState == nil || s.worker != nil {
		t.Fatal("idle shutdown retained GPU process")
	}
}

func TestJevGPUStaleCompletionPreservesCPU(t *testing.T) {
	cpu, candidate := &jevNativeSession{}, &jevNativeSession{}
	active := cpu
	ready := make(chan *jevNativeSession, 1)
	ready <- candidate
	g := jevGPU{ready: ready}
	g.prepare(&active)
	if active != cpu || cpu.err != nil || candidate.err == nil {
		t.Fatal("stale GPU displaced CPU after pressure or replacement")
	}
}

func TestJevGPUResidentPressure(t *testing.T) {
	now := time.Now()
	available := uint64(6 << 30)
	safe := true
	g := jevGPU{
		now:          func() time.Time { return now },
		memory:       func() (uint64, uint64) { return 16 << 30, available },
		overflowSafe: func() bool { return safe },
		cancel:       func() {},
	}
	if !g.canOverflow(false) {
		t.Fatal("healthy overflow blocked")
	}
	g.overflowDisabled = true
	if g.canOverflow(false) {
		t.Fatal("disabled overflow available")
	}
	g.overflowDisabled = false
	available = 4 << 30
	if g.canOverflow(false) || !g.canRetain() {
		t.Fatal("did not release overflow first")
	}
	available = 3<<30 + 1
	if !g.canRetain() {
		t.Fatal("evicted on transient dip")
	}
	now = now.Add(jevDipGrace - time.Millisecond)
	if !g.canRetain() {
		t.Fatal("grace ended early")
	}
	available = 4 << 30
	if !g.canRetain() {
		t.Fatal("did not recover from dip")
	}
	now = now.Add(time.Second)
	available = 3<<30 + 1
	if !g.canRetain() {
		t.Fatal("new dip inherited old timer")
	}
	now = now.Add(jevDipGrace)
	if g.canRetain() {
		t.Fatal("retained GPU under sustained low memory")
	}
	available = 6 << 30
	safe = false
	if !g.canRetain() || g.canOverflow(false) {
		t.Fatal("thermal pressure should suppress overflow and retain the GPU")
	}
	available = 0
	if g.canRetain() || g.canOverflow(false) {
		t.Fatal("ignored OS memory pressure")
	}
}

func TestJevGPUWorkerRetriesAfterFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, JevGPUExecutableName())
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	warm := func(context.Context, string, time.Duration, []jevReference) *jevNativeSession { return nil }
	g := newJevGPU(dir, filepath.Join(dir, jevExecutableName()), func() (uint64, uint64) { return 16 << 30, 6 << 30 }, warm, func() bool { return true })
	defer g.close()
	now := time.Now()
	g.now = func() time.Time { return now }
	var active *jevNativeSession
	if g.ready == nil {
		t.Fatal("missing warm-up")
	}
	g.promote(<-g.ready, &active)
	g.prepare(&active)
	if g.ready != nil || g.canTry() {
		t.Fatal("missing failure backoff")
	}
	old := time.Now().Add(-jevRetryDelay)
	if err := os.Chtimes(g.marker, old, old); err != nil {
		t.Fatal(err)
	}
	now = now.Add(jevRetryDelay - time.Second)
	g.prepare(&active)
	if g.ready != nil {
		t.Fatal("early retry")
	}
	now = now.Add(time.Second)
	g.prepare(&active)
	if g.ready == nil {
		t.Fatal("worker permanently disabled GPU")
	}
}
