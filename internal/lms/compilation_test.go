package lms

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func fastCompilation(t *testing.T) (context.Context, *compilation) {
	t.Helper()
	ctx, cancel := BeginCompilation(t.Context())
	t.Cleanup(cancel)
	c := compileState(ctx)
	c.delay = func() time.Duration { return 0 }
	return ctx, c
}

func TestCompilationDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := BeginCompilation(t.Context())
		defer cancel()
		overall, _ := ctx.Deadline()
		if got := overall.Sub(start); got != 180*time.Second {
			t.Fatalf("overall deadline = %v", got)
		}
		calls := 0
		err := CompilationProposal(ctx, func(attempt context.Context) error {
			calls++
			deadline, ok := attempt.Deadline()
			if !ok || deadline.Sub(time.Now()) != 60*time.Second {
				t.Fatalf("request deadline = %v, exists %v", deadline.Sub(time.Now()), ok)
			}
			<-attempt.Done()
			return attempt.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) || calls != 2 {
			t.Fatalf("calls = %d, error = %v", calls, err)
		}
		if elapsed := time.Since(start); elapsed < 121*time.Second || elapsed >= 123*time.Second {
			t.Fatalf("elapsed = %v", elapsed)
		}
		<-ctx.Done()
		if time.Since(start) != 180*time.Second {
			t.Fatalf("overall expiry = %v", time.Since(start))
		}
	})
}

func TestCompilationTransientRetryIsBounded(t *testing.T) {
	for name, failure := range map[string]error{
		"deadline":        context.DeadlineExceeded,
		"timeout":         &Error{Code: CodeTimeout},
		"rate limit":      &Error{Code: CodeRateLimited},
		"queue pressure":  &Error{Code: CodeQueuePressure},
		"network timeout": &net.DNSError{IsTimeout: true},
		"wrapped timeout": fmt.Errorf("provider: %w", &Error{Code: CodeTimeout}),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, c := fastCompilation(t)
			calls := 0
			err := CompilationProposal(ctx, func(context.Context) error { calls++; return failure })
			if !errors.Is(err, failure) || calls != 2 || c.progress.Retries != 1 {
				t.Fatalf("calls %d, progress %+v, error %v", calls, c.progress, err)
			}
		})
	}
}

func TestCompilationPermanentFailuresDoNotRetry(t *testing.T) {
	for name, failure := range map[string]error{
		"cancel":           context.Canceled,
		"not ready":        &Error{Code: CodeModelNotReady},
		"invalid request":  &Error{Code: CodeBadRequest},
		"invalid response": &Error{Code: CodeUnparseable},
		"busy":             &Error{Code: CodeBusy},
		"refusal":          &Error{Code: CodeRefusal},
		"guardrail":        &Error{Code: CodeGuardrail},
		"unknown":          errors.New("provider failed"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, c := fastCompilation(t)
			calls := 0
			err := CompilationProposal(ctx, func(context.Context) error { calls++; return failure })
			if !errors.Is(err, failure) || calls != 1 || c.progress.Retries != 0 {
				t.Fatalf("calls %d, progress %+v, error %v", calls, c.progress, err)
			}
		})
	}
}

func TestCompilationCorrectionSharesRetryAllowance(t *testing.T) {
	ctx, c := fastCompilation(t)
	calls := 0
	err := CompilationProposal(ctx, func(context.Context) error {
		calls++
		if calls == 1 {
			return &Error{Code: CodeTimeout}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = CompilationProposal(ctx, func(context.Context) error { calls++; return &Error{Code: CodeRateLimited} })
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != CodeRateLimited || calls != 3 || c.progress.Retries != 1 {
		t.Fatalf("calls %d, progress %+v, error %v", calls, c.progress, err)
	}
}

func TestCompilationCancellationAndBudgetStopRetry(t *testing.T) {
	for _, phase := range []string{"before call", "during call", "during delay", "insufficient budget", "overall deadline"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent, stop := context.WithCancel(t.Context())
				defer stop()
				ctx, cancel := BeginCompilation(parent)
				defer cancel()
				c := compileState(ctx)
				c.delay = func() time.Duration { return time.Second }
				calls := 0
				switch phase {
				case "before call":
					stop()
				case "during delay":
					c.observer = func(p CompilationProgress) {
						if p.State == "retrying" {
							stop()
						}
					}
				case "insufficient budget":
					time.Sleep(CompilationDeadline - time.Second)
				case "overall deadline":
					c.requestLimit = CompilationDeadline
				}
				err := CompilationProposal(ctx, func(attempt context.Context) error {
					calls++
					if phase == "during call" {
						stop()
					}
					if phase == "overall deadline" {
						<-attempt.Done()
					}
					return &Error{Code: CodeTimeout}
				})
				wantCalls := 1
				if phase == "before call" {
					wantCalls = 0
				}
				if err == nil || calls != wantCalls {
					t.Fatalf("calls %d, error %v", calls, err)
				}
				if phase == "before call" || phase == "during call" || phase == "during delay" {
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("cancellation returned %v", err)
					}
				}
				if phase != "during delay" && c.progress.Retries != 0 {
					t.Fatalf("unexpected retry: %+v", c.progress)
				}
			})
		})
	}
}

func TestCompilationLaunchLimit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	ctx, c := fastCompilation(t)
	launches := 0
	for i := 0; i < 4; i++ {
		_, err := schedule(ctx, testSession("compile"), &Operation{Name: RuleCompileSchema}, func(context.Context, func(int) error) (Result, error) { launches++; return nil, nil })
		if i < 3 && err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != CodeBusy {
				t.Fatalf("fourth launch: %v", err)
			}
		}
	}
	if launches != 3 || c.progress.Launches != 3 {
		t.Fatalf("dispatches %d, progress %+v", launches, c.progress)
	}
}

func TestCompilationPreemptionSharesRetryAllowance(t *testing.T) {
	for _, retryAlreadyUsed := range []bool{false, true} {
		t.Run(fmt.Sprint(retryAlreadyUsed), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("OPENBOX_HOME", home)
			parent, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			ctx, cancel := BeginCompilation(parent)
			defer cancel()
			c := compileState(ctx)
			c.delay = func() time.Duration { return 0 }
			if retryAlreadyUsed {
				c.progress.Retries = 1
			}
			launches := 0
			err := CompilationProposal(ctx, func(attempt context.Context) error {
				_, err := schedule(attempt, testSession("compile"), &Operation{Name: RuleCompileSchema}, func(child context.Context, _ func(int) error) (Result, error) {
					launches++
					if launches > 1 {
						return nil, &Error{Code: CodeTimeout}
					}
					// Mark the running entry exactly as a newly queued judgment does.
					l := lane{dir: filepath.Join(home, "inference-queue")}
					if err := l.change(child, func(q *[]queueEntry) error {
						for i := range *q {
							if (*q)[i].Running {
								(*q)[i].Preempt = true
							}
						}
						return nil
					}); err != nil {
						return nil, err
					}
					<-child.Done()
					return nil, child.Err()
				})
				return err
			})
			wantLaunches, wantRequests, wantCode := 2, 2, CodeTimeout
			if retryAlreadyUsed {
				wantLaunches, wantRequests, wantCode = 1, 1, CodeBusy
			}
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != wantCode || launches != wantLaunches || c.progress.Retries != 1 || c.progress.Requests != wantRequests {
				t.Fatalf("dispatches %d, progress %+v, error %v", launches, c.progress, err)
			}
		})
	}
}

func TestCompilationDoesNotAcceptAReplyAfterRequestExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, c := fastCompilation(t)
		c.requestLimit = time.Second
		calls := 0
		err := CompilationProposal(ctx, func(attempt context.Context) error {
			calls++
			<-attempt.Done()
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || calls != 2 {
			t.Fatalf("late success: calls %d, error %v", calls, err)
		}
	})
}

func TestCompilationRetryCanDispatchAfterOriginalRequestExpires(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	parent, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ctx, c := fastCompilation(t)
	c.requestLimit = 700 * time.Millisecond
	firstDeadline := make(chan time.Time, 1)
	compileStarted := make(chan struct{})
	compileDone := make(chan error, 1)
	check := Result(`{"cannot_express":true}`)
	go func() {
		launches := 0
		requests := 0
		compileDone <- CompilationProposal(ctx, func(attempt context.Context) error {
			requests++
			if requests == 1 {
				end, _ := attempt.Deadline()
				firstDeadline <- end
			}
			got, err := schedule(attempt, testSession("compile"), &Operation{Name: RuleCompileSchema}, func(child context.Context, _ func(int) error) (Result, error) {
				launches++
				if launches == 1 {
					close(compileStarted)
					<-child.Done()
					return nil, child.Err()
				}
				var preemptedAt time.Time
				l := lane{dir: filepath.Join(home, "inference-queue")}
				if err := l.change(child, func(entries *[]queueEntry) error {
					for _, entry := range *entries {
						if entry.Running {
							preemptedAt = entry.FirstPreemption
							break
						}
					}
					return nil
				}); err != nil {
					return nil, err
				}
				if preemptedAt.IsZero() {
					return nil, errors.New("resumed compile lost its starvation protection")
				}
				return check, nil
			})
			if err == nil && (string(got) != string(check) || launches != 2) {
				return fmt.Errorf("launches %d, result %s", launches, got)
			}
			return err
		})
	}()
	select {
	case <-compileStarted:
	case <-parent.Done():
		t.Fatal("initial compile never started")
	}
	end := <-firstDeadline
	// Interrupt a compile that has already spent most of its first request.
	time.Sleep(time.Until(end) - 250*time.Millisecond)

	urgentStarted := make(chan struct{})
	urgentDone := make(chan error, 1)
	go func() {
		_, err := schedule(parent, testSession("foreground"), &Operation{Name: "criterion"}, func(child context.Context, _ func(int) error) (Result, error) {
			close(urgentStarted)
			// Keep the slot across the original compile deadline, as in the live failure.
			timer := time.NewTimer(time.Until(end) + 3*queueTick)
			defer timer.Stop()
			select {
			case <-timer.C:
				return nil, nil
			case <-child.Done():
				return nil, child.Err()
			}
		})
		urgentDone <- err
	}()
	select {
	case <-urgentStarted:
	case <-parent.Done():
		t.Fatal("urgent request did not preempt the compile")
	}

	select {
	case err := <-compileDone:
		if err != nil {
			t.Fatalf("preview failed after preemption: %v", err)
		}
	case <-parent.Done():
		t.Fatal("preview did not finish")
	}
	if err := <-urgentDone; err != nil {
		t.Fatal(err)
	}
	if c.progress.Launches != 2 || c.progress.Retries != 1 || c.progress.Requests != 2 {
		t.Fatalf("unexpected compile progress %+v", c.progress)
	}
}
