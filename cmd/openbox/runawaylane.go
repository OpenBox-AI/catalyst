package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/manager"
)

// startRunawayLane runs runaway protection inside the scanner's task, on
// Windows only: macOS and Linux have the resource lane. A failure here never
// stops the scanner. The returned function waits until a command that is being
// ended is gone.
func startRunawayLane(ctx context.Context, home string, logger *slog.Logger) func() {
	if runtime.GOOS != "windows" {
		return func() {}
	}
	return serveRunawayLane(ctx, resourcesDir(home), logger)
}

// runawayLaneRetry is how long to wait before a lane that could not run is tried
// again: an older scanner may still be ending a command. A variable for tests.
var runawayLaneRetry = 5 * time.Second

// runLane is the lane itself. Tests replace it: a real one watches, and may
// end, the commands that agents run on this computer.
var runLane = runRunawayLane

func serveRunawayLane(ctx context.Context, dir string, logger *slog.Logger) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if err := tryLane(ctx, dir, logger); err != nil {
				logger.Error("runaway protection is not running; trying again", "err", err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(runawayLaneRetry):
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			logger.Warn("runaway protection: shutdown deadline reached")
		}
	}
}

// tryLane runs the lane until ctx ends or a part of it fails. A fault in
// it is an error here: the scanner goes on.
func tryLane(ctx context.Context, dir string, logger *slog.Logger) (err error) {
	defer recovered(&err)
	return runLane(ctx, dir, logger)
}

func runRunawayLane(ctx context.Context, dir string, logger *slog.Logger) (err error) {
	unlock, err := lane.Lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	l := manager.NewRunawayLane(dir, version, logger)
	ctx, cancel := context.WithCancel(ctx)
	watched := make(chan error, 1)
	go func() {
		var err error
		defer func() { cancel(); watched <- err }()
		defer recovered(&err)
		l.Run(ctx)
	}()
	defer func() { cancel(); err = errors.Join(err, <-watched) }()
	return lane.ServeLocked(ctx, dir, l)
}

func recovered(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("fault: %v", r)
	}
}
