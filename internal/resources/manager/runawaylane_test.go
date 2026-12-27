package manager

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/store"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// madeUp is a computer that exists only in a test: no process is started, read or signalled.
type madeUp struct {
	mu    sync.Mutex
	procs []runaway.Proc
	argv  map[int][]string
	ended []int
	next  int
	now   time.Time
	code  string
}

func (x *madeUp) start(parent runaway.Proc, name string, argv ...string) runaway.Proc {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.next++
	p := runaway.Proc{ID: uint64(x.next), Order: uint64(x.next), PID: 1000 + 4*x.next, Parent: parent.ID, Name: name}
	x.procs, x.argv[p.PID] = append(x.procs, p), argv
	return p
}

func (x *madeUp) has(p runaway.Proc) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.ContainsFunc(x.procs, func(q runaway.Proc) bool { return q.ID == p.ID })
}

func laneOn(t *testing.T, x *madeUp) *RunawayLane {
	t.Helper()
	l := NewRunawayLane(t.TempDir(), "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { l.saver.Close(); _ = l.evlog.(io.Closer).Close() })
	l.now = func() time.Time { return x.now }
	l.readPressure = func() int { return 1 }
	l.readFast = func() sysinfo.MemStats { return sysinfo.MemStats{TotalMB: 16384} }
	g := l.guard
	g.table = func() []runaway.Proc { x.mu.Lock(); defer x.mu.Unlock(); return slices.Clone(x.procs) }
	g.info = func(pid int) (sysinfo.ProcInfo, bool) { return sysinfo.ProcInfo{Argv: x.argv[pid]}, true }
	g.usage = func(int) (float64, uint64, bool) { return 1, 0, true }
	g.id = func(pid int) uint64 {
		x.mu.Lock()
		defer x.mu.Unlock()
		for _, p := range x.procs {
			if p.PID == pid {
				return p.ID
			}
		}
		return 0
	}
	g.path = func(int) string { return "" }
	g.free = func(string) (uint64, bool) { return 1 << 40, true }
	g.pause = func(time.Duration) {}
	g.code = func(string, string, []string, time.Duration) string { return x.code }
	g.exact = nil
	g.signal = func(pid int, sig syscall.Signal) error {
		x.mu.Lock()
		defer x.mu.Unlock()
		if sig == killSignal {
			x.ended = append(x.ended, pid)
			x.procs = slices.DeleteFunc(x.procs, func(p runaway.Proc) bool { return p.PID == pid })
		}
		return nil
	}
	return l
}

// The whole way of one case, for each agent, on the lane that Windows runs.
func TestRunawayLaneFromStopToAnswer(t *testing.T) {
	const cmd = "node flood.js"
	for agent, shell := range map[string][]string{
		"claude": {"bash.exe", "-c", "source snapshot && eval 'node flood.js' < /dev/null"},
		"codex":  {"powershell.exe", "-Command", cmd},
		"muse":   {"cmd.exe", "/c", cmd},
	} {
		t.Run(agent, func(t *testing.T) {
			x := &madeUp{argv: map[int][]string{}, now: time.Now(), code: "c1"}
			l := laneOn(t, x)
			ctx := context.Background()
			editor := x.start(runaway.Proc{}, "code")
			agentProc := x.start(editor, agent)
			server := x.start(agentProc, "node") // the agent's own, from before the command
			under := facts{pid: 1, agentPID: agentProc.PID, agent: agent}
			l.who = func(int) facts { return under }
			call := func(path string, req api.Req) any {
				t.Helper()
				req.Session, req.Agent, req.Via, req.Cwd = "s1", agent, "hook", "/made-up"
				out, err := l.HandleCtx(ctx, path, 1, req)
				if err != nil {
					t.Fatal(path, err)
				}
				return out
			}
			ask := func() *api.TouchResp {
				t.Helper()
				return call("/touch", api.Req{Cmd: cmd, CmdShown: cmd, Gate: true}).(*api.TouchResp)
			}
			run := func(copies int) {
				up := x.start(agentProc, shell[0], shell...)
				for range copies {
					up = x.start(up, "node", "node", "flood.js")
				}
				for range 4 {
					l.lookAtRuns(ctx)
					l.guard.endings.Wait()
					x.now = x.now.Add(600 * time.Millisecond)
				}
			}

			if r := ask(); r.Refuse != "" {
				t.Fatal(r.Refuse)
			}
			run(60)
			if len(x.ended) != 61 || !x.has(editor) || !x.has(agentProc) || !x.has(server) || len(x.procs) != 3 {
				t.Fatalf("ended %d, left %+v", len(x.ended), x.procs)
			}
			notes := call("/inbox", api.Req{}).(*api.InboxResp).Incidents
			if len(notes) != 1 || !strings.HasPrefix(notes[0].Text, "Catalyst stopped `node flood.js` to keep this computer from crashing.") {
				t.Fatalf("the agent is told %+v", notes)
			}
			call("/told", api.Req{IncidentIDs: []string{notes[0].ID}})
			if n := call("/inbox", api.Req{}).(*api.InboxResp).Incidents; len(n) != 0 {
				t.Errorf("told again: %+v", n)
			}
			if r := ask(); !strings.Contains(r.Refuse, "The code has not changed") {
				t.Errorf("an unchanged retry: %+v", r)
			}
			x.code = "c2"
			if r := ask(); r.Refuse != "" || r.RunLimit != 50 {
				t.Errorf("after a change: %+v", r)
			}
			run(60)
			if r := ask(); !strings.Contains(r.Refuse, "only the developer can allow it") {
				t.Errorf("after the second time: %+v", r)
			}

			yes := true
			for who, f := range map[string]facts{"the agent": under, "a terminal": {pid: 1}} {
				l.who = func(int) facts { return f }
				for path, req := range map[string]api.Req{"/incident": {IncidentID: notes[0].ID, Approve: &yes}, "/config": {RunawayStop: new(bool)}} {
					if _, err := l.HandleCtx(ctx, path, 1, req); err == nil {
						t.Errorf("%s may call %s", who, path)
					}
				}
			}
			l.who = func(int) facts { return facts{pid: 1, viaApp: true} }
			if _, err := l.HandleCtx(ctx, "/incident", 1, api.Req{IncidentID: notes[0].ID, Approve: &yes}); err != nil {
				t.Fatal(err)
			}
			out, err := l.HandleCtx(ctx, "/status", 1, api.Req{})
			if st := out.(*api.Status); err != nil || len(st.Incidents) != 1 || st.Incidents[0].State != runaway.Allowed || st.Incidents[0].Agent != agent || !st.Config.RunawayStop {
				t.Errorf("the app is shown %+v, %v", out, err)
			}
			l.persistState(func() {})
			l.saver.Flush()
			if st, _ := store.LoadState(l.dir, x.now); len(st.Incidents) != 1 || st.Incidents[0].Times != 2 {
				t.Errorf("kept %+v", st.Incidents)
			}
		})
	}
}

func TestRunawayLaneTurnedOff(t *testing.T) {
	x := &madeUp{argv: map[int][]string{}, now: time.Now()}
	l := laneOn(t, x)
	l.who = func(int) facts { return facts{pid: 1, viaApp: true} }
	if _, err := l.HandleCtx(context.Background(), "/config", 1, api.Req{RunawayStop: new(bool)}); err != nil {
		t.Fatal(err)
	}
	l.persistState(func() {})
	if cfg, _ := store.LoadConfig(l.dir, 16384); cfg.RunawayStop {
		t.Error("the setting was not kept")
	}
	if _, err := l.HandleCtx(context.Background(), "/acquire", 1, api.Req{}); err == nil {
		t.Error("a request that this lane does not serve was answered")
	}
}

// Where nothing can be frozen, the hook after the command finds the reason from the moment that
// the first process ends.
func TestRunawayLaneRecordsBeforeItEnds(t *testing.T) {
	x := &madeUp{argv: map[int][]string{}, now: time.Now(), code: "c1"}
	l := laneOn(t, x)
	agentProc := x.start(runaway.Proc{}, "claude")
	l.who = func(int) facts { return facts{pid: 1, agentPID: agentProc.PID, agent: "claude"} }
	missing := 0
	kill := l.guard.signal
	l.guard.exact = func(p runaway.Proc) error {
		l.mu.Lock()
		if len(l.st.Incidents) == 0 {
			missing++
		}
		l.mu.Unlock()
		return kill(p.PID, killSignal)
	}
	if _, err := l.HandleCtx(context.Background(), "/touch", 1, api.Req{Session: "s1", Agent: "claude", Via: "hook", Cwd: "/made-up", Cmd: "node flood.js", Gate: true}); err != nil {
		t.Fatal(err)
	}
	up := x.start(agentProc, "bash", "bash", "-c", "eval 'node flood.js'")
	for range 60 {
		up = x.start(up, "node", "node", "flood.js")
	}
	for range 4 {
		l.lookAtRuns(context.Background())
		l.guard.endings.Wait()
		x.now = x.now.Add(600 * time.Millisecond)
	}
	if len(x.ended) != 61 || missing != 0 || len(l.st.Incidents) != 1 || l.st.Incidents[0].Peak != 61 {
		t.Errorf("ended %d, %d of them before the record, incidents %+v", len(x.ended), missing, l.st.Incidents)
	}
}
