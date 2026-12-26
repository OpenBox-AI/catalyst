// Package runaway decides when what one agent command started has run away, ends it, and
// decides what the agent may run next. It holds no operating system code: each system brings
// its own process table, signals and storage.
package runaway

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// Proc is one row of the kernel's process table.
type Proc struct {
	// ID names one process for as long as the computer is up; a PID is reused. Parent is the ID
	// of the process that started it, which stays the same after that process exits.
	ID, Parent uint64
	PID, Group int
	// Order grows with every process started: a process started before the run is never in it.
	Order uint64
	Name  string
	// Run is the run marker in its environment, when it can be read.
	Run string
	// App marks a program inside an app that is installed on this computer. What a developer does
	// in an app that an agent opened is the developer's.
	App bool
	// TTY is its controlling terminal, or 0. One that the command did not have belongs to
	// somebody else's window: a tmux pane, a terminal app.
	TTY int
}

type member struct {
	Proc
	copies int // how many programs of the same name are above it, itself included
	alive  bool
}

// Family is every process one command started. A process belongs to it when it carries the
// run's marker, when the process that started it belongs, or when it is in a process group that
// a member leads. Nothing else is proof.
type Family struct {
	root    uint64
	order   uint64
	tty     int
	run     string
	members map[uint64]*member
	// groups are the process groups that a member made. A group is numbered after the process
	// that made it, which may do so at any moment, so each member's number counts from the start.
	groups map[int]bool
	// outside are the apps and terminals that the command opened, and everything they started:
	// never members, whatever marker they carry.
	outside       map[uint64]bool
	outsideGroups map[int]bool
}

// NewFamily starts a family at its first process. run is the marker its processes carry, or "".
func NewFamily(root Proc, run string) *Family {
	f := &Family{root: root.ID, order: root.Order, tty: root.TTY, run: run, members: map[uint64]*member{}, groups: map[int]bool{},
		outside: map[uint64]bool{}, outsideGroups: map[int]bool{}}
	f.add(root)
	return f
}

func (f *Family) add(p Proc) {
	m := &member{Proc: p, alive: true}
	f.members[p.ID] = m
	f.countCopies(m)
	f.groups[p.PID] = true
}

// countCopies counts the ancestors of m with its name.
func (f *Family) countCopies(m *member) {
	m.copies = 1
	for up, i := f.members[m.Parent], 0; up != nil && i < 256; up, i = f.members[up.Parent], i+1 {
		if up.Name == m.Name {
			m.copies = up.copies + 1
			return
		}
	}
}

// Marker is the run marker its processes carry.
func (f *Family) Marker() string { return f.run }

// Claims reports whether a process that is not a member yet is one, or is known to be outside.
func (f *Family) Claims(p Proc) bool {
	return f.members[p.ID] != nil || f.members[p.Parent] != nil || f.groups[p.Group] || f.run != "" && p.Run == f.run ||
		f.outside[p.ID] || f.outside[p.Parent] || f.outsideGroups[p.Group]
}

// foreign reports whether p is the developer's: an app, a terminal of its own, or started by one.
// A terminal that the command made for its own work (script, expect, a test of a shell) is still
// attached to it. One that a tmux server or a terminal app holds is not.
func (f *Family) foreign(p Proc, now map[uint64]Proc) bool {
	return f.outside[p.ID] || f.outside[p.Parent] || f.outsideGroups[p.Group] || p.App || p.TTY != 0 && p.TTY != f.tty && !f.attached(p, now)
}

// attached reports whether an unbroken line of live members leads from p to the command's first
// process.
func (f *Family) attached(p Proc, now map[uint64]Proc) bool {
	for i := 0; i < 256; i++ {
		if p.ID == f.root {
			return true
		}
		up, live := now[p.Parent]
		if !live || f.members[up.ID] == nil {
			return false
		}
		p = up
	}
	return false
}

// leave puts p outside, also when it was taken for a member before it became what it is.
func (f *Family) leave(p Proc) {
	f.outside[p.ID] = true
	if p.PID == p.Group {
		f.outsideGroups[p.Group] = true
	}
	delete(f.members, p.ID)
	delete(f.groups, p.PID)
}

// Observe takes the whole table as it is now and returns the live members.
func (f *Family) Observe(table []Proc) []Proc {
	table = slices.SortedFunc(slices.Values(table), func(a, b Proc) int { return cmp.Compare(a.Order, b.Order) })
	now := make(map[uint64]Proc, len(table))
	for _, p := range table {
		now[p.ID] = p
	}
	// In start order, so whoever started a process was looked at before it.
	for _, p := range table {
		if p.Order > f.order && f.members[p.ID] != nil && f.foreign(p, now) {
			f.leave(p)
		}
	}
	inUse := map[int]bool{}
	for _, m := range f.members {
		m.alive = false
	}
	pids := map[int]bool{}
	for _, p := range table {
		inUse[p.Group] = true
		if m := f.members[p.ID]; m != nil {
			m.alive = true
			renamed := m.Name != p.Name
			m.Proc.Name, m.Proc.Group = p.Name, p.Group
			if renamed {
				f.countCopies(m) // it started another program
			}
			pids[p.PID] = true
		}
	}
	for g := range f.groups {
		if !inUse[g] && !pids[g] {
			delete(f.groups, g) // the number may now be given to a stranger
		}
	}
	for g := range f.outsideGroups {
		if !inUse[g] {
			delete(f.outsideGroups, g)
		}
	}
	for added := true; added; {
		added = false
		for _, p := range table {
			if f.members[p.ID] != nil || p.Order < f.order || f.outside[p.ID] || !f.Claims(p) {
				continue
			}
			if f.foreign(p, now) {
				f.leave(p)
				continue
			}
			f.add(p)
			added = true
		}
	}
	var live []Proc
	for _, p := range table {
		if f.members[p.ID] != nil {
			live = append(live, p)
		}
	}
	return live
}

// Has reports whether the process belongs to the family.
func (f *Family) Has(id uint64) bool { return f.members[id] != nil }

// Size is how many processes the family has ever had.
func (f *Family) Size() int { return len(f.members) }

// top returns the most common program among live, how many of it run, and the longest line of
// copies that started one another.
func (f *Family) top(live []Proc) (name string, count, line int) {
	counts := map[string]int{}
	for _, p := range live {
		counts[p.Name]++
	}
	for n, c := range counts {
		if c > count || c == count && n < name {
			name, count = n, c
		}
	}
	for _, p := range live {
		if m := f.members[p.ID]; p.Name == name && m != nil && m.copies > line {
			line = m.copies
		}
	}
	return name, count, line
}

// Trim forgets exited members that no live one descends from, so a long run that starts
// many short programs does not grow without bound.
func (f *Family) Trim(keep int) {
	if len(f.outside) > keep {
		ids := slices.Sorted(maps.Keys(f.outside))
		for _, id := range ids[:len(ids)/2] { // the oldest
			delete(f.outside, id)
		}
	}
	if len(f.members) <= keep {
		return
	}
	needed := map[uint64]bool{f.root: true}
	for _, m := range f.members {
		if !m.alive {
			continue
		}
		for up, i := m, 0; up != nil && i < 256 && !needed[up.ID]; up, i = f.members[up.Parent], i+1 {
			needed[up.ID] = true
		}
	}
	for id := range f.members {
		if !needed[id] {
			delete(f.members, id)
		}
	}
}

// Reading is what one look at a run measured, beyond its process table.
type Reading struct {
	At       time.Time
	MemMB    float64 // what its processes hold
	WrittenB uint64  // what they have written to disk since the run began
	TotalMB  float64 // the computer's memory
	Critical bool    // the computer is out of memory, by the kernel's own word
	FreeB    uint64  // free disk space where the run works
	// MostMem and MostDisk: no other run holds more memory, or has written more.
	MostMem, MostDisk bool
}
