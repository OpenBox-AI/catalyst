//go:build !windows

package main

import (
	"errors"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

var errWindowsLane = errors.New("Windows task supervision requires Windows")

func startWindowsLane(laneIdentity) error   { return errWindowsLane }
func stopWindowsLane(laneIdentity) error    { return errWindowsLane }
func captureWindowsLane(laneIdentity) error { return errWindowsLane }
func quiesceWindowsLane(string, setuptransaction.Service) (func() error, error) {
	return nil, errWindowsLane
}
func restoreWindowsLane(string, setuptransaction.Service) error {
	return errWindowsLane
}
func (a *app) runWindowsLane([]string) int { return a.errorf("%v", errWindowsLane) }
