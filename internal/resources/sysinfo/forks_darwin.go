package sysinfo

import (
	"errors"

	"golang.org/x/sys/unix"
)

// ForkWatcher reports, from the kernel (kqueue, NOTE_FORK), the moment a watched process starts
// another one. C holds one pending report at most.
type ForkWatcher struct {
	kq int
	C  chan struct{}
}

func NewForkWatcher() (*ForkWatcher, error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(kq)
	w := &ForkWatcher{kq: kq, C: make(chan struct{}, 1)}
	go w.run()
	return w, nil
}

// Watch adds a process, until it exits. Adding it again changes nothing.
func (w *ForkWatcher) Watch(pid int) {
	if pid <= 1 {
		return
	}
	ev := unix.Kevent_t{Fflags: unix.NOTE_FORK}
	unix.SetKevent(&ev, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_CLEAR)
	ev.Fflags = unix.NOTE_FORK
	_, _ = unix.Kevent(w.kq, []unix.Kevent_t{ev}, nil, nil)
}

// Close ends the watch.
func (w *ForkWatcher) Close() { _ = unix.Close(w.kq) }

func (w *ForkWatcher) run() {
	events := make([]unix.Kevent_t, 16)
	for {
		n, err := unix.Kevent(w.kq, nil, events, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return
		}
		if n > 0 {
			select {
			case w.C <- struct{}{}:
			default:
			}
		}
	}
}
