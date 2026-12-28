package lms

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// shifted moves one answer's log-odds against the other two.
func shifted(s ActionJudgeScore, option string, by float64) ActionJudgeScore {
	out, total := ActionJudgeScore{Answer: s.Answer, Probabilities: map[string]float64{}}, 0.0
	for name, p := range s.Probabilities {
		if name == option {
			p *= math.Exp(by)
		}
		out.Probabilities[name] = p
		total += p
	}
	for name := range out.Probabilities {
		out.Probabilities[name] /= total
	}
	for name := range out.Probabilities {
		if out.Probabilities[name] > out.Probabilities[out.Answer] {
			out.Answer = name
		}
	}
	return out
}

// jevReferenceInputs identifies what decided the stored CPU answers: the
// scorer's source and build options, the llama.cpp revision, the model and the
// reference requests.
const jevReferenceInputs = "c5fedad98c8f30ec19b8c8f6b58a911712ea3788048521e20aa88ca176590d2e"

func currentJevReferenceInputs(t *testing.T) string {
	t.Helper()
	h := sha256.New()
	native := filepath.Join("..", "..", "desktop", "native", "jev-style")
	for _, name := range []string{"scorer.cpp", "CMakeLists.txt", "stage.sh"} {
		data, err := os.ReadFile(filepath.Join(native, name))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(h, "%s %d\n%s", name, len(data), data)
	}
	fmt.Fprintf(h, "%s\n", jevLargeSHA256)
	for _, r := range jevReferences {
		fmt.Fprintf(h, "%d\n%s", len(r.payload), r.payload)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// Outdated answers would send every GPU back to the CPU without an error.
func TestJevReferencesAreCurrent(t *testing.T) {
	if got := currentJevReferenceInputs(t); got != jevReferenceInputs {
		t.Fatalf(`the scorer, llama.cpp revision, model or reference requests changed, so the stored CPU answers may be outdated.
On Apple Silicon, build the CPU scorer and run TestJevReferencesMatchCPU as docs/contributing.md describes.
Copy any changed answers into jevReferences, then set jevReferenceInputs to %s`, got)
	}
}

func TestJevReferencesAreUsable(t *testing.T) {
	answers := map[string]bool{}
	longest := 0
	for i, r := range jevReferences {
		s := r.score()
		answers[s.Answer] = true
		longest = max(longest, len(r.payload))
		if total := r.cpu[0] + r.cpu[1] + r.cpu[2]; math.Abs(total-1) > 1e-3 {
			t.Errorf("reference %d: probabilities add up to %v", i, total)
		}
		if !r.agrees(s) {
			t.Errorf("reference %d disagrees with itself", i)
		}
		// Permitted drift must never change a reference decision, or a
		// healthy GPU could fail its warm-up.
		for _, option := range jevOptions {
			for _, by := range []float64{-jevAgreementTolerance, jevAgreementTolerance} {
				if got := shifted(s, option, by*0.999); !r.agrees(got) {
					t.Errorf("reference %d is too close to a decision boundary: %+v", i, got)
				}
			}
		}
	}
	if len(answers) != len(jevOptions) {
		t.Errorf("references cover only the answers %v", answers)
	}
	if longest < 4*2048 {
		t.Error("no reference spans several batches")
	}
}

func TestJevAgreementRejectsWrongAnswers(t *testing.T) {
	for i, r := range jevReferences {
		s := r.score()
		for _, option := range jevOptions {
			for _, by := range []float64{-1.01, 1.01} {
				if r.agrees(shifted(s, option, by*jevAgreementTolerance)) {
					t.Errorf("reference %d accepted a drift of %v in %s", i, by*jevAgreementTolerance, option)
				}
			}
		}
		uniform := ActionJudgeScore{Answer: s.Answer, Probabilities: map[string]float64{jevCompliant: 1. / 3, jevViolating: 1. / 3, jevInsufficient: 1. / 3}}
		zero := ActionJudgeScore{Answer: s.Answer, Probabilities: map[string]float64{s.Answer: 1}}
		if r.agrees(uniform) || r.agrees(zero) || r.agrees(ActionJudgeScore{}) {
			t.Errorf("reference %d accepted a meaningless answer", i)
		}
	}
}

func TestJevGPUDisagreementReturnsToCPU(t *testing.T) {
	for wrong := range jevReferences {
		t.Run(fmt.Sprint(wrong), func(t *testing.T) {
			path := jevGPUFixture(t, jevGPUReplies(func(i int, s ActionJudgeScore) ActionJudgeScore {
				if i == wrong {
					return shifted(s, jevViolating, 3*jevAgreementTolerance)
				}
				return s
			})+"\nread -r next")
			dir := filepath.Dir(path)
			g := newJevGPU(dir, filepath.Join(dir, jevExecutableName()), func() (uint64, uint64) { return 16 << 30, 8 << 30 }, warmJevGPU, func() bool { return true })
			defer g.close()
			candidate := <-g.ready
			g.ready = nil
			if candidate == nil || !candidate.disagreed || candidate.worker != nil {
				t.Fatalf("wrong answers were not rejected, or the process was kept: %+v", candidate)
			}
			cpu := &jevNativeSession{}
			active := cpu
			g.promote(candidate, &active)
			if active != cpu || cpu.err != nil {
				t.Fatal("a disagreeing GPU replaced the CPU scorer")
			}
			// Neither this worker nor a restarted one may retry within a day.
			now := time.Now()
			g.now = func() time.Time { return now.Add(jevDisagreementDelay - time.Minute) }
			g.prepare(&active)
			if g.ready != nil || g.canTry() {
				t.Fatal("a disagreeing GPU was tried again early")
			}
			info, err := os.Stat(g.marker)
			if err != nil || time.Until(info.ModTime()) < jevDisagreementDelay-time.Minute {
				t.Fatalf("a restarted worker would retry too early: %v", err)
			}
		})
	}
}

// A driver can be wrong by a tolerable amount on every request.
func TestJevGPUConsistentDriftIsRejected(t *testing.T) {
	for _, tc := range []struct {
		by       float64
		disagree bool
	}{{0.9 * jevAgreementMean, false}, {1.1 * jevAgreementMean, true}} {
		path := jevGPUFixture(t, jevGPUReplies(func(_ int, s ActionJudgeScore) ActionJudgeScore {
			return shifted(s, jevViolating, tc.by)
		})+"\nread -r next")
		s := warmJevGPU(t.Context(), path, 10*time.Second, jevReferences)
		if s == nil || s.disagreed != tc.disagree {
			t.Fatalf("drift of %.2f on every reference: %+v", tc.by, s)
		}
		s.close()
	}
}

func TestJevGPURepeatedTimeoutsReturnToCPU(t *testing.T) {
	now := time.Now()
	g := jevGPU{now: func() time.Time { return now }, marker: filepath.Join(t.TempDir(), jevGPUMarker)}
	for i := 1; i < jevGPUTimeoutLimit; i++ {
		if g.timedOut(); !g.canTry() || !g.retryAfter.Equal(now.Add(jevPressureCooldown)) {
			t.Fatalf("timeout %d was treated as a device failure", i)
		}
	}
	if g.timedOut(); g.canTry() || !g.retryAfter.Equal(now.Add(jevRetryDelay)) || g.timeouts != 0 {
		t.Fatal("a GPU that keeps hanging was not suspended")
	}
}

// A busy queue can hand the GPU a request that is almost out of time. Only a
// request that had long enough on the GPU says that the GPU hangs.
func TestJevSchedulerCountsGPUTimeouts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		counted int
	}{{"little time left", 300 * time.Millisecond, 0}, {"hang", jevGPUHang + 200*time.Millisecond, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			path := jevGPUFixture(t, jevGPUReplies(nil)+"\nread -r next\necho '"+jevGPUResponse+"'\nread -r next\nread -r blocked")
			dir := filepath.Dir(path)
			l, err := listenJev(dir)
			if err != nil {
				t.Fatal(err)
			}
			g := newJevGPU(dir, filepath.Join(dir, jevExecutableName()), func() (uint64, uint64) { return 16 << 30, 7 << 30 }, warmJevGPU, func() bool { return true })
			ready := make(chan *jevNativeSession, 1)
			ready <- <-g.ready
			g.ready = ready
			// A success must clear earlier misses.
			g.timeouts = jevGPUTimeoutLimit - 1
			engine, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- serveJevRequests(l, filepath.Join(dir, jevExecutableName()), true, time.Minute, g) }()
			request := func(timeout time.Duration) error {
				ctx, cancel := context.WithTimeout(t.Context(), timeout)
				defer cancel()
				_, err := exchangeJev(ctx, dir, engine, true, []byte("{}"), func() error { return jevNativeUnavailable() })
				return err
			}
			success := request(5 * time.Second)
			missed := request(tc.timeout)
			_ = l.Close()
			if err := <-done; err != nil && !errors.Is(err, os.ErrClosed) {
				t.Fatal(err)
			}
			if success != nil || missed == nil {
				t.Fatalf("expected one answer and one miss: %v, %v", success, missed)
			}
			if g.timeouts != tc.counted || !g.canTry() || g.retryAfter.IsZero() {
				t.Fatalf("counted %d misses, want %d and a short cooldown", g.timeouts, tc.counted)
			}
		})
	}
}

func TestJevGPUSuspensionIsReadable(t *testing.T) {
	marker := filepath.Join(t.TempDir(), jevGPUMarker)
	check := func(suspended, disagreed bool) {
		t.Helper()
		until, wrong := jevGPUSuspension(marker)
		if until.IsZero() == suspended || wrong != disagreed {
			t.Fatalf("until %v, disagreed %v", until, wrong)
		}
	}
	check(false, false)
	g := jevGPU{marker: marker}
	g.failed(jevRetryDelay)
	check(true, false)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	g.failed(jevDisagreementDelay)
	check(true, true)
	old := time.Now().Add(-time.Second)
	if err := os.Chtimes(marker, old, old); err != nil {
		t.Fatal(err)
	}
	check(false, false)
}

// Print the values for jevReferences, then require the ones in the source.
func TestJevReferencesMatchCPU(t *testing.T) {
	judge := nativeJevTestJudge(t)
	if !judge.large {
		t.Skip("requires the 2B model")
	}
	session := &jevNativeSession{ctx: t.Context(), executable: judge.executable, large: true}
	defer session.close()
	total := 0.0
	for i, r := range jevReferences {
		raw, err := session.score(t.Context(), judge, []byte(r.payload))
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodeJevStyleScore(raw)
		if err != nil {
			t.Fatal(err)
		}
		p := got.Probabilities
		t.Logf("reference %d: [3]float64{%.6f, %.6f, %.6f} drift %.4f", i, p[jevCompliant], p[jevViolating], p[jevInsufficient], jevDrift(r.score(), got))
		total += jevDrift(r.score(), got)
		if !r.agrees(got) {
			t.Errorf("reference %d differs from this CPU scorer", i)
		}
	}
	t.Logf("jevReferenceInputs = %q", currentJevReferenceInputs(t))
	mean := total / float64(len(jevReferences))
	t.Logf("mean drift %.4f of %.2f", mean, jevAgreementMean)
	if mean > jevAgreementMean {
		t.Error("the references as a whole differ from this CPU scorer")
	}
}
