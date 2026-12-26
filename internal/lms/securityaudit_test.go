package lms

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func newAudit(home string) securityAuditJob {
	return securityAuditJob{Target: json.RawMessage(`{"decision_id":"` + rand.Text() + `"}`), Home: sha256.Sum256([]byte(home)), Content: "git status --short", Findings: json.RawMessage("[]")}
}

func TestSecurityAuditPrivateAndRestrictedToLocalWorker(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	job := newAudit(home)
	ctx := WithPrivate(t.Context(), true)
	if miss := SubmitSecurityAudit(ctx, home, job.Target, job.Content, nil); miss != "" {
		t.Fatal("private action counted as an audit attempt")
	}
	if _, err := Prepare(OpSecurityAudit, job); err == nil {
		t.Fatal("audit accepted by provider entry point")
	}
	b, _ := json.Marshal(job)
	if readSecurityAudit(b) == nil {
		t.Fatal("same-home job rejected")
	}
	t.Setenv("OPENBOX_HOME", t.TempDir())
	if readSecurityAudit(b) != nil {
		t.Fatal("worker accepted another home")
	}
}

func TestSecurityAuditYieldsToLiveWork(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := schedule(ctx, Session{}, &Operation{Name: OpSecurityAudit}, func(ctx context.Context, _ func(int) error) (Result, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("audit not started")
	}
	if _, err := schedule(ctx, Session{}, &Operation{Name: OpSecurityAudit}, func(context.Context, func(int) error) (Result, error) {
		t.Error("two audits dispatched")
		return nil, nil
	}); err == nil {
		t.Fatal("second audit accepted")
	}
	if _, err := schedule(ctx, Session{}, &Operation{Name: OpATRSecurity}, func(context.Context, func(int) error) (Result, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("preemption = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("audit blocked live work")
	}
}

func TestSecurityAuditSlotReserve(t *testing.T) {
	useJevSlots(t, 2)
	release, ok := auditSlot(false)
	if !ok {
		t.Fatal("two free slots rejected")
	}
	if _, ok := auditSlot(false); ok {
		t.Fatal("audit consumed reserve")
	}
	live, err := acquireJevSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := auditSlot(true); ok {
		t.Fatal("all slots occupied")
	}
	live()
	if free, ok := auditSlot(true); !ok {
		t.Fatal("already leased scorer lacks reserve")
	} else {
		free()
	}
	release()
}

func TestSecurityAuditNoColdStartOrIdleExtension(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(devconfig.EnvHome, "relative")
	for _, pair := range jevWorkerEnv() {
		if strings.HasPrefix(pair, devconfig.EnvHome+"=") {
			t.Fatal("relative home inherited")
		}
	}
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	env := jevWorkerEnv()
	t.Setenv(devconfig.EnvHome, "")
	for _, pair := range env {
		k, v, _ := strings.Cut(pair, "=")
		t.Setenv(k, v)
	}
	dir := jevTestDir(t)
	engine, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	job := newAudit(home)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := sendSecurityAudit(ctx, dir, engine, job); err == nil {
		t.Fatal("absent worker accepted job")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatal("attempted worker launch")
	}
	listener, err := listenJev(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	misses := make(chan string, 1)
	sink := func(got string, _ json.RawMessage, miss, _ string) {
		if got != home {
			t.Error("worker resolved the wrong audit home")
		}
		misses <- miss
	}
	go func() { done <- serveJevRequests(listener, "", true, 170*time.Millisecond, &jevGPU{}, sink) }()
	if err := sendSecurityAudit(ctx, dir, engine, job); err != nil {
		t.Fatal(err)
	}
	// A rejected connection can still count as a reader until the scheduler
	// consumes its frame. Observe the idle worker before sending that request.
	select {
	case got := <-misses:
		if got != "no_spare_stream" {
			t.Errorf("miss reason %s", got)
		}
	case <-ctx.Done():
		t.Fatal("no missed audit reported")
	}
	if err := sendSecurityAudit(ctx, dir, engine, newAudit(t.TempDir())); err == nil {
		t.Fatal("unrelated home received a receipt")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("audit extended worker lifetime")
	}
	checkAuditFiles(t, home, job.Content)
}

func checkAuditFiles(t *testing.T, home, secret string) {
	t.Helper()
	if err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), secret) {
			t.Error("action content persisted")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func isolatedAuditBundle(t *testing.T) (string, string) {
	t.Helper()
	bundle := os.Getenv("OPENBOX_TEST_JEV_AUDIT_BUNDLE")
	if bundle == "" {
		t.Skip("requires an independently pinned local Jev bundle")
	}
	if !filepath.IsAbs(bundle) {
		t.Fatal("bundle must be absolute")
	}
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	useJevSlots(t, 2)
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	oldCPU, oldGPU := JevScorerSHA256, JevGPUScorerSHA256
	t.Cleanup(func() { JevScorerSHA256, JevGPUScorerSHA256 = oldCPU, oldGPU })
	JevScorerSHA256, JevGPUScorerSHA256 = os.Getenv("OPENBOX_TEST_JEV_AUDIT_CPU"), os.Getenv("OPENBOX_TEST_JEV_AUDIT_GPU")
	if len(JevScorerSHA256) != 64 || len(JevGPUScorerSHA256) != 64 {
		t.Fatal("both scorer pins required")
	}
	if err := VerifyStagedJevBundle(bundle); err != nil {
		t.Fatal(err)
	}
	return home, bundle
}

// Exercise the spare-lane operation on an already warm CPU stream. This
// covers the real score and cancellation paths independently of the host's
// ability to activate a second stream under live traffic.
func TestSecurityAuditNativeSpare(t *testing.T) {
	home, bundle := isolatedAuditBundle(t)
	exe := filepath.Join(bundle, jevExecutableName())
	s := &jevNativeSession{ctx: t.Context(), executable: exe, large: true}
	defer s.close()
	spare := &jevLane{session: s}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	raw, err := s.score(ctx, jevStyleActionJudge{executable: exe, large: true}, []byte(jevWarmRequest))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeJevStyleScore(raw); err != nil {
		t.Fatal(err)
	}
	pid := s.worker.cmd.Process.Pid
	for _, interrupt := range []bool{false, true} {
		job := newAudit(home)
		job.done = make(chan auditResult, 1)
		a, b := net.Pipe()
		scope, stop := context.WithTimeout(ctx, 5*time.Second)
		req := &jevRequest{ctx: scope, cancel: stop, audit: &job, conn: a}
		results := make(chan jevResult, 1)
		spare.startAudit(req, exe, results)
		if interrupt {
			// Observe a real scheduling lease before preempting.
			for end := time.Now().Add(time.Second); time.Now().Before(end); {
				raw, _ := os.ReadFile(filepath.Join(home, "inference-queue", "queue.json"))
				if strings.Contains(string(raw), `"Running":true`) {
					break
				}
				time.Sleep(time.Millisecond)
			}
			time.Sleep(20 * time.Millisecond)
			req.cancel()
		}
		result := <-results
		spare.busy = false
		outcome := <-job.done
		stop()
		b.Close()
		t.Logf("preempt=%t miss=%q assessment=%q", interrupt, outcome.miss, outcome.assessment)
		if interrupt {
			if outcome.miss != "preempted" || outcome.assessment != "" {
				t.Fatalf("cancelled audit scored %+v", outcome)
			}
		} else if result.err != nil || s.worker == nil || s.worker.cmd.Process.Pid != pid || outcome.assessment == "" && outcome.miss != "inconclusive" {
			t.Fatalf("spare scorer did not finish in place %+v %v", outcome, result.err)
		}
		checkAuditFiles(t, home, job.Content)
	}
}

// Opt-in smoke, using the staged pair and the real resident scheduler on
// private IPC. The test never runs any command it submits for a score.
func TestSecurityAuditNativeLoad(t *testing.T) {
	home, bundle := isolatedAuditBundle(t)
	engine, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := jevTestDir(t)
	listener, err := listenJev(dir)
	if err != nil {
		t.Fatal(err)
	}
	cpu := filepath.Join(bundle, jevExecutableName())
	gpu := startJevGPU(dir, cpu, true)
	done := make(chan error, 1)
	outcomes := make(chan string, 10)
	sink := func(_ string, _ json.RawMessage, miss, answer string) { outcomes <- miss + answer }
	go func() { done <- serveJevRequests(listener, cpu, true, time.Minute, gpu, sink) }()
	defer func() {
		listener.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	job := newAudit(home)
	payload, err := job.payload()
	if err != nil {
		t.Fatal(err)
	}
	request := func() (time.Duration, error) {
		before := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		b, err := exchangeJev(ctx, dir, engine, true, payload, func() error { return jevNativeUnavailable() })
		if err == nil {
			_, err = decodeJevStyleScore(b)
		}
		return time.Since(before), err
	}
	type sample struct {
		latency         []time.Duration
		failed, timeout int
	}
	burst := func(s *sample) {
		var wg sync.WaitGroup
		var mu sync.Mutex
		for range 6 {
			wg.Go(func() {
				elapsed, err := request()
				mu.Lock()
				defer mu.Unlock()
				s.latency = append(s.latency, elapsed)
				if err != nil {
					if elapsed >= 8*time.Second || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
						s.timeout++
					} else {
						s.failed++
					}
				}
			})
		}
		wg.Wait()
	}
	submit := func() {
		job = newAudit(home)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := sendSecurityAudit(ctx, dir, engine, job); err != nil {
			t.Fatal(err)
		}
	}
	var warm, off, on sample
	burst(&warm)
	burst(&warm)
	submit()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		if len(outcomes) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for i := range 8 {
		if i%2 == 0 {
			burst(&off)
		}
		submit()
		burst(&on)
		if i%2 == 1 {
			burst(&off)
		}
	}
	before, after := jevLoadP95(off.latency), jevLoadP95(on.latency)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		if len(outcomes) >= 9 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	counts := map[string]int{}
	if len(outcomes) != 9 {
		t.Errorf("only %d of 9 handoffs reported", len(outcomes))
	}
	for len(outcomes) > 0 {
		counts[<-outcomes]++
	}
	t.Logf("live requests per arm=%d burst=6 p95 off=%v on=%v timeouts off=%d on=%d failures off=%d on=%d audits=%v", len(off.latency), before, after, off.timeout, on.timeout, off.failed, on.failed, counts)
	checkAuditFiles(t, home, job.Content)
	if off.failed+on.failed != 0 || on.timeout > off.timeout || after > before {
		t.Error("live traffic gate missed")
	}
}
