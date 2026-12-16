// Package capturepause records the time ranges that OpenBox must exclude
// when agents deliver delayed events or OpenBox reads their transcripts.
package capturepause

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

type interval struct {
	Operation string    `json:"operation"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end,omitempty"`
}

type Intervals struct {
	entries []interval
	invalid bool
}

func path(home string) string {
	return filepath.Join(home, "protection-lifecycle", "capture-intervals.json")
}

func Read(home string) Intervals {
	filename := path(home)
	st, err := os.Lstat(filename)
	if errors.Is(err, os.ErrNotExist) {
		return Intervals{}
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 ||
		(runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
		return Intervals{invalid: true}
	}
	raw, err := os.ReadFile(filename)
	var entries []interval
	if err != nil || json.Unmarshal(raw, &entries) != nil {
		return Intervals{invalid: true}
	}
	for i, e := range entries {
		if e.Operation == "" || e.Start.IsZero() || (!e.End.IsZero() && e.End.Before(e.Start)) ||
			(i > 0 && (entries[i-1].End.IsZero() || e.Start.Before(entries[i-1].End))) {
			return Intervals{invalid: true}
		}
	}
	return Intervals{entries: entries}
}

func (p Intervals) HasIntervals() bool { return p.invalid || len(p.entries) != 0 }

func (p Intervals) AllowsTimestamp(raw string) bool {
	if !p.HasIntervals() {
		return true
	}
	at, _ := time.Parse(time.RFC3339Nano, raw)
	return p.Allows(at)
}

// Allows uses the event's own occurrence time. When any pause exists, a
// missing timestamp cannot establish that delayed content is outside a pause.
func (p Intervals) Allows(at time.Time) bool {
	if p.invalid || (len(p.entries) > 0 && at.IsZero()) {
		return false
	}
	for _, e := range p.entries {
		if at.Before(e.Start) {
			break
		}
		if e.End.IsZero() || at.Before(e.End) {
			return false
		}
	}
	return true
}

// Start and Finish run under the lifecycle's exclusive lock. Repeating an
// operation during recovery preserves the original start and finish times.
func Start(home, operation string, at time.Time) error {
	p := Read(home)
	if p.invalid || operation == "" || at.IsZero() {
		return errors.New("invalid capture pause history")
	}
	if len(p.entries) > 0 {
		last := p.entries[len(p.entries)-1]
		if last.Operation == operation {
			return nil
		}
		if last.End.IsZero() || at.Before(last.End) {
			return errors.New("previous capture pause has not finished")
		}
	}
	p.entries = append(p.entries, interval{Operation: operation, Start: at.UTC()})
	return save(home, p.entries)
}

func Finish(home, operation string, at time.Time) error {
	p := Read(home)
	if p.invalid || len(p.entries) == 0 || at.IsZero() {
		return errors.New("invalid capture pause history")
	}
	last := &p.entries[len(p.entries)-1]
	if last.Operation != operation {
		return errors.New("capture pause does not match the recovery operation")
	}
	if !last.End.IsZero() {
		return nil
	}
	if at.Before(last.Start) {
		at = last.Start
	}
	last.End = at.UTC()
	return save(home, p.entries)
}

func save(home string, entries []interval) error {
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return atomicfile.Write(path(home), raw, 0600)
}
