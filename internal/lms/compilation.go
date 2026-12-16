package lms

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"sync"
	"time"
)

const CompilationRequestDeadline = 60 * time.Second
const CompilationDeadline = 180 * time.Second

type CompilationProgress struct {
	State           string `json:"state"`
	Requests        int    `json:"requests"`
	Launches        int    `json:"launches"`
	Retries         int    `json:"retries"`
	CorrectionRound int    `json:"correction_round"`
	ElapsedMS       int64  `json:"elapsed_ms"`
	QueueMS         int64  `json:"queue_ms"`
	RunMS           int64  `json:"run_ms"`
	DelayMS         int64  `json:"delay_ms,omitempty"`
	Code            string `json:"code,omitempty"`
}

type compilationKey struct{}
type compilationObserverKey struct{}
type compilationPreemptionKey struct{}

type compilationPreempted struct {
	at time.Time
}

func (*compilationPreempted) Error() string {
	return "rule compilation interrupted by a foreground check"
}

type compilation struct {
	mu           sync.Mutex
	started      time.Time
	phaseAt      time.Time
	progress     CompilationProgress
	observer     func(CompilationProgress)
	delay        func() time.Duration
	requestLimit time.Duration
}

// WithCompilationProgress observes metadata only; it never receives rule text.
func WithCompilationProgress(ctx context.Context, f func(CompilationProgress)) context.Context {
	return context.WithValue(ctx, compilationObserverKey{}, f)
}

// BeginCompilation binds all correction rounds and transient retries to one rule.
func BeginCompilation(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, CompilationDeadline)
	f, _ := ctx.Value(compilationObserverKey{}).(func(CompilationProgress))
	c := &compilation{started: time.Now(), observer: f, requestLimit: CompilationRequestDeadline,
		delay: func() time.Duration { return time.Second + time.Duration(rand.Int64N(int64(2*time.Second))) }}
	return context.WithValue(ctx, compilationKey{}, c), cancel
}

func compileState(ctx context.Context) *compilation {
	c, _ := ctx.Value(compilationKey{}).(*compilation)
	return c
}

func (c *compilation) emit(state, code string, delay time.Duration) {
	if c == nil {
		return
	}
	c.mu.Lock()
	now := time.Now()
	if !c.phaseAt.IsZero() {
		switch c.progress.State {
		case "waiting":
			c.progress.QueueMS += now.Sub(c.phaseAt).Milliseconds()
		case "compiling":
			c.progress.RunMS += now.Sub(c.phaseAt).Milliseconds()
		}
	}
	c.phaseAt = now
	c.progress.State, c.progress.Code = state, code
	c.progress.ElapsedMS, c.progress.DelayMS = now.Sub(c.started).Milliseconds(), delay.Milliseconds()
	p, f := c.progress, c.observer
	c.mu.Unlock()
	if f != nil {
		f(p)
	}
}

func (c *compilation) launch() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.progress.Launches >= 3 {
		return &Error{Code: CodeBusy, Message: "compilation launch limit reached"}
	}
	c.progress.Launches++
	return nil
}

func (c *compilation) retry(ctx context.Context) bool {
	if c == nil || ctx.Err() != nil {
		return false
	}
	c.mu.Lock()
	if c.progress.Retries >= 1 {
		c.mu.Unlock()
		return false
	}
	delay := c.delay()
	if end, ok := ctx.Deadline(); ok && time.Until(end) <= delay {
		c.mu.Unlock()
		return false
	}
	c.progress.Retries++
	c.mu.Unlock()
	c.emit("retrying", "", delay)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func compilationTransient(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code == CodeTimeout || e.Code == CodeRateLimited || e.Code == CodeQueuePressure || e.Code == CodeUnavailable
	}
	var n net.Error
	return errors.As(err, &n) && n.Timeout()
}

// CompilationProposal retries only this proposal, sharing the rule's allowance
// with later correction rounds and any scheduler preemption.
func CompilationProposal(ctx context.Context, call func(context.Context) error) error {
	c := compileState(ctx)
	if c == nil {
		return call(ctx)
	}
	c.mu.Lock()
	if c.progress.Requests > 0 {
		c.progress.CorrectionRound++
	}
	c.mu.Unlock()
	var resumedAt time.Time
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.mu.Lock()
		c.progress.Requests++
		c.mu.Unlock()
		attempt, cancel := context.WithTimeout(ctx, c.requestLimit)
		if !resumedAt.IsZero() {
			attempt = context.WithValue(attempt, compilationPreemptionKey{}, resumedAt)
		}
		c.emit("waiting", "", 0)
		err := call(attempt)
		if err == nil && attempt.Err() != nil {
			err = attempt.Err()
		}
		cancel()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err == nil {
			c.emit("checking", "", 0)
			return nil
		}
		var interrupted *compilationPreempted
		if errors.As(err, &interrupted) {
			if c.retry(ctx) {
				resumedAt = interrupted.at
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err = &Error{Code: CodeBusy, Message: "compilation interrupted; retry allowance exhausted"}
		}
		c.emit("failed", invocationCode(err), 0)
		if !compilationTransient(err) || !c.retry(ctx) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
}
