//go:build !windows

package laneservice

import (
	"context"
	"errors"
)

func platformTaskSID() (string, error) {
	return "", errors.New("Windows Task Scheduler requires Windows")
}
func platformLookupTaskSID(string) string { return "" }

func platformTaskRequest(context.Context, taskRequest) (taskResponse, error) {
	return taskResponse{}, errors.New("Windows Task Scheduler requires Windows")
}

// FenceWindowsSetupWorker is unnecessary on non-Windows platforms.
func FenceWindowsSetupWorker() error { return nil }

func platformTaskAccess(string, string) (taskAccess, error) {
	return taskAccess{}, errors.New("reading a task DACL requires Windows")
}
