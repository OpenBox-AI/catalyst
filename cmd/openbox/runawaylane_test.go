package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

// A lane that cannot start, or has a fault, is tried again and never takes the
// scanner down. The lane here is a stand-in: no process is looked at.
func TestRunawayLaneIsTriedAgain(t *testing.T) {
	oldRun, oldRetry := runLane, runawayLaneRetry
	defer func() { runLane, runawayLaneRetry = oldRun, oldRetry }()
	runawayLaneRetry = time.Millisecond
	tries, running, stopped := 0, make(chan struct{}), false
	runLane = func(ctx context.Context, _ string, _ *slog.Logger) error {
		switch tries++; tries {
		case 1:
			return errors.New("an older lane is still there")
		case 2:
			panic("a fault")
		}
		close(running)
		<-ctx.Done()
		stopped = true
		return nil
	}
	stop := serveRunawayLane(context.Background(), t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	select {
	case <-running:
	case <-time.After(10 * time.Second):
		t.Fatal("it was not tried again")
	}
	if stop(); !stopped || tries != 3 {
		t.Errorf("stopped=%v after %d tries", stopped, tries)
	}
}
