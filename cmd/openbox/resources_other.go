//go:build !darwin && !linux

package main

import (
	"errors"
	"fmt"
	"time"
)

var errResourcesUnsupported = errors.New("the resource lane runs on macOS and Linux only")

// The resource lane watches processes with macOS and Linux interfaces; there
// is no Windows lane, the same as every other resident lane.
func (a *app) runResources([]string) int {
	fmt.Fprintln(a.stderr, "openbox resources: not supported on this platform (macOS and Linux only)")
	return exitError
}

func (a *app) ensureResources(time.Time) (string, error) { return "unsupported", nil }

func (a *app) setupResources(string) error { return nil }

// waitForResourcesFn exists on every platform so the lane test harness can
// stub it; there is nothing to wait for here.
var waitForResourcesFn = func(laneIdentity, string, time.Duration) error { return errResourcesUnsupported }
