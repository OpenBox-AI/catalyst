//go:build !darwin && !linux

package main

import (
	"errors"
	"fmt"
	"time"
)

var errResourcesUnsupported = errors.New("the resource lane runs on macOS and Linux only")

// There is no unit of its own for the lane here. On Windows the scanner's task
// runs the part that ends runaway commands (runawaylane.go).
func (a *app) serveResources([]string) int {
	fmt.Fprintln(a.stderr, "openbox resources: the scanner task runs runaway protection on this platform")
	return exitError
}

func (a *app) ensureResources(time.Time) (string, error) { return "unsupported", nil }

func (a *app) setupResources(string) error { return nil }

// waitForResourcesFn exists on every platform so the lane test harness can
// stub it; there is nothing to wait for here.
var waitForResourcesFn = func(laneIdentity, string, time.Duration) error { return errResourcesUnsupported }
