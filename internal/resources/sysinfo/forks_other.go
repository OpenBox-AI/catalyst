//go:build linux || windows

package sysinfo

import "errors"

// ForkWatcher has no equivalent on Linux and Windows without privileges. On Linux every process
// shows the run marker, so one whose starter was never seen can still be traced.
type ForkWatcher struct{ C chan struct{} }

func NewForkWatcher() (*ForkWatcher, error) { return nil, errors.ErrUnsupported }

func (*ForkWatcher) Watch(int) {}

func (*ForkWatcher) Close() {}
