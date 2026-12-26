//go:build darwin || linux

package manager

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/commands"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// mark is an argument no other process on the computer has, to count what a test started.
func mark(t *testing.T) string { return fmt.Sprintf("20.%d%d", os.Getpid(), time.Now().UnixNano()%1e6) }

func alive(mark string) int {
	n := 0
	for _, p := range sysinfo.KernelTable() {
		if info, ok := sysinfo.ReadProcInfo(p.PID); ok && len(info.Argv) == 2 && info.Argv[1] == mark {
			n++
		}
	}
	return n
}

// guarded is a manager that watches the commands of an agent, which this test process plays.
func guarded(t *testing.T) (*Manager, api.Caller) {
	t.Helper()
	m, _ := newTest(t, 8)
	m.now = time.Now
	m.cfg.RunProcesses, m.cfg.TrialProcesses = 80, 40
	m.guard.code = func(string, string, []string, time.Duration) string { return "c1" }
	m.readPressure = func() int { return 1 }
	ctx, cancel := context.WithCancel(context.Background())
	m.startWatch(ctx)
	t.Cleanup(func() { cancel(); m.stopWatch() })
	return m, api.Caller{Agent: "claude", Session: "s1", AgentPID: os.Getpid()}
}

func touch(t *testing.T, m *Manager, c api.Caller, cmd, code string) *api.TouchResp {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	out, _, err := m.touchCmd(c, api.Req{Cmd: cmd, CmdShown: cmd, Cwd: "/tmp", Gate: true, Code: code})
	if err != nil {
		t.Fatal(err)
	}
	return out.(*api.TouchResp)
}

// shell runs cmd as an agent does, in a shell of its own group, under a process limit of the
// test's own that holds whatever the code under test does.
func shell(t *testing.T, cmd string, env ...string) *exec.Cmd {
	t.Helper()
	limit := len(sysinfo.KernelTable()) + 150
	if sysinfo.KernelTable()[0].Parent == 0 && limit < 1500 {
		limit += 1000 // Linux counts threads
	}
	c := exec.Command("/bin/bash", "-c", fmt.Sprintf("ulimit -u %d; exec /bin/bash -c \"$0\"", limit), cmd)
	c.Env = append(os.Environ(), env...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); _ = c.Wait() })
	return c
}

func until(d time.Duration, ok func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

func incidents(m *Manager) []runaway.Incident {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []runaway.Incident
	for _, i := range m.st.Incidents {
		out = append(out, *i)
	}
	return out
}

// The shell of the last case lives 50 ms after it has put everything in the background. One that
// lives only a few can be missed while the computer is busy: the ADR names that gap.
//
// Real floods of Apple's own programs, whose marker macOS hides: each ends within five seconds
// of its start and leaves nothing, and what the agent started otherwise goes on.
func TestARunawayCommandIsEnded(t *testing.T) {
	for name, flood := range map[string]string{
		"children of a shell that stays":    `for i in $(seq 90); do /bin/sleep MARK & done; wait`,
		"children of short-lived shells":    `for i in $(seq 90); do /bin/bash -c "/bin/sleep MARK & exit 0"; done; /bin/sleep 15`,
		"left behind by a shell that exits": `f() { if [ $1 -gt 0 ]; then ( /bin/sleep MARK & f $(($1-1)) ) & fi; }; f 90; /bin/sleep 0.05; exit 0`,
	} {
		t.Run(name, func(t *testing.T) {
			m, c := guarded(t)
			tag, other := mark(t), mark(t)+"1"
			bystander := exec.Command("/bin/sleep", other)
			if err := bystander.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = bystander.Process.Kill(); _ = bystander.Wait() }()
			cmd := strings.ReplaceAll(flood, "MARK", tag)
			if r := touch(t, m, c, cmd, ""); r.Refuse != "" {
				t.Fatal(r.Refuse)
			}
			var env []string
			if runtime.GOOS == "linux" && !strings.HasSuffix(name, "that stays") {
				// Linux does not tell the lane when an agent starts a process, so this shell can be gone,
				// or be running its last program in its own place, before the lane looks. The marker that
				// Claude Code's shells carry stands in for it.
				env = []string{sysinfo.RunEnv + "=" + model.RunMarker(c.Session, 1)}
			}
			start := time.Now()
			shell(t, cmd, env...)
			if !until(8*time.Second, func() bool { return len(incidents(m)) == 1 && alive(tag) == 0 }) {
				t.Fatalf("after %v: %d alive, incidents %+v", time.Since(start), alive(tag), incidents(m))
			}
			t.Logf("ended after %v", time.Since(start).Round(10*time.Millisecond))
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("took %v", d)
			}
			i := incidents(m)[0]
			if i.Why != runaway.Processes || i.Program != "sleep" || i.Peak < 60 || i.State != runaway.Waiting {
				t.Errorf("incident %+v", i)
			}
			if alive(other) != 1 {
				t.Error("a process that the command did not start was ended")
			}
		})
	}
}

func TestOrdinaryCommandsRunOn(t *testing.T) {
	m, c := guarded(t)
	tag := mark(t)
	cmd := `for i in $(seq 30); do /bin/sleep ` + tag + ` & done; wait`
	touch(t, m, c, cmd, "")
	shell(t, cmd)
	time.Sleep(2500 * time.Millisecond)
	if n := alive(tag); n != 30 || len(incidents(m)) != 0 {
		t.Errorf("%d of 30 alive, incidents %+v", n, incidents(m))
	}
}

// Turned off, or with everything let through, nothing is ended and nothing refused.
func TestProtectionTurnedOff(t *testing.T) {
	for _, bypass := range []bool{false, true} {
		m, c := guarded(t)
		m.mu.Lock()
		if bypass {
			u := time.Now().Add(time.Hour)
			m.st.BypassUntil = &u
		} else {
			m.cfg.RunawayStop = false
		}
		m.mu.Unlock()
		m.guard.nudge()
		tag := mark(t)
		cmd := `for i in $(seq 90); do /bin/sleep ` + tag + ` & done; wait`
		touch(t, m, c, cmd, "")
		shell(t, cmd)
		time.Sleep(1500 * time.Millisecond)
		if n := alive(tag); n < 80 || len(incidents(m)) != 0 {
			t.Errorf("bypass=%v: %d alive, incidents %+v", bypass, n, incidents(m))
		}
	}
}

// From the first runaway to the developer's one answer.
func TestRunawayRetries(t *testing.T) {
	m, c := guarded(t)
	tag := mark(t)
	flood := func(cmd string) {
		t.Helper()
		before := incidents(m)
		shell(t, cmd)
		if !until(6*time.Second, func() bool {
			now := incidents(m)
			return alive(tag) == 0 && len(now) > 0 && (len(before) == 0 || now[0].Times > before[0].Times)
		}) {
			t.Fatalf("not ended: %+v", incidents(m))
		}
	}
	cmd := `for i in $(seq 70); do /bin/sleep ` + tag + ` & done; wait`
	touch(t, m, c, cmd, "")
	flood(cmd)

	c2 := api.Caller{Agent: "codex", Session: "s2", AgentPID: os.Getpid()}
	if r := touch(t, m, c2, cmd, "c1"); r.Refuse == "" {
		t.Fatal("another agent ran the unchanged command again")
	}
	if r := touch(t, m, c2, "ls -la", ""); r.Refuse != "" || r.RunLimit != 0 {
		t.Errorf("an ordinary command: %+v", r)
	}
	if r := touch(t, m, c2, cmd, "c2"); r.Refuse != "" || r.RunLimit != 40 {
		t.Fatalf("after a change: %+v", r)
	}
	flood(cmd) // the change did not help

	if r := touch(t, m, c2, cmd, "c3"); !strings.Contains(r.Refuse, "only the developer") {
		t.Errorf("after the second runaway: %+v", r)
	}
	id := incidents(m)[0].ID
	yes := true
	m.mu.Lock()
	_, _, err := m.answerIncident(c2, api.Req{IncidentID: id, Approve: &yes})
	m.mu.Unlock()
	if err == nil {
		t.Fatal("an agent allowed its own run")
	}
	m.mu.Lock()
	_, _, err = m.answerIncident(you, api.Req{IncidentID: id, Approve: &yes})
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	small := `for i in $(seq 70); do /bin/sleep ` + tag + ` & done; wait`
	if r := touch(t, m, c2, small, "c3"); r.Refuse != "" || r.RunLimit != 160 {
		t.Fatalf("the allowed run: %+v", r)
	}
	sh := shell(t, small)
	time.Sleep(1500 * time.Millisecond)
	if n := alive(tag); n < 60 {
		t.Errorf("the run that the developer allowed was ended: %d alive", n)
	}
	_ = syscall.Kill(-sh.Process.Pid, syscall.SIGKILL)
	if !until(3*time.Second, func() bool { return incidents(m)[0].State == runaway.Resolved }) {
		t.Errorf("a run within its limits left it %s", incidents(m)[0].State)
	}
}

// A message counts as told only when the hook says it wrote it.
func TestIncidentIsToldOnce(t *testing.T) {
	m, _ := newTest(t, 8)
	c := agent("s1")
	m.st.Incidents, _, _ = runaway.Record(nil, &runaway.Incident{ID: "i1", Session: "s1", Command: "x", Runs: []string{"k"}, Finding: runaway.Finding{Why: runaway.Processes}}, m.now())
	ask := func(c api.Caller) int {
		out, _, _ := m.inbox(c, api.Req{})
		return len(out.(*api.InboxResp).Incidents)
	}
	if ask(c) != 1 || ask(c) != 1 || ask(agent("s2")) != 0 {
		t.Fatal("the message was not kept for its session until it was written")
	}
	_, _, _ = m.told(agent("s2"), api.Req{IncidentIDs: []string{"i1"}})
	if ask(c) != 1 {
		t.Error("another session took the message")
	}
	_, _, _ = m.told(c, api.Req{IncidentIDs: []string{"i1"}})
	if ask(c) != 0 {
		t.Error("the message is given twice")
	}
}

// Turning the protection off is the developer's, and both that and the limit survive a restart.
func TestRunawaySettingIsKept(t *testing.T) {
	dir := t.TempDir()
	m := New(Options{Dir: dir})
	off := false
	if _, _, err := m.setConfig(agent("a"), api.Req{RunawayStop: &off}); err == nil {
		t.Fatal("an agent turned the protection off")
	}
	if _, _, err := m.setConfig(terminal, api.Req{RunawayStop: &off}); err == nil {
		t.Fatal("a terminal turned it off without the app")
	}
	m.publishLimit()
	limit := func() string {
		b, _ := os.ReadFile(filepath.Join(dir, model.RunLimitDir, model.RunLimitFile))
		return strings.TrimSpace(string(b))
	}
	if limit() != "200" {
		t.Errorf("published limit %q", limit())
	}
	if _, _, err := m.setConfig(you, api.Req{RunawayStop: &off}); err != nil {
		t.Fatal(err)
	}
	m.publishLimit()
	if limit() != "0" {
		t.Errorf("published limit %q after it was turned off", limit())
	}
	m.Close()
	m = New(Options{Dir: dir})
	defer m.Close()
	if m.cfg.RunawayStop {
		t.Error("the setting was lost with the restart")
	}
}

func TestRunsCommandReadsHowEachAgentStartsAShell(t *testing.T) {
	cmd := "echo \"it's\" && bash ./shard.sh"
	for name, argv := range map[string][]string{
		"claude": {"/bin/zsh", "-c", `source /x/snapshot.sh 2>/dev/null || true && eval 'echo "it'"'"'s" && bash ./shard.sh' < /dev/null && pwd -P >| /tmp/claude-1-cwd`},
		"codex":  {"/bin/zsh", "-lc", cmd},
		"boxed":  {"/usr/bin/sandbox-exec", "-p", "(version 1)", "--", "/bin/zsh", "-lc", cmd},
	} {
		if !runsCommand(argv, cmd) {
			t.Errorf("%s: its shell is not recognised", name)
		}
	}
	for _, argv := range [][]string{{"/bin/sh", "-c", "openbox hook claude-code PreToolUse"}, {"ls"}, nil} {
		if runsCommand(argv, "ls") || runsCommand(argv, cmd) {
			t.Errorf("%v is taken for the command", argv)
		}
	}
}

// Memory and disk: real processes with simulated readings, since no test may use this computer up.
// The run that is the main cause is ended, and one beside it goes on.
func TestTheMainCauseOfPressureIsEnded(t *testing.T) {
	for _, why := range []string{runaway.Memory, runaway.Disk} {
		t.Run(why, func(t *testing.T) {
			m, c := guarded(t)
			hog, other := mark(t), mark(t)+"2"
			start := time.Now()
			g := m.guard
			g.mu.Lock()
			g.usage = func(pid int) (float64, uint64, bool) {
				info, _ := sysinfo.ReadProcInfo(pid)
				if len(info.Argv) != 2 || info.Argv[1] != hog {
					return 10, 1 << 20, true
				}
				s := time.Since(start).Seconds()
				if why == runaway.Memory {
					return 4000 + 1000*s, 0, true
				}
				return 10, uint64(3+s) << 30, true
			}
			if why == runaway.Disk {
				g.free = func(string) (uint64, bool) { return 1 << 30, true }
			}
			g.mu.Unlock()
			m.mu.Lock()
			if why == runaway.Memory {
				m.readPressure = func() int { return 4 }
			}
			m.mu.Unlock()
			for _, tag := range []string{hog, other} {
				cmd := "/bin/sleep " + tag + "; true"
				touch(t, m, c, cmd, "")
				shell(t, cmd)
			}
			if !until(6*time.Second, func() bool { return len(incidents(m)) == 1 && alive(hog) == 0 }) {
				t.Fatalf("not ended: %+v", incidents(m))
			}
			if i := incidents(m)[0]; i.Why != why || !strings.Contains(i.Command, hog) {
				t.Errorf("incident %+v", i)
			}
			if alive(other) != 1 {
				t.Error("a run that is not the cause was ended")
			}
		})
	}
}

// A command whose programs show their marker is one run, however many it starts, also when the
// lane starts after it.
func TestMarkedProgramsAreOneRun(t *testing.T) {
	m, c := guarded(t)
	g := m.guard
	cmd := `export OPENBOX_RUN=s1.$$; for i in 1 2 3 4 5 6; do OPENBOX_TEST_WAIT=1 "` + os.Args[0] + `" -test.run=TestHelperWaits & done; wait`
	touch(t, m, c, cmd, "")
	shell(t, cmd)
	count := func(g *guard) (runs, live int) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, r := range g.runs {
			live += r.live
		}
		return len(g.runs), live
	}
	if !until(8*time.Second, func() bool { _, live := count(g); return live >= 7 }) {
		runs, live := count(g)
		t.Fatalf("%d runs with %d processes", runs, live)
	}
	time.Sleep(300 * time.Millisecond)
	if runs, live := count(g); runs != 1 || live != 7 {
		t.Errorf("%d runs with %d processes, want one with 7", runs, live)
	}
	late, _ := newTest(t, 8)
	late.guard.adoptMarked(time.Now())
	late.guard.look(runaway.Reading{At: time.Now()}, time.Now())
	mine := 0
	for _, r := range late.guard.runs {
		if strings.HasPrefix(r.family.Marker(), "s1.") {
			mine++
		}
	}
	if mine != 1 {
		t.Errorf("a lane that started later sees %d runs, want one", mine)
	}
}

func TestHelperWaits(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_WAIT") == "" {
		t.Skip("a helper")
	}
	time.Sleep(6 * time.Second)
}

// machine is a computer that only the test sees.
type machine struct {
	mu     sync.Mutex
	next   uint64
	procs  map[uint64]runaway.Proc
	argv   map[int][]string
	run    map[int]string // the marker each one shows
	stuck  int            // so many kills do nothing
	blind  int            // so many reads fail
	frozen map[int]time.Time
	dead   map[int]time.Time
}

func simulate(m *Manager) *machine {
	x := &machine{procs: map[uint64]runaway.Proc{}, argv: map[int][]string{}, run: map[int]string{}, frozen: map[int]time.Time{}, dead: map[int]time.Time{}}
	x.start(runaway.Proc{}, "claude") // PID 101
	g := m.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	g.table = func() []runaway.Proc {
		x.mu.Lock()
		defer x.mu.Unlock()
		if len(x.frozen) > 0 && x.blind > 0 {
			x.blind--
			return nil
		}
		var out []runaway.Proc
		for _, p := range x.procs {
			out = append(out, p)
		}
		return out
	}
	g.info = func(pid int) (sysinfo.ProcInfo, bool) {
		x.mu.Lock()
		defer x.mu.Unlock()
		return sysinfo.ProcInfo{Argv: append([]string{"x"}, x.argv[pid]...), Run: x.run[pid]}, true
	}
	g.retry = 10 * time.Millisecond
	g.path = func(pid int) string {
		x.mu.Lock()
		defer x.mu.Unlock()
		if p := x.procs[uint64(pid-100)]; p.App {
			return "/Applications/Editor.app/Contents/MacOS/Editor"
		}
		return "/x"
	}
	g.usage = func(int) (float64, uint64, bool) { return 1, 0, true }
	g.id = func(pid int) uint64 { return uint64(pid - 100) }
	g.signal = func(pid int, sig syscall.Signal) error {
		x.mu.Lock()
		defer x.mu.Unlock()
		if sig == syscall.SIGSTOP {
			x.frozen[pid] = time.Now()
		} else if x.stuck > 0 {
			x.stuck--
		} else {
			delete(x.procs, uint64(pid-100))
			x.dead[pid] = time.Now()
		}
		return nil
	}
	return x
}

func (x *machine) start(parent runaway.Proc, name string, argv ...string) runaway.Proc {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.next++
	p := runaway.Proc{ID: x.next, Order: x.next, PID: int(x.next) + 100, Parent: parent.ID, Group: int(x.next) + 100, Name: name}
	x.procs[p.ID], x.argv[p.PID] = p, argv
	return p
}

func (x *machine) left() (n int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.procs) - 1 // but the agent
}

func (x *machine) flood(t *testing.T, m *Manager, cmd string) {
	t.Helper()
	touch(t, m, api.Caller{Agent: "claude", Session: "s1", AgentPID: 101}, cmd, "")
	x.mu.Lock()
	agent := x.procs[1]
	x.mu.Unlock()
	root := x.start(agent, "zsh", "-c", cmd)
	for i := 0; i < 79; i++ {
		x.start(root, "worker"+cmd[len(cmd)-1:])
	}
}

// What does not end at once, or cannot be seen for a while, is not given up on: nothing stays
// frozen, and it is still one incident.
func TestEndingIsTriedUntilItIsDone(t *testing.T) {
	for name, set := range map[string]func(*machine){
		"kills that do nothing at first": func(x *machine) { x.stuck = 80 * 45 },
		"a table that cannot be read":    func(x *machine) { x.blind = 120 },
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := guarded(t)
			x := simulate(m)
			m.guard.pause = func(time.Duration) { time.Sleep(time.Millisecond) }
			set(x)
			x.flood(t, m, "bash flood-a")
			if !until(8*time.Second, func() bool { return x.left() == 0 }) {
				t.Fatalf("%d processes left", x.left())
			}
			if !until(2*time.Second, func() bool { i := incidents(m); return len(i) == 1 && !i[0].Left && i[0].Code == "c1" }) {
				t.Errorf("incidents %+v", incidents(m))
			}
			if i := incidents(m)[0]; i.Times != 1 {
				t.Errorf("one runaway counts %d times", i.Times)
			}
		})
	}
}

// Two floods at once: neither waits for the other, nor for its project's code to be read.
func TestFloodsAreEndedTogether(t *testing.T) {
	m, _ := guarded(t)
	x := simulate(m)
	m.guard.mu.Lock()
	m.guard.code = func(string, string, []string, time.Duration) string { time.Sleep(3 * time.Second); return "c1" }
	m.guard.mu.Unlock()
	start := time.Now()
	x.flood(t, m, "bash flood-a")
	x.flood(t, m, "bash flood-b")
	if !until(2500*time.Millisecond, func() bool { return x.left() == 0 }) {
		t.Errorf("%d processes left after %v", x.left(), time.Since(start))
	}
	if n := len(incidents(m)); n != 2 {
		t.Errorf("%d incidents, want 2", n)
	}
}

// A lane that is told to stop while it ends a run finishes that first.
func TestStoppingTheLaneLeavesNothingFrozen(t *testing.T) {
	m, _ := newTest(t, 8)
	m.now = time.Now
	m.cfg.RunProcesses = 80
	m.readPressure = func() int { return 1 }
	x := simulate(m)
	m.guard.code = func(string, string, []string, time.Duration) string { return "c1" }
	ctx, cancel := context.WithCancel(context.Background())
	m.startWatch(ctx)
	x.flood(t, m, "bash flood-a")
	until(8*time.Second, func() bool { x.mu.Lock(); defer x.mu.Unlock(); return len(x.frozen) > 0 })
	cancel()
	m.stopWatch()
	if x.left() != 0 || len(incidents(m)) != 1 {
		t.Errorf("%d processes left, incidents %+v", x.left(), incidents(m))
	}
}

// What a command left running is not watched for ever: once its agent is gone and it has been
// still for a while, the developer may be using it.
func TestAnOldServerIsNotWatchedForEver(t *testing.T) {
	m, clock := newTest(t, 8)
	m.cfg.RunProcesses = 80
	x := simulate(m)
	touch(t, m, api.Caller{Agent: "claude", Session: "s1", AgentPID: 101}, "bash serve.sh", "")
	x.mu.Lock()
	agent := x.procs[1]
	x.mu.Unlock()
	server := x.start(agent, "zsh", "-c", "bash serve.sh")
	look := func() int {
		clock.Add(time.Second)
		m.guard.look(runaway.Reading{At: clock.Now()}, clock.Now())
		return len(m.guard.runs)
	}
	look()
	look() // it settles
	clock.Add(time.Hour)
	if look() != 1 {
		t.Fatal("not watched while its agent lives")
	}
	x.mu.Lock()
	delete(x.procs, agent.ID)
	x.mu.Unlock()
	if look() != 0 {
		t.Error("still watched")
	}
	for i := 0; i < 90; i++ {
		x.start(server, "job")
	}
	look()
	clock.Add(time.Second)
	if look() != 0 || x.left() < 90 {
		t.Error("taken up again")
	}
}

func TestInstalledAppsAndTheirHelpers(t *testing.T) {
	for path, want := range map[string]bool{
		"/Applications/Visual Studio Code.app/Contents/MacOS/Code":                                            true,
		"/Applications/Visual Studio Code.app/Contents/Frameworks/Code Helper.app/Contents/MacOS/Code Helper": true,
		"/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal":                                 true,
		"/Applications/ChatGPT.app/Contents/Resources/codex":                                                  false,
		"/Users/you/src/app/node_modules/electron/dist/Electron.app/Contents/MacOS/Electron":                  false,
		"/opt/homebrew/bin/python3":                                            false,
		"/Applications/Xcode.app/Contents/MacOS/Xcode":                         true,
		"/Applications/Xcode.app/Contents/Developer/usr/bin/gnumake":           false,
		"/Applications/Android Studio.app/Contents/jbr/Contents/Home/bin/java": false,
		"/Applications/Codex.app/Contents/Resources/node":                      false,
	} {
		if got := installedApp(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

// An editor that an agent opened stays the developer's after the command that opened it is over,
// and after a restart of the lane, though all it starts carries the command's marker.
func TestAnOpenedEditorStaysTheDevelopers(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		m, clock := newTest(t, 8)
		m.cfg.RunProcesses = 80
		x := simulate(m)
		c := api.Caller{Agent: "claude", Session: "s1", AgentPID: 101}
		look := func(m *Manager) (verdicts int) {
			for i := 0; i < 3; i++ {
				clock.Add(time.Second)
				v, _, _ := m.guard.look(runaway.Reading{At: clock.Now()}, clock.Now())
				verdicts += len(v)
			}
			return verdicts
		}
		touch(t, m, c, "code .", "")
		agent := x.procs[1]
		root := x.start(agent, "zsh", "-c", "code .")
		marker := model.RunMarker("s1", root.PID)
		editor := x.start(root, "Editor")
		x.mu.Lock()
		editor.App = true
		x.procs[editor.ID], x.run[editor.PID] = editor, marker
		x.mu.Unlock()
		look(m)
		x.mu.Lock()
		delete(x.procs, root.ID)
		x.mu.Unlock()
		look(m)
		if restarted {
			m, _ = newTest(t, 8)
			m.cfg.RunProcesses = 80
			old := x
			x2 := simulate(m)
			x2.procs, x2.argv, x2.run, x2.next = old.procs, old.argv, old.run, old.next
			x = x2
		} else {
			touch(t, m, c, "ls -la", "") // wakes the watch
		}
		server := x.start(editor, "node")
		x.mu.Lock()
		x.run[server.PID] = marker
		x.mu.Unlock()
		for i := 0; i < 160; i++ {
			p := x.start(server, "node")
			x.mu.Lock()
			x.run[p.PID] = marker
			x.mu.Unlock()
		}
		if restarted {
			m.guard.adoptMarked(clock.Now())
		}
		if n := look(m); n != 0 || len(m.guard.runs) != 0 {
			t.Errorf("restarted=%v: %d verdicts and %d runs for the developer's editor", restarted, n, len(m.guard.runs))
		}
	}
}

// A trial that puts its work in the background is not over when the command returns.
func TestATrialLastsAsLongAsItsWork(t *testing.T) {
	m, clock := newTest(t, 8)
	m.cfg.RunProcesses = 80
	x := simulate(m)
	c := api.Caller{Agent: "claude", Session: "s1", AgentPID: 101}
	keys := commands.Keys("bash x.sh")
	m.st.Incidents, _, _ = runaway.Record(nil, &runaway.Incident{ID: "i1", Session: "s1", Project: "/tmp", Command: "x", Runs: keys, Code: "c1"}, clock.Now())
	look := func() {
		clock.Add(time.Second)
		_, done, _ := m.guard.look(runaway.Reading{At: clock.Now()}, clock.Now())
		for _, d := range done {
			if d.incident != "" {
				m.settle(d.incident, clock.Now())
			}
		}
	}
	touch(t, m, c, "bash x.sh", "c2")
	root := x.start(x.procs[1], "zsh") // gone before its arguments are seen
	x.mu.Lock()
	delete(x.argv, root.PID)
	x.mu.Unlock()
	look()
	work := x.start(root, "work")
	x.mu.Lock()
	work.Group = root.PID
	x.procs[work.ID] = work
	delete(x.procs, root.ID)
	x.mu.Unlock()
	look()
	m.commandDone("s1", "bash x.sh", clock.Now())
	if s := m.st.Incidents[0].State; s != runaway.Trial {
		t.Fatalf("the incident is %s while the work goes on", s)
	}
	x.mu.Lock()
	delete(x.procs, work.ID)
	x.mu.Unlock()
	look()
	look()
	if s := m.st.Incidents[0].State; s != runaway.Resolved {
		t.Errorf("the incident is %s after the work ended", s)
	}
}

// The developer hears at once of a runaway that does not end, and closing the lane does not hang.
func TestAProcessThatCannotBeEndedIsReported(t *testing.T) {
	m, _ := newTest(t, 8)
	m.now, m.cfg.RunProcesses = time.Now, 80
	m.readPressure = func() int { return 1 }
	said := make(chan string, 5)
	m.notify = func(_, msg string) { said <- msg }
	x := simulate(m)
	x.stuck = 1 << 30
	m.guard.pause = func(time.Duration) {}
	m.guard.code = func(string, string, []string, time.Duration) string { return "c1" }
	m.startWatch(context.Background())
	x.flood(t, m, "bash flood-a")
	select {
	case msg := <-said:
		if !strings.Contains(msg, "still there") {
			t.Errorf("said %q", msg)
		}
	case <-time.After(6 * time.Second):
		t.Error("nothing was said")
	}
	closed := make(chan struct{})
	go func() { m.stopWatch(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("closing hangs")
	}
	if i := incidents(m); len(i) != 1 || !i[0].Left {
		t.Errorf("incidents %+v", i)
	}
}

// A look that falls between a process and the copy it hands over to sees neither: the run goes on.
func TestOneEmptyLookDoesNotEndTheWatch(t *testing.T) {
	m, clock := newTest(t, 8)
	m.cfg.RunProcesses = 80
	x := simulate(m)
	touch(t, m, api.Caller{Agent: "claude", Session: "s1", AgentPID: 101}, "bash x.sh", "")
	root := x.start(x.procs[1], "zsh", "-c", "bash x.sh")
	marker := model.RunMarker("s1", root.PID)
	look := func() (verdicts, runs int) {
		clock.Add(300 * time.Millisecond)
		v, _, _ := m.guard.look(runaway.Reading{At: clock.Now()}, clock.Now())
		return len(v), len(m.guard.runs)
	}
	look()
	x.mu.Lock()
	delete(x.procs, root.ID)
	x.mu.Unlock()
	if _, runs := look(); runs != 1 {
		t.Fatal("dropped after one empty look")
	}
	var unseen runaway.Proc // the process in between was never in a table
	for i := 0; i < 90; i++ {
		p := x.start(unseen, "work")
		x.mu.Lock()
		x.run[p.PID] = marker
		x.mu.Unlock()
	}
	total := 0
	for i := 0; i < 4; i++ {
		v, _ := look()
		total += v
	}
	if total != 1 {
		t.Errorf("%d verdicts on the flood that followed, want 1", total)
	}
}
