package lms

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
	g.failed()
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
	g.failed()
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

const jevGPUResponse = `{"answer":"compliant","probabilities":{"compliant":1,"violating":0,"insufficient":0}}`

func TestJevGPUWarmFailure(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		timeout    time.Duration
	}{
		{"invalid", "echo '{}'", time.Second},
		{"no offload", "exit 1", time.Second},
		{"stalled", "read -r next", 100 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := jevGPUFixture(t, tc.body)
			if s := warmJevGPU(t.Context(), path, tc.timeout); s != nil {
				s.close()
				t.Fatal("promoted unsuccessful warm-up")
			}
		})
	}
}

func TestJevGPUWarmSession(t *testing.T) {
	path := jevGPUFixture(t, "echo '"+jevGPUResponse+"'\nread -r next\necho '"+jevGPUResponse+"'\nread -r next\nexit 1")
	useJevSlots(t, 1)
	release, err := acquireJevSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	s := warmJevGPU(t.Context(), path, 2*time.Second)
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
	path := jevGPUFixture(t, "echo '"+jevGPUResponse+"'")
	JevGPUScorerSHA256 = fmt.Sprintf("%064d", 0)
	if s := warmJevGPU(t.Context(), path, time.Second); s != nil {
		s.close()
		t.Fatal("unverified GPU binary ran")
	}
}

// Hold the completion until a real CPU score has returned, regardless of
// whether the host has cached shaders. Only the handover timing is controlled.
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
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan *jevNativeSession)
	g := &jevGPU{ready: ready, cancel: cancel, healthy: func() bool { return ctx.Err() == nil }, marker: filepath.Join(dir, "gpu-failed")}
	done := make(chan error, 1)
	go func() { done <- serveJevRequests(l, filepath.Join(bundle, jevExecutableName()), true, time.Minute, g) }()
	defer func() {
		close(ready)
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
	warmed := make(chan *jevNativeSession, 1)
	go func() { warmed <- warmJevGPU(ctx, filepath.Join(bundle, JevGPUExecutableName()), jevWarmTimeout) }()
	defer func() {
		cancel()
		if s := <-warmed; s != nil {
			s.close()
		}
	}()
	score("CPU during warm-up", true)
	wantSlotTimeout(t, 40*time.Millisecond)
	candidate := <-warmed
	close(warmed)
	if candidate == nil {
		t.Fatal("native GPU warm-up failed")
	}
	process := candidate.worker.cmd.Process
	select {
	case ready <- candidate:
	case <-time.After(time.Second):
		candidate.close()
		t.Fatal("candidate not accepted")
	}
	score("promoted GPU", true)
	check, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	release, err := acquireJevSlot(check)
	if err != nil {
		t.Fatal("CPU retained after promotion")
	}
	release()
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
	path := jevGPUFixture(t, "echo '"+jevGPUResponse+"'\nread -r next")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan *jevNativeSession, 1)
	g := jevGPU{ready: ready, cancel: cancel}
	s := warmJevGPU(ctx, path, 2*time.Second)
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
	dir := jevTestDir(t)
	l, err := listenJev(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cpu, candidate := &jevNativeSession{}, &jevNativeSession{}
	active := cpu
	ready := make(chan *jevNativeSession)
	g := jevGPU{ready: ready, healthy: func() bool { return false }}
	done := make(chan error, 1)
	go func() {
		conn, err := g.accept(l, &active)
		if conn != nil {
			_ = conn.Close()
		}
		done <- err
	}()
	select {
	case ready <- candidate:
	case <-time.After(time.Second):
		t.Fatal("worker did not consume completion")
	}
	_ = l.Close()
	if err := <-done; err == nil {
		t.Fatal("expected listener closure")
	}
	if active != cpu || cpu.err != nil || candidate.err == nil {
		t.Fatal("stale GPU displaced CPU after pressure or replacement")
	}
}
