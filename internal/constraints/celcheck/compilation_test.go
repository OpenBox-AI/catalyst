package celcheck

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestCompileTextTransientRetryAndCorrectionShareAllowance(t *testing.T) {
	for _, transientFirst := range []bool{true, false} {
		name := "correction then transient"
		if transientFirst {
			name = "transient then correction"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				var progress lms.CompilationProgress
				ctx := lms.WithCompilationProgress(t.Context(), func(p lms.CompilationProgress) { progress = p })
				_, err := CompileText(ctx, func(ctx context.Context, _ string, _ []string, feedback []Feedback) (Proposal, error) {
					calls++
					deadline, _ := ctx.Deadline()
					if deadline.Sub(time.Now()) != 60*time.Second {
						t.Fatalf("proposal deadline = %v", deadline.Sub(time.Now()))
					}
					correctionCall := 1
					if transientFirst {
						correctionCall = 2
					}
					if calls == correctionCall {
						return backendProposal("example-fe/**"), nil
					}
					if calls > correctionCall && len(feedback) == 0 {
						t.Fatal("correction lost its feedback")
					}
					return Proposal{}, &lms.Error{Code: lms.CodeTimeout}
				}, Request{Text: modelRule})
				var failure *lms.Error
				if !errors.As(err, &failure) || failure.Code != lms.CodeTimeout || calls != 3 || progress.Retries != 1 {
					t.Fatalf("calls %d, progress %+v, error %v", calls, progress, err)
				}
			})
		})
	}
}

func TestHelperProposerUsesCompilationRequestBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cl := &lms.Client{Respond: func(ctx context.Context, req lms.Request) (lms.Result, error) {
			deadline, _ := ctx.Deadline()
			if deadline.Sub(time.Now()) != 60*time.Second || req.BudgetMS != 60000 {
				t.Fatalf("deadline %v, wire budget %d", deadline.Sub(time.Now()), req.BudgetMS)
			}
			return json.Marshal(lms.RuleCompileResult{CannotExpress: true})
		}}
		out, err := CompileText(t.Context(), HelperProposer(cl, testSession()), Request{Text: modelRule})
		if err != nil || out.Method != MethodJudged {
			t.Fatalf("outcome %+v, error %v", out, err)
		}
	})
}

func TestCompileTextMalformedResponseDoesNotRetry(t *testing.T) {
	calls := 0
	cl := &lms.Client{Respond: func(context.Context, lms.Request) (lms.Result, error) {
		calls++
		return lms.Result(`{"nodes":`), nil
	}}
	_, err := CompileText(t.Context(), HelperProposer(cl, testSession()), Request{Text: modelRule})
	if err == nil || calls != 1 {
		t.Fatalf("malformed response: calls %d, error %v", calls, err)
	}
}
