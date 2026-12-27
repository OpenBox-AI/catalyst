package sysinfo

import (
	"errors"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

// fakeWindows is a made-up Windows: which process has a PID now, and what is held open.
type fakeWindows struct {
	rows  map[int]WinRow
	other map[int]bool // of another account
	held  map[int]int
	over  map[int]bool // exited, though still listed
	t     *winTable
}

const winStart = winEpoch + 1_000_000

func newFakeWindows() *fakeWindows {
	w := &fakeWindows{rows: map[int]WinRow{}, other: map[int]bool{}, held: map[int]int{}, over: map[int]bool{}}
	w.t = newWinTable(func(pid int) (winPin, bool) {
		r, ok := w.rows[pid]
		if !ok || w.other[pid] {
			return winPin{}, false
		}
		w.held[pid]++
		return winPin{created: r.Created, release: func() { w.held[pid]-- }, exited: func() bool { return w.over[pid] }}, true
	})
	return w
}

func (w *fakeWindows) start(pid, parent int, at uint64, name string) {
	w.rows[pid] = WinRow{PID: pid, PPID: parent, Created: winStart + at, Session: 1, Threads: 1, Name: name}
}

func (w *fakeWindows) look() map[int]runaway.Proc {
	var rows []WinRow
	for _, r := range w.rows {
		rows = append(rows, r)
	}
	out := map[int]runaway.Proc{}
	for _, p := range w.t.look(rows, 1) {
		out[p.PID] = p
	}
	return out
}

func TestWindowsParentIsKeptWhileItsChildLives(t *testing.T) {
	w := newFakeWindows()
	w.start(100, 40, 10, "bash.exe")
	w.start(200, 100, 20, "node.exe")
	first := w.look()
	if first[200].Parent != first[100].ID || first[200].Name != "node" || first[200].Order <= first[100].Order {
		t.Fatalf("child %+v of %+v", first[200], first[100])
	}
	delete(w.rows, 100) // it exits, and is held, so nobody else gets its PID
	if p := w.look()[200]; p.Parent != first[100].ID {
		t.Errorf("the parent was lost when it exited: %+v", p)
	}
	delete(w.rows, 200)
	w.look()
	if w.held[100] != 0 || w.held[200] != 0 || len(w.t.pins) != 0 {
		t.Errorf("still held: %v", w.held)
	}
}

func TestWindowsParentWithoutProof(t *testing.T) {
	for name, make := range map[string]func(w *fakeWindows){
		"its PID went to a younger process": func(w *fakeWindows) { w.start(100, 40, 30, "other.exe") },
		"both started at the same moment":   func(w *fakeWindows) { w.start(100, 40, 20, "other.exe") },
		"it was gone before the first look": func(*fakeWindows) {},
		"it belongs to another account":     func(w *fakeWindows) { w.start(100, 40, 10, "svc.exe"); w.other[100] = true },
	} {
		w := newFakeWindows()
		w.start(200, 100, 20, "node.exe")
		make(w)
		if p, ok := w.look()[200]; !ok || p.Parent != 0 {
			t.Errorf("%s: %+v, listed=%v", name, p, ok)
		}
	}
}

func TestWindowsTableLeavesOut(t *testing.T) {
	w := newFakeWindows()
	w.start(100, 40, 10, "mine.exe")
	w.start(104, 40, 11, "theirs.exe")
	w.other[104] = true
	w.start(108, 40, 12, "elsewhere.exe")
	r := w.rows[108]
	r.Session = 2
	w.rows[108] = r
	w.start(112, 40, 13, "over.exe")
	w.over[112] = true // Windows may list a process that is held after it exited
	w.start(4, 0, 1, "System")
	if got := w.look(); len(got) != 1 || got[100].PID != 100 {
		t.Errorf("table %+v", got)
	}
}

// A process that took over the PID of one in the command is never taken for it or ended for it.
func TestAReusedWindowsPIDIsNotTheCommands(t *testing.T) {
	w := newFakeWindows()
	w.start(100, 40, 10, "bash.exe")
	w.start(200, 100, 20, "node.exe")
	table := w.look()
	f := runaway.NewFamily(table[100], "")
	if live := f.Observe(slicesOf(table)); len(live) != 2 {
		t.Fatalf("live %+v", live)
	}
	old := table[200]
	w.start(200, 40, 50, "winword.exe")
	w.start(204, 200, 60, "helper.exe")
	table = w.look()
	if live := f.Observe(slicesOf(table)); len(live) != 1 || live[0].PID != 100 {
		t.Errorf("the command now has %+v", live)
	}
	if table[200].ID == old.ID {
		t.Error("two processes have one ID")
	}
}

func slicesOf(m map[int]runaway.Proc) []runaway.Proc {
	var out []runaway.Proc
	for _, p := range m {
		out = append(out, p)
	}
	return out
}

// The PID may have gone to a stranger between the look and the end.
func TestWindowsEndsOnlyTheProcessItMeant(t *testing.T) {
	w := newFakeWindows()
	w.start(100, 40, 10, "node.exe")
	meant := w.look()[100].ID
	var ended []uint64
	released := 0
	open := func(pid int) (uint64, func() error, func(), bool) {
		r, ok := w.rows[pid]
		return r.Created, func() error { ended = append(ended, r.Created); return nil }, func() { released++ }, ok
	}
	if err := winEnd(100, meant, open); err != nil || !slices.Equal(ended, []uint64{winStart + 10}) {
		t.Errorf("ended %v, %v", ended, err)
	}
	w.start(100, 40, 50, "winword.exe")
	if err := winEnd(100, meant, open); !errors.Is(err, errGone) || len(ended) != 1 || released != 2 {
		t.Errorf("a stranger: %v, ended %v, released %d", err, ended, released)
	}
	delete(w.rows, 100)
	if err := winEnd(100, meant, open); !errors.Is(err, errGone) || len(ended) != 1 {
		t.Errorf("nobody: %v, ended %v", err, ended)
	}
	w.t.letGo()
	if w.held[100] != 0 {
		t.Errorf("still held: %v", w.held)
	}
}

func TestWindowsCallerTable(t *testing.T) {
	rows := []WinRow{
		{PID: 100, PPID: 40, Created: winStart + 10, Session: 1, Threads: 1},
		{PID: 200, PPID: 100, Created: winStart + 20, Session: 1, Threads: 1},
		{PID: 300, PPID: 200, Created: winStart + 5, Session: 1, Threads: 1}, // older than its "parent"
	}
	files := map[int][2]string{
		100: {`C:\Program Files\nodejs\node.exe`, `"node" "C:\Users\v\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js" --resume`},
		200: {`C:\Users\v\.local\bin\openbox.exe`, `openbox.exe hook claude-code`},
		300: {`C:\Users\v\.codex\Codex.exe`, `codex`},
	}
	procs := winProcs(rows, 1, func(pid int, _ uint64) (string, string, bool) { return files[pid][0], files[pid][1], true })
	if pid, kind := AgentAncestor(procs, 200); pid != 100 || kind != "claude" {
		t.Errorf("the hook runs under %q (%d)", kind, pid)
	}
	if procs[300].PPID != 0 || AgentKind(procs[300]) != "codex" {
		t.Errorf("%+v", procs[300])
	}
}

func TestWindowsPressure(t *testing.T) {
	for _, c := range []struct {
		low          bool
		avail, limit uint64
		want         int
	}{{false, 1, 100, 1}, {true, 50, 100, 2}, {true, 5, 100, 4}, {true, 0, 0, 2}} {
		if got := winPressure(c.low, c.avail, c.limit); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
}
