package runaway

import "time"

// Why a run was ended.
const (
	Processes = "processes"
	Memory    = "memory"
	Disk      = "disk"
)

// Limits are what the judge compares a run with.
type Limits struct {
	Processes int // how many processes the run may add
	// NoResource leaves memory and disk alone: the developer allowed this run.
	NoResource bool
}

const (
	// A run at this share of its process limit is judged. The limit itself refuses more, so a
	// flood would otherwise sit just below it.
	processShare = 0.75
	// steady is how many looks in a row must agree, and steadyFor over how long: a look or two
	// can catch a build at its peak.
	steady    = 2
	steadyFor = 500 * time.Millisecond
	// A program that keeps starting copies of itself is caught before it reaches the limit: this
	// many live copies, in a line at least this long. Nested makes and shells stay well below.
	// The longer the line, the fewer copies are needed: nothing ordinary starts itself twelve deep.
	copiesMin, copyLine  = 40, 8
	copiesLong, longLine = 24, 12

	memoryShare = 0.25 // of the computer's memory, held by the run
	memoryGrow  = 0.03 // of the computer's memory, gained within growWindow
	growWindow  = 10 * time.Second

	diskFloorB = 2 << 30 // free space below this is nearly gone
	diskWroteB = 2 << 30 // and the run wrote at least this much
)

// Finding is what the judge measured when it decided.
type Finding struct {
	Why     string        `json:"why"`
	Program string        `json:"program,omitempty"`
	Count   int           `json:"count"`          // live processes
	Copies  int           `json:"copies"`         // of them, Program's
	Line    int           `json:"line,omitempty"` // copies that started one another
	Took    time.Duration `json:"took"`           // from a tenth of the peak to the decision
	MemMB   float64       `json:"mem_mb,omitempty"`
	GrewMB  float64       `json:"grew_mb,omitempty"`
	WroteB  uint64        `json:"wrote_b,omitempty"`
	FreeB   uint64        `json:"free_b,omitempty"`
}

type look struct {
	at    time.Time
	procs int
	mem   float64
}

// lasting is since when, and in how many looks, a run has been over one limit.
type lasting struct {
	since time.Time
	looks int
}

// Judge watches one run.
type Judge struct {
	looks  []look
	over   map[string]*lasting
	Peak   int
	PeakMB float64
}

// Look judges one reading. It returns nil while the run is fine.
func (j *Judge) Look(f *Family, live []Proc, r Reading, lim Limits) *Finding {
	if j.over == nil {
		j.over = map[string]*lasting{}
	}
	j.Peak, j.PeakMB = max(j.Peak, len(live)), max(j.PeakMB, r.MemMB)
	name, copies, line := f.top(live)
	j.looks = append(j.looks, look{r.At, len(live), r.MemMB})
	for len(j.looks) > 2 && r.At.Sub(j.looks[1].at) >= growWindow {
		j.looks = j.looks[1:]
	}
	grew := r.MemMB - j.looks[0].mem

	why := ""
	switch {
	case lim.Processes > 0 && float64(len(live)) >= processShare*float64(lim.Processes),
		copies >= copiesMin && line >= copyLine, copies >= copiesLong && line >= longLine:
		why = Processes
	case lim.NoResource:
	case r.Critical && r.MostMem && r.MemMB >= memoryShare*r.TotalMB && grew >= memoryGrow*r.TotalMB:
		why = Memory
	case r.FreeB < diskFloorB && r.MostDisk && r.WrittenB >= diskWroteB:
		why = Disk
	}
	for k := range j.over {
		if k != why {
			delete(j.over, k)
		}
	}
	if why == "" {
		return nil
	}
	o := j.over[why]
	if o == nil {
		o = &lasting{since: r.At}
		j.over[why] = o
	}
	if o.looks++; o.looks < steady || r.At.Sub(o.since) < steadyFor {
		return nil
	}
	return &Finding{Why: why, Program: name, Count: len(live), Copies: copies, Line: line, Took: j.took(len(live), r.At),
		MemMB: r.MemMB, GrewMB: grew, WroteB: r.WrittenB, FreeB: r.FreeB}
}

// took is how long the run needed to grow from a tenth of n processes to n, within the looks kept.
func (j *Judge) took(n int, now time.Time) time.Duration {
	from := j.looks[0].at
	for _, l := range j.looks {
		if l.procs*10 <= n {
			from = l.at
		}
	}
	return now.Sub(from)
}
