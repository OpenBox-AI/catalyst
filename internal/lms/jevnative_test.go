package lms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// Exercise the real native binary and weights under an isolated ownership seam.
func TestInstalledJevStyleDecisionAdapter(t *testing.T) {
	assets := os.Getenv("OPENBOX_TEST_JEV_BUNDLE")
	if assets == "" {
		t.Skip("set OPENBOX_TEST_JEV_BUNDLE to the native scorer and model directory")
	}
	profile := t.TempDir()
	t.Setenv(devconfig.EnvHome, profile)
	t.Setenv(devconfig.EnvManagedConfig, "")
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	bundle := filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), JevBundleDir)
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{jevExecutableName(), jevModelFile} {
		if err := os.Link(filepath.Join(assets, name), filepath.Join(bundle, name)); err != nil {
			t.Fatal(err)
		}
	}

	binary, err := os.ReadFile(filepath.Join(assets, jevExecutableName()))
	if err != nil {
		t.Fatal(err)
	}
	oldPin := JevScorerSHA256
	t.Cleanup(func() { JevScorerSHA256 = oldPin })
	hash := sha256.Sum256(binary)
	JevScorerSHA256 = hex.EncodeToString(hash[:])
	if err := VerifyStagedJevBundle(bundle); err != nil {
		t.Fatal(err)
	}

	sess := Session{Provider: Claude, AgentID: "local", CheckoutKey: CheckoutKey(profile), SessionID: "jev-native"}
	choice := ResolveActionJudge(sess.Provider)
	judge := NewActionJudge(choice, nil)
	if judge == nil || choice.Checker.Provider != jevStyleJudge || choice.endpoint != "" {
		t.Fatalf("failed to select the native runtime: %+v", choice)
	}
	action := "Write docs/release.txt: The guide now includes a glossary."
	criterion := `A release note must explicitly declare "Audience: customer" in the proposed new content. A declaration of "Audience: internal" violates the rule. If there is no audience declaration, there is insufficient evidence.`
	input := AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: action,
		Items: []AdjudicationItem{{Kind: "contextual", Criterion: criterion}}}
	decision, err := judge.JudgeAction(t.Context(), sess, input)
	if err != nil || len(decision.Verdicts) != 1 || len(decision.Scores) != 1 || decision.Verdicts[0].Verdict != jevActionVerdict("1", decision.Scores[0]).Verdict {
		t.Fatalf("native decision did not reflect its score: %+v, %v", decision, err)
	}
	t.Logf("native score %s in %.0f ms", decision.Scores[0].Answer, decision.Scores[0].RoundTripMS)

	client := &Client{}
	result, err := client.Do(t.Context(), sess, OpJudge, JudgePayload{Family: FamilyBatch, Hunk: action,
		Items: []JudgeItem{{ID: "rule", Criterion: criterion}, {ID: "goal", Criterion: GoalCriterionPrefix + "Update the glossary"}}})
	var judged JudgeResult
	if err != nil || result.Decode(&judged) != nil || len(judged.Items) != 2 || judged.Observation == "" {
		t.Fatalf("native rule/goal batch returned %s, %v", result, err)
	}
	verdict, err := client.DecideATRSecurity(t.Context(), sess, ATRSecurityEvidence{Checkpoint: "tool_call",
		Tool: "echo", Content: "Print the color orchid.", RuleIDs: []string{"ATR-2026-99001"}})
	if !errors.Is(err, ErrJevInconclusive) && (err != nil || (verdict != ATRSecurityAllow && verdict != ATRSecurityDeny)) {
		t.Fatalf("native ATR result = %q, %v", verdict, err)
	}
	t.Logf("native ATR test verdict %s", verdict)
}

// Exercise two action batches under the same real process and cancel a later
// request while the process is deliberately unable to answer it.
func TestNativeJevActionSession(t *testing.T) {
	assets := os.Getenv("OPENBOX_TEST_JEV_BUNDLE")
	if assets == "" {
		t.Skip("set OPENBOX_TEST_JEV_BUNDLE to the native scorer and model directory")
	}
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	j := jevStyleActionJudge{executable: filepath.Join(assets, jevExecutableName())}
	ctx, closeSession := WithActionJudgeSession(t.Context(), j)
	t.Cleanup(closeSession)
	transport := j.nativeSession(ctx)
	if transport == nil {
		t.Fatal("action did not acquire a native session")
	}
	const criterion = "The new release note explicitly declares an audience."
	sess := Session{Provider: Claude, AgentID: "local", CheckoutKey: CheckoutKey(t.TempDir()), SessionID: "jev-stream"}
	input := AdjudicationInput{Attempt: strings.Repeat("b", 64), Action: "Write docs/release.txt: Audience: customer"}
	var worker *jevNativeWorker
	for _, size := range []int{6, 3} {
		input.Items = make([]AdjudicationItem, size)
		for i := range input.Items {
			input.Items[i] = AdjudicationItem{Kind: "contextual", Criterion: fmt.Sprintf("%s Note %d.", criterion, i+1)}
		}
		result, err := j.JudgeAction(ctx, sess, input)
		if err != nil || len(result.Verdicts) != size || len(result.Scores) != size {
			t.Fatalf("native batch of %d returned %+v, %v", size, result, err)
		}
		if worker == nil {
			worker = transport.worker
		}
		if worker == nil || transport.worker != worker {
			t.Fatal("native process did not stay active across action batches")
		}
		t.Logf("batch of %d used native process %d with last score in %.0f ms", size, worker.cmd.Process.Pid, result.Scores[size-1].RoundTripMS)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := exec.Command("/bin/kill", "-STOP", strconv.Itoa(worker.cmd.Process.Pid)).Run(); err != nil {
		t.Fatal(err)
	}
	timed, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	result, err := j.JudgeAction(timed, sess, input)
	if err != nil || len(result.Failures) != len(input.Items) {
		t.Fatalf("canceled batch failures = %v, error = %v", result.Failures, err)
	}
	for i, failure := range result.Failures {
		var judgeErr *Error
		if !errors.As(failure, &judgeErr) || judgeErr.Code != CodeTimeout {
			t.Fatalf("canceled native exchange %d = %v, want timeout", i, failure)
		}
	}
	if transport.worker != nil || worker.cmd.ProcessState == nil {
		t.Fatal("the timed-out native process was not terminated and reaped")
	}
}
