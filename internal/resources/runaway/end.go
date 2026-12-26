package runaway

import (
	"errors"
	"time"
)

// Machine is what ending a run needs from the operating system.
type Machine struct {
	// Members returns the run's live processes, read now. ok is false when they could not be read.
	Members func() (live []Proc, ok bool)
	// Same reports whether the PID still belongs to the process with this ID.
	Same   func(p Proc) bool
	Freeze func(pid int) error
	Kill   func(pid int) error
	Sleep  func(time.Duration)
}

// ErrLeft means that some of the run's processes were still there at the end.
var ErrLeft = errors.New("some processes did not end")

const (
	freezeRounds = 60
	killRounds   = 40
	roundPause   = 25 * time.Millisecond
)

// FreezeAll stops every process of the run where it is, looking again until no new one appears. A
// frozen process cannot start another, and none is ever let go on. It returns how many it froze.
func (m Machine) FreezeAll() int {
	frozen := map[uint64]bool{}
	for quiet, round := 0, 0; quiet < 2 && round < freezeRounds; round++ {
		news := 0
		live, ok := m.Members()
		if !ok {
			quiet = 0
			m.Sleep(roundPause)
			continue
		}
		for _, p := range live {
			if frozen[p.ID] || !m.Same(p) {
				continue
			}
			if m.Freeze(p.PID) == nil {
				frozen[p.ID] = true
				news++
			}
		}
		if news == 0 {
			quiet++
			m.Sleep(roundPause)
		} else {
			quiet = 0
		}
	}
	return len(frozen)
}

// KillAll ends every process of the run, and looks again until none is left.
func (m Machine) KillAll() error {
	for round := 0; round < killRounds; round++ {
		left, ok := m.Members()
		if ok && len(left) == 0 {
			return nil
		}
		for _, p := range left {
			if m.Same(p) {
				_ = m.Kill(p.PID)
			}
		}
		m.Sleep(roundPause)
	}
	if left, ok := m.Members(); ok && len(left) == 0 {
		return nil
	}
	return ErrLeft
}
