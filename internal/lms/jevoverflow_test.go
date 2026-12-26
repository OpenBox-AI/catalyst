package lms

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestJevOverflowRejectsOtherScorers(t *testing.T) {
	dir := jevTestDir(t)
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	t.Cleanup(devconfig.SetManagedRootForTest(dir))
	oldCPU, oldGPU := JevScorerSHA256, JevGPUScorerSHA256
	t.Cleanup(func() { JevScorerSHA256, JevGPUScorerSHA256 = oldCPU, oldGPU })
	for _, name := range []string{jevExecutableName(), JevGPUExecutableName(), jevModelFile, JevLargeFile} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	JevScorerSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(jevExecutableName())))
	JevGPUScorerSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(JevGPUExecutableName())))
	for _, judge := range []jevStyleActionJudge{
		{executable: filepath.Join(dir, jevExecutableName())},
		{executable: filepath.Join(dir, JevGPUExecutableName()), large: true, gpu: true},
	} {
		session := &jevNativeSession{large: judge.large}
		if _, err := judge.nativeCommand(t.Context(), session); err != nil {
			t.Fatal(err)
		}
		session.overflow = true
		if _, err := judge.nativeCommand(t.Context(), session); err == nil {
			t.Fatalf("accepted overflow for %+v", judge)
		}
	}
}

func TestJevNativeOverflow(t *testing.T) {
	judge := nativeJevTestJudge(t)
	if !judge.large {
		t.Skip("requires the v4.2 model")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	run := func(overflow bool, flag string) string {
		t.Helper()
		session := &jevNativeSession{ctx: ctx, executable: judge.executable, large: true, overflow: overflow}
		defer session.close()
		raw, err := session.score(ctx, judge, []byte(jevWarmRequest))
		if err != nil {
			t.Fatal(err)
		}
		if args := session.worker.cmd.Args; len(args) != 3 || args[2] != flag {
			t.Fatalf("wrong native arguments %q", args)
		}
		score, err := decodeJevStyleScore(raw)
		if err != nil {
			t.Fatal(err)
		}
		return score.Answer
	}
	if fallback, overflow := run(false, "--stream-v42"), run(true, "--stream-v42-overflow"); fallback != overflow {
		t.Fatalf("fallback answered %q, overflow answered %q", fallback, overflow)
	}
}

// Compare the actual policy boundary across both CPU thread budgets. The
// separate GPU parity suite compares these outcomes to the device backend.
func TestJevNativeOverflowPolicy(t *testing.T) {
	judge := nativeJevTestJudge(t)
	if !judge.large {
		t.Skip("requires the v4.2 model")
	}
	normal := &jevNativeSession{ctx: t.Context(), executable: judge.executable, large: true}
	extra := &jevNativeSession{ctx: t.Context(), executable: judge.executable, large: true, overflow: true}
	useJevSlots(t, 2)
	defer normal.close()
	defer extra.close()
	for _, pair := range decisionQualityPairs() {
		for i, action := range []string{pair.Allowed, pair.Denied} {
			payload, err := jevScorePayload(action, AdjudicationItem{Kind: pair.Kind, Criterion: pair.Criterion})
			if err != nil {
				t.Fatal(err)
			}
			score := func(session *jevNativeSession) string {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), DefaultDeadline)
				defer cancel()
				raw, err := session.score(ctx, judge, payload)
				if err != nil {
					t.Fatal(err)
				}
				s, err := decodeJevStyleScore(raw)
				if err != nil {
					t.Fatal(err)
				}
				v := jevActionVerdict("1", s)
				return v.Result + "/" + v.Verdict
			}
			if a, b := score(normal), score(extra); a != b {
				t.Errorf("%s/%d fallback=%s overflow=%s", pair.Name, i, a, b)
			}
		}
	}
}
