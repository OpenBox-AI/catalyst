package sysinfo

import (
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

// What Windows says about processes, made into the table that runaway protection reads. No
// system call is made here, so all of it is tested on any system; procs_windows.go asks Windows.
//
// Windows keeps the PID of the process that started another one, also after that one is gone, and
// gives the PID to a new process later. A PID stays taken while somebody holds the process open.
// So each process is held from the first look at it, and a parent counts only while it is held
// and is older than its child. Without that proof a process has no parent, belongs to no command
// and is left running.

// WinRow is one process as Windows lists it.
type WinRow struct {
	PID, PPID int
	Created   uint64 // when it started, in 100 ns steps since 1601
	Session   uint32 // the sign-in session it runs in
	Threads   int
	Name      string
	MemMB     float64 // private memory
	Written   uint64  // bytes written, to anything
}

// winPin is a process that is held open.
type winPin struct {
	created uint64
	exited  func() bool
	release func()
}

type winTable struct {
	mu sync.Mutex
	// hold opens the process that has this PID now. ok is false for one of another account and
	// for one that may not be opened.
	hold func(pid int) (p winPin, ok bool)
	pins map[int]winPin
	// refused are the processes that could not be held, by PID, with their start.
	refused map[int]uint64
	rows    map[int]WinRow
}

// winPinsMax bounds what is held. A process above it is not in the table, so it is left alone.
const winPinsMax = 8192

func newWinTable(hold func(int) (winPin, bool)) *winTable {
	return &winTable{hold: hold, pins: map[int]winPin{}, refused: map[int]uint64{}, rows: map[int]WinRow{}}
}

// winEpoch is 1 January 2020 in Windows time.
const winEpoch = 132223104000000000

// winID names one process: its start, then its PID. IDs grow in the order that processes start.
func winID(created uint64, pid int) uint64 {
	if created <= winEpoch {
		return 0
	}
	return (created-winEpoch)<<10 | uint64(pid>>2)&(1<<10-1) // a PID is a multiple of 4
}

// winTime is a start in Windows time as a time.
func winTime(created uint64) time.Time {
	if created <= winEpoch {
		return time.Time{}
	}
	d := created - winEpoch
	return time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(d) * 100)
}

// look takes one listing and returns this account's processes in one sign-in session.
func (t *winTable) look(rows []WinRow, session uint32) []runaway.Proc {
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.rows)
	listed := map[int]bool{}
	for _, r := range rows {
		if r.PID <= 4 || r.Session != session || r.Threads == 0 || winID(r.Created, r.PID) == 0 {
			continue
		}
		listed[r.PID] = true
		p, held := t.pins[r.PID]
		if held && p.created != r.Created {
			p.release()
			delete(t.pins, r.PID)
			held = false
		}
		if !held {
			if t.refused[r.PID] == r.Created || len(t.pins) >= winPinsMax {
				continue
			}
			var ok bool
			if p, ok = t.hold(r.PID); !ok {
				t.refused[r.PID] = r.Created
				continue
			}
			if p.created != r.Created {
				p.release() // the PID went to another process since the listing
				continue
			}
			t.pins[r.PID] = p
		}
		if p.exited() {
			continue // held, but over
		}
		t.rows[r.PID] = r
	}
	out := make([]runaway.Proc, 0, len(t.rows))
	needed := map[int]bool{}
	for _, r := range rows { // in the order given
		if live, ok := t.rows[r.PID]; !ok || live.Created != r.Created {
			continue
		}
		id := winID(r.Created, r.PID)
		proc := runaway.Proc{ID: id, PID: r.PID, Order: id, Name: strings.TrimSuffix(strings.ToLower(r.Name), ".exe")}
		if up, ok := t.pins[r.PPID]; ok && up.created < r.Created {
			proc.Parent = winID(up.created, r.PPID)
			needed[r.PPID] = true
		}
		out = append(out, proc)
	}
	for pid, p := range t.pins {
		if _, live := t.rows[pid]; !live && !needed[pid] {
			p.release()
			delete(t.pins, pid)
		}
	}
	for pid := range t.refused {
		if !listed[pid] {
			delete(t.refused, pid)
		}
	}
	return out
}

// letGo releases every process: nothing is watched any more.
func (t *winTable) letGo() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, p := range t.pins {
		p.release()
	}
	clear(t.pins)
	clear(t.refused)
	clear(t.rows)
}

// usage is what the last listing said about a process.
func (t *winTable) usage(pid int) (memMB float64, written uint64, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.rows[pid]
	return r.MemMB, r.Written, ok
}

var errGone = errors.New("that process is gone, or may not be ended")

// winEnd ends the process that has this ID. The PID may belong to another process by now, so the
// start is compared on the very handle that is used: while it is open the PID cannot change hands.
func winEnd(pid int, id uint64, open func(pid int) (created uint64, end func() error, release func(), ok bool)) error {
	created, end, release, ok := open(pid)
	if !ok {
		return errGone
	}
	defer release()
	if id == 0 || winID(created, pid) != id {
		return errGone
	}
	return end()
}

// winProcs is a listing as the table that says who a caller is. detail reads a program's path and
// command line, and says ok only for a process of this account that started at created.
func winProcs(rows []WinRow, session uint32, detail func(pid int, created uint64) (path, cmdline string, ok bool)) map[int]*Proc {
	started := map[int]uint64{}
	for _, r := range rows {
		started[r.PID] = r.Created
	}
	out := map[int]*Proc{}
	for _, r := range rows {
		if r.PID <= 4 || r.Session != session || r.Threads == 0 {
			continue
		}
		file, line, ok := detail(r.PID, r.Created)
		if !ok {
			continue
		}
		p := &Proc{PID: r.PID, RSSMB: r.MemMB, Path: file, Start: winTime(r.Created)}
		if up, ok := started[r.PPID]; ok && up < r.Created {
			p.PPID = r.PPID
		}
		p.Exe, p.Args = winAgentView(file, SplitWindowsCommand(line))
		out[r.PID] = p
	}
	return out
}

// winAgentView writes a program and its arguments the way AgentKind reads them: with forward
// slashes and without .exe. An agent that npm installed runs as a script of node or bun, and is
// named by that script.
func winAgentView(file string, argv []string) (exe, args string) {
	slashes := func(s string) string { return strings.ReplaceAll(s, `\`, "/") }
	exe = strings.TrimSuffix(strings.ToLower(slashes(file)), ".exe")
	words := []string{path.Base(exe)}
	if len(argv) > 1 {
		script := strings.ToLower(slashes(argv[1]))
		if words[0] == "node" || words[0] == "bun" {
			for pkg, name := range map[string]string{"/@anthropic-ai/claude-code/": "claude", "/@openai/codex/": "codex"} {
				if strings.Contains(script, pkg) {
					exe, words[0] = name, name
				}
			}
		}
		for _, a := range argv[1:] {
			words = append(words, slashes(a))
		}
	}
	return exe, strings.Join(words, " ")
}

// winPressure is the kernel's verdict in the terms of MemStats: critical only when Windows itself
// reports low memory and less than a tenth of what it can promise to programs is left. Either
// alone also happens on a healthy computer.
func winPressure(low bool, availCommit, limitCommit uint64) int {
	switch {
	case low && limitCommit > 0 && availCommit < limitCommit/10:
		return 4
	case low:
		return 2
	}
	return 1
}
