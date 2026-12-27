package lms

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestQueueAcrossProcesses(t *testing.T) {
	// Each child owns its own lease, lock and scheduler instance.
	if role := os.Getenv("OPENBOX_QUEUE_TEST_CHILD"); role != "" {
		home := os.Getenv("OPENBOX_HOME")
		call := 0
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		name := SchemaConstraintCheck
		if role == "judge" {
			name = "criterion"
		}
		_, err := schedule(ctx, testSession(role), &Operation{Name: name}, func(ctx context.Context, _ func(int) error) (Result, error) {
			call++
			marker := filepath.Join(home, "active")
			f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return nil, fmt.Errorf("overlapping providers: %w", err)
			}
			f.Close()
			defer os.Remove(marker)
			if err := os.WriteFile(filepath.Join(home, fmt.Sprintf("%s-%d", role, call)), nil, 0600); err != nil {
				return nil, err
			}
			if role == "classify" && call == 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	start := func(role string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestQueueAcrossProcesses$")
		cmd.Env = append(os.Environ(), "OPENBOX_QUEUE_TEST_CHILD="+role)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	classification := start("classify")
	until := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(home, "classify-1")); err == nil {
			break
		}
		if time.Now().After(until) {
			classification.Process.Kill()
			classification.Wait()
			t.Fatal("classification never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	judge := start("judge")
	if err := judge.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := classification.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"judge-1", "classify-2"} {
		if _, err := os.Stat(filepath.Join(home, name)); err != nil {
			t.Fatal(err)
		}
	}
}
func TestQueueStarvationAndFIFO(t *testing.T) {
	now := time.Now()
	entries := []queueEntry{{Priority: 2, Expires: now.Add(time.Minute)}, {Priority: 0, Expires: now.Add(time.Minute)}, {Priority: 0, Expires: now.Add(time.Minute)}}
	if winner(entries, now) != 1 {
		t.Fatal("oldest judgment did not win")
	}
	entries[0].FirstPreemption = now.Add(-starvation)
	if winner(entries, now) != 0 {
		t.Fatal("starved extraction did not win")
	}
}
func TestQueueCapAndCoalescing(t *testing.T) {
	t.Setenv("OPENBOX_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	hold, release := make(chan struct{}, maxGoalReadings), make(chan struct{})
	done := make(chan error, maxGoalReadings+pendingLimit+1)
	for i := range maxGoalReadings {
		go func() {
			_, err := schedule(ctx, testSession(fmt.Sprint("owner-", i)), &Operation{Name: SchemaSessionGoal}, func(context.Context, func(int) error) (Result, error) {
				hold <- struct{}{}
				<-release
				return nil, nil
			})
			done <- err
		}()
	}
	for range maxGoalReadings {
		<-hold
	}
	var once sync.Once
	releaseOwner := func() { once.Do(func() { close(release) }) }
	defer releaseOwner()
	waitDepth := func(want int) {
		dir := os.Getenv("OPENBOX_HOME")
		l := lane{dir: filepath.Join(dir, "inference-queue")}
		for ctx.Err() == nil {
			n := 0
			err := l.change(ctx, func(q *[]queueEntry) error { n = len(*q); return nil })
			if err == nil && n == want {
				return
			}
			time.Sleep(queueTick)
		}
		t.Fatalf("queue never reached %d", want)
	}
	queue := func(s Session) {
		go func() {
			_, err := schedule(ctx, s, &Operation{Name: SchemaSessionGoal}, func(context.Context, func(int) error) (Result, error) { return nil, nil })
			done <- err
		}()
	}
	first := testSession("coalesce")
	first.PromptRevision = 1
	queue(first)
	waitDepth(maxGoalReadings + 1)
	newer := first
	newer.PromptRevision = 2
	queue(newer)
	var e *Error
	if err := <-done; !errors.As(err, &e) || e.Code != CodeBusy {
		t.Fatalf("coalesced caller: %v", err)
	}
	for i := 1; i < pendingLimit; i++ {
		queue(testSession(fmt.Sprint(i)))
	}
	waitDepth(maxGoalReadings + pendingLimit)
	answer := func(context.Context, func(int) error) (Result, error) { return nil, nil }
	if _, err := schedule(ctx, testSession("check"), &Operation{Name: "drift"}, answer); err != nil {
		t.Fatalf("waiting goal readings refused another call: %v", err)
	}
	_, err := schedule(ctx, testSession("overflow"), &Operation{Name: SchemaSessionGoal}, answer)
	if !errors.As(err, &e) || e.Code != CodeQueuePressure {
		t.Fatalf("full queue: %v", err)
	}
	cancel()
	releaseOwner()
	for range maxGoalReadings + pendingLimit {
		<-done
	}
}

func TestQueuedSessionClassificationAgesAndRemainsPreemptible(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type completion struct {
		result Result
		err    error
	}
	starts := make(chan string, 5)
	start := func(label, op string, ctx context.Context, run func(context.Context) (Result, error)) <-chan completion {
		done := make(chan completion, 1)
		go func() {
			r, err := schedule(ctx, testSession(label), &Operation{Name: op}, func(c context.Context, _ func(int) error) (Result, error) {
				starts <- label
				return run(c)
			})
			done <- completion{r, err}
		}()
		return done
	}
	expectStart := func(want string) {
		t.Helper()
		select {
		case got := <-starts:
			if got != want {
				t.Fatalf("started %q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("never started %q", want)
		}
	}
	hold := make(chan struct{})
	owner := start("running urgent", "criterion", ctx, func(c context.Context) (Result, error) {
		select {
		case <-hold:
			return nil, nil
		case <-c.Done():
			return nil, c.Err()
		}
	})
	expectStart("running urgent")

	check := Result(`{"kind":"judged"}`)
	classificationRuns := 0
	classification := start("classification", SchemaConstraintCheck, WithBackgroundClassification(ctx), func(c context.Context) (Result, error) {
		classificationRuns++
		if classificationRuns == 1 {
			<-c.Done()
			return nil, c.Err()
		}
		return check, nil
	})
	urgent := func(context.Context) (Result, error) { return nil, nil }
	queued := start("queued urgent", "component", ctx, urgent)
	l := lane{dir: filepath.Join(home, "inference-queue")}
	// Backdate the persisted wait while another call still owns the slot.
	// This exercises ordinary scheduling without sleeping for the aging threshold.
	for {
		aged := false
		err := l.change(ctx, func(q *[]queueEntry) error {
			if len(*q) != 3 {
				return nil
			}
			for i := range *q {
				if p := &(*q)[i]; !p.ClassificationWait.IsZero() {
					p.ClassificationWait = time.Now().Add(-starvation)
					aged = true
					break
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if aged {
			break
		}
		time.Sleep(queueTick)
	}

	close(hold)
	expectStart("classification")
	newUrgent := start("new urgent", "batch", ctx, urgent)
	expectStart("queued urgent")
	expectStart("new urgent")
	expectStart("classification")
	for _, done := range []<-chan completion{owner, queued, newUrgent} {
		if got := <-done; got.err != nil {
			t.Fatal(got.err)
		}
	}
	if got := <-classification; got.err != nil || string(got.result) != string(check) {
		t.Fatalf("classification result = %s, error = %v", got.result, got.err)
	}
}
