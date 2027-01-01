package manager

// Runaway protection (docs/architecture.md). While an agent's command runs, its
// processes are read from the kernel about twice a second and judged (internal/resources/
// runaway). One that runs away is frozen, recorded, and ended for good.
//
// It works beside the sweeps and shares nothing with them that they hold for long: a sweep may
// wait a minute for a stop, or for ps, and a flood does not.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/commands"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/store"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

const (
	guardFirst = 100 * time.Millisecond // just after a command was let through: its first process may live briefly
	guardEvery = 500 * time.Millisecond
	guardQuiet = time.Second // only a few steady processes are left
	firstFor   = 3 * time.Second
	quietAfter = 30 * time.Second
	quietProcs = 30
	// A command let through may wait for the developer to answer the agent's own prompt.
	awaitFor    = time.Hour
	keepMembers = 5000
	emptyFor    = 100 * time.Millisecond // a run is over when none of its processes was seen for this long
	// What a command left running after its agent exited, and that has been still this long, is not
	// watched any more: the developer may be using it.
	forgetAfter = 10 * time.Minute
	// The same when it is not known which agent started it.
	forgetUnknown = 24 * time.Hour
	// How long the project's code may take to read: while a hook waits, and after a stop.
	codeForHook, codeAfterStop = 1200 * time.Millisecond, 5 * time.Second
	envLooks                   = 5 // a new process still shows its parent's arguments until it starts its program
)

// burst is when to look after an agent started a process: often enough to see its shell and what
// it was given, however soon it is gone.
var burst = []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond}

// awaited is a command that was let through and has not been seen running.
type awaited struct {
	session, agent, cwd, project string
	shown                        string
	cmd                          string // for finding its shell; never kept
	keys                         []string
	agentID                      uint64
	agentPID                     int
	order                        uint64 // processes started before it are not its
	at                           time.Time
	incident                     string // the incident it is the trial or allowed run of
	limits                       runaway.Limits
}

type agentRun struct {
	awaited
	family  *runaway.Family
	judge   runaway.Judge
	written map[uint64]uint64
	live    int
	memMB   float64
	wroteB  uint64
	gone    uint64    // written by processes that have exited
	steady  time.Time // since when it has had few processes and no more of them
	empty   time.Time // since when none of its processes was seen
	ending  bool
	leftOf  string // the incident of the command that seems to have left it running
}

// guard is the watcher's own state, behind its own lock. Never take Manager.mu under it.
type guard struct {
	mu      sync.Mutex
	waiting []*awaited
	runs    []*agentRun
	markers map[uint64]*marked
	started map[uint64]*child // what agents with an awaited command started
	wake    chan struct{}
	retired map[string]bool // markers of runs that are not watched any more
	disks   map[string]*disk
	endings sync.WaitGroup
	running atomic.Bool // watchRuns was started
	cancel  context.CancelFunc
	done    chan struct{} // and has returned
	limit   int           // what the shells are told, as last written; -1 before the first
	off     bool          // protection is off, or everything is let through

	// The machine. Tests replace these.
	table  func() []runaway.Proc
	info   func(pid int) (sysinfo.ProcInfo, bool)
	usage  func(pid int) (float64, uint64, bool)
	id     func(pid int) uint64
	path   func(pid int) string
	free   func(dir string) (uint64, bool)
	signal func(pid int, sig syscall.Signal) error
	// exact replaces signal where the system can tie it to one process, not only to a PID.
	exact func(p runaway.Proc) error
	code  func(repo, dir string, named []string, budget time.Duration) string
	pause func(time.Duration)
	retry time.Duration // before ending is tried again
	forks *sysinfo.ForkWatcher
	files map[string][]string // command key -> the files its command names
}

// child is a process that an agent started. A shell that puts its work in the background may be
// gone before what it was given can be read; its process group then says what it left.
type child struct {
	runaway.Proc
	agentID uint64
	known   bool // it was seen to be something else: a hook, a server
}

type marked struct {
	run   string
	app   bool
	argv  []string
	looks int
	name  string
}

func newGuard() *guard {
	return &guard{markers: map[uint64]*marked{}, started: map[uint64]*child{}, retired: map[string]bool{}, disks: map[string]*disk{}, done: make(chan struct{}), wake: make(chan struct{}, 1), limit: -1,
		table: sysinfo.KernelTable, info: sysinfo.ReadProcInfo, usage: sysinfo.Usage, id: sysinfo.ProcessID, path: sysinfo.ExePath,
		free: freeBytes, signal: signalProcess, exact: endExact, code: sysinfo.CodePrint, pause: time.Sleep, retry: time.Second, files: map[string][]string{}}
}

// disk is the free space where a run works. It is read in the background: a network drive that
// hangs must not stop the watch.
type disk struct {
	free uint64
	ok   bool
	at   time.Time
	busy bool
}

func (g *guard) freeAt(dir string, now time.Time) (uint64, bool) {
	d := g.disks[dir]
	if d == nil {
		if len(g.disks) > 200 {
			clear(g.disks)
		}
		d = &disk{}
		g.disks[dir] = d
	}
	if !d.busy && now.Sub(d.at) >= guardEvery {
		d.busy = true
		read := g.free
		go func() {
			free, ok := read(dir)
			g.mu.Lock()
			d.free, d.ok, d.at, d.busy = free, ok, now, false
			g.mu.Unlock()
		}()
	}
	return d.free, d.ok
}

func (g *guard) nudge() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// runawayOn says whether runaways are ended now. Must hold mu.
func (m *core) runawayOn(now time.Time) bool {
	return m.cfg.RunawayStop && (m.st.BypassUntil == nil || !now.Before(*m.st.BypassUntil))
}

// ---- before a command runs ----

// readCode reads the project's code when an incident needs it to answer req. It runs git, so it
// is called before the lock is taken for the request.
func (m *core) readCode(req *api.Req) {
	keys := commands.Keys(req.Cmd)
	m.mu.Lock()
	i := runaway.Match(m.st.Incidents, project(req.Repo, req.Cwd), keys, m.now())
	need := i != nil && i.State == runaway.Waiting
	m.mu.Unlock()
	if need {
		req.Code = m.guard.code(req.Repo, req.Cwd, commands.Files(req.Cmd), codeForHook)
	}
}

func project(repo, cwd string) string {
	if repo != "" {
		return repo
	}
	return cwd
}

// shownCmd is the part of a command that may be stored or shown: the hook's copy without secrets.
// A hook too old to send one gets none.
func shownCmd(r api.Req) string { return model.HideCredentials(r.CmdShown) }

// judgeCommand answers a command before it runs. It returns why it is refused, or "" and how
// many processes it may add when that is not the usual number. Must hold mu.
func (m *core) judgeCommand(c api.Caller, r api.Req, now time.Time) (refuse string, limit int) {
	if !m.runawayOn(now) || c.AgentPID == 0 {
		return "", 0
	}
	keys := commands.Keys(r.Cmd)
	a := &awaited{session: c.Session, agent: c.Agent, cwd: r.Cwd, project: project(r.Repo, r.Cwd), cmd: r.Cmd, keys: keys, at: now,
		shown: runaway.CommandText(shownCmd(r)), limits: runaway.Limits{Processes: m.cfg.RunProcesses}}
	if a.shown == "" {
		a.shown = "a command"
	}
	if i := runaway.Match(m.st.Incidents, a.project, keys, now); i != nil {
		was := i.State
		ans := i.Decide(r.Code, m.guard.runningFor(i.ID, c.Session, now), now)
		if ans.Refuse != "" {
			m.event("RUNAWAY refused %s of %s: it ran away before (%s)", a.shown, short(c.Session), i.State)
			return ans.Refuse, 0
		}
		a.incident = i.ID
		if ans.Trial {
			a.limits.Processes, limit = m.cfg.TrialProcesses, m.cfg.TrialProcesses
			if was != i.State {
				m.event("RUNAWAY trial for %s: the code changed, so it may run once with at most %d processes", a.shown, limit)
			}
		}
		if ans.Free {
			a.limits, limit = runaway.Limits{Processes: 2 * m.cfg.RunProcesses, NoResource: true}, 2*m.cfg.RunProcesses
		}
	}
	m.guard.await(a, c.AgentPID, commands.Files(r.Cmd))
	return "", limit
}

func (g *guard) await(a *awaited, agentPID int, files []string) {
	a.agentID, a.agentPID = g.id(agentPID), agentPID
	if a.agentID == 0 {
		return
	}
	g.mu.Lock()
	// An agent runs a command once for each time it asks: the same one, asked again without
	// ever being seen, was denied or was over in an instant.
	kept := g.waiting[:0]
	for _, w := range g.waiting {
		if w.session != a.session || w.cmd != a.cmd {
			kept = append(kept, w)
		}
	}
	a.order = g.newest()
	if g.forks != nil {
		g.forks.Watch(agentPID)
	}
	g.waiting = append(kept, a)
	for _, k := range a.keys {
		if len(g.files) > 500 {
			clear(g.files)
		}
		g.files[k] = files
	}
	g.mu.Unlock()
	g.nudge()
}

// newest is the order of the newest process there is now: what a command starts comes after it.
func (g *guard) newest() uint64 {
	var top uint64
	for _, p := range g.table() {
		top = max(top, p.Order)
	}
	return top
}

// runningFor reports whether the one run that an incident allows is taken: it is alive, or another
// session was let through with it a moment ago.
func (g *guard) runningFor(incident, session string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, w := range g.waiting {
		if w.incident == incident && w.session != session && now.Sub(w.at) < time.Minute {
			return true
		}
	}
	for _, r := range g.runs {
		if r.incident == incident && !r.ending { // one that is being ended is over
			return true
		}
	}
	return false
}

// commandDone is the hook's word that a command returned. One that was never seen running was
// over between two looks, so if it was a trial it stayed within its limits. Must hold mu.
func (m *core) commandDone(session, cmd string, now time.Time) {
	g := m.guard
	incident := ""
	g.mu.Lock()
	kept := g.waiting[:0]
	for _, w := range g.waiting {
		if w.session == session && w.cmd == cmd {
			incident = w.incident
			continue
		}
		kept = append(kept, w)
	}
	g.waiting = kept
	for _, r := range g.runs {
		if incident != "" && r.leftOf == incident {
			r.incident, incident = incident, "" // the command returned, and its work goes on
		}
	}
	g.mu.Unlock()
	if incident != "" {
		m.settle(incident, now)
	}
}

// settle closes an incident whose trial or allowed run ended within its limits. Must hold mu.
func (m *core) settle(id string, now time.Time) {
	for _, i := range m.st.Incidents {
		if i.ID == id && i.Finished(now) {
			m.event("RUNAWAY resolved: %s ran within its limits", i.Command)
		}
	}
}

// ---- while it runs ----

// startWatch starts the watcher's loop, once.
func (m *core) startWatch(ctx context.Context) {
	if m.guard.running.CompareAndSwap(false, true) {
		ctx, cancel := context.WithCancel(ctx)
		m.guard.mu.Lock()
		m.guard.cancel = cancel
		m.guard.mu.Unlock()
		go m.watchRuns(ctx)
	}
}

// stopWatch waits until the watcher has stopped. A run that is being ended is ended first: what
// it froze must not stay behind.
func (m *core) stopWatch() {
	if g := m.guard; g.running.Load() {
		g.mu.Lock()
		if g.cancel != nil {
			g.cancel()
		}
		g.mu.Unlock()
		<-g.done
	}
}

// watchRuns is the watcher's loop. With no command running it sleeps until one is let through.
func (m *core) watchRuns(ctx context.Context) {
	g := m.guard
	defer close(g.done)
	defer g.endings.Wait()
	defer func() {
		if m.dir != "" {
			_ = os.RemoveAll(filepath.Join(m.dir, model.RunLimitDir)) // no lane, no limit
		}
	}()
	m.guarded("taking up running commands", func() { g.adoptMarked(m.now()) })
	if w, err := sysinfo.NewForkWatcher(); err == nil {
		g.mu.Lock()
		g.forks = w
		for _, a := range g.waiting {
			w.Watch(a.agentPID) // let through before this loop began
		}
		g.mu.Unlock()
		defer w.Close()
		go m.watchForks(ctx, w.C)
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.wake:
		case <-timer.C:
		}
		next := guardEvery
		m.guarded("looking at commands", func() {
			m.publishLimit()
			next = m.lookAtRuns(ctx)
		})
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		if next > 0 {
			timer.Reset(next)
		}
	}
}

// guarded keeps a fault in the watcher from taking the lane down with it.
func (m *core) guarded(what string, f func()) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("runaway protection failed", "while", what, "panic", r)
		}
	}()
	f()
}

// publishLimit writes how many processes a command may add to where the agents' shells read it.
func (m *core) publishLimit() {
	m.mu.Lock()
	want, off := m.cfg.RunProcesses, !m.runawayOn(m.now())
	m.mu.Unlock()
	if off {
		want = 0
	}
	g := m.guard
	g.mu.Lock()
	same := g.limit == want
	g.off = off
	g.mu.Unlock()
	if same {
		return
	}
	if m.dir != "" && m.shellLimit {
		dir := filepath.Join(m.dir, model.RunLimitDir)
		err := os.MkdirAll(dir, 0o700)
		if err == nil {
			err = store.WriteAtomic(filepath.Join(dir, model.RunLimitFile), []byte(strconv.Itoa(want)+"\n"), 0o600)
		}
		if err != nil {
			m.log.Warn("run limit not written", "err", err)
			return // tried again on the next look
		}
	}
	g.mu.Lock()
	g.limit = want
	g.mu.Unlock()
}

// lookAtRuns takes one look at every run and says when to look again (0: not until woken).
func (m *core) lookAtRuns(ctx context.Context) time.Duration {
	now := m.now()
	m.mu.Lock()
	bypassed := m.st.BypassUntil != nil && now.Before(*m.st.BypassUntil)
	m.mu.Unlock()
	r := m.reading(now)
	verdicts, done, next := m.guard.look(r, now)
	if len(done) > 0 {
		m.mu.Lock()
		for _, x := range done {
			if x.incident != "" {
				m.settle(x.incident, now)
			}
		}
		m.mu.Unlock()
	}
	for _, v := range verdicts {
		m.guard.endings.Add(1)
		go func() {
			defer m.guard.endings.Done()
			m.endRun(ctx, v.run, v.finding, now)
		}()
	}
	if next == 0 && bypassed {
		return time.Minute // to publish the limit again when that ends
	}
	return next
}

// look is one look at the machine, under the guard's lock.
func (g *guard) look(r runaway.Reading, now time.Time) (verdicts []verdict, done []*agentRun, next time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	kept := g.waiting[:0]
	fresh := false
	for _, w := range g.waiting {
		if now.Sub(w.at) < awaitFor {
			kept = append(kept, w)
			fresh = fresh || now.Sub(w.at) < firstFor
		}
	}
	clear(g.waiting[len(kept):])
	g.waiting = kept
	if len(g.waiting) == 0 && len(g.runs) == 0 {
		clear(g.markers)
		clear(g.started)
		releaseTable()
		return nil, nil, 0
	}
	table := g.table()
	if table == nil {
		return nil, nil, guardEvery
	}
	g.read(table)
	g.findRoots(table, now)
	g.findLeft(table, now)
	verdicts, done = g.judgeRuns(table, r, now)
	quiet := len(g.waiting) == 0
	for _, x := range g.runs {
		fresh = fresh || now.Sub(x.at) < firstFor
		quiet = quiet && !x.steady.IsZero() && now.Sub(x.steady) > quietAfter
	}
	switch {
	case fresh:
		next = guardFirst
	case quiet:
		next = guardQuiet
	default:
		next = guardEvery
	}
	return verdicts, done, next
}

func (m *core) reading(now time.Time) runaway.Reading {
	r := runaway.Reading{At: now, Critical: m.readPressure() >= 4}
	m.guardMem.Do(func() { m.guardTotal = m.readFast().TotalMB })
	r.TotalMB = m.guardTotal
	return r
}

// read fills in what the table does not say: each new process's marker and arguments, and
// whether it is an app. One that is older than every command watched is skipped: it cannot be
// part of one, and a shell may be gone in a few milliseconds.
func (g *guard) read(table []runaway.Proc) {
	since := ^uint64(0)
	for _, w := range g.waiting {
		since = min(since, w.order)
	}
	for _, r := range g.runs {
		since = min(since, r.order)
	}
	if len(g.waiting)+len(g.runs) == 0 {
		since = 0 // taking up what was already running
	}
	seen := make(map[uint64]bool, len(table))
	for i := range table {
		p := &table[i]
		if p.Order <= since {
			continue
		}
		seen[p.ID] = true
		e := g.markers[p.ID]
		if e == nil {
			e = &marked{}
			g.markers[p.ID] = e
		}
		if e.looks < envLooks {
			// It has no arguments of its own until it starts its program: that look does not count.
			if info, ok := g.info(p.PID); ok && len(info.Argv) > 0 {
				e.looks++
				e.run, e.argv = info.Run, info.Argv
			}
		}
		if e.name != p.Name || e.looks < envLooks {
			e.name, e.app = p.Name, e.app || installedApp(g.path(p.PID))
		}
		p.Run, p.App = e.run, e.app
	}
	for id := range g.markers {
		if !seen[id] {
			delete(g.markers, id)
		}
	}
}

// claimed reports whether a run already answers for p, as one of its processes or as the
// developer's.
func (g *guard) claimed(p runaway.Proc) bool {
	for _, r := range g.runs {
		if p.Order > r.order && r.family.Claims(p) {
			return true
		}
	}
	return false
}

func (g *guard) member(id uint64) bool {
	for _, r := range g.runs {
		if r.family.Has(id) {
			return true
		}
	}
	return false
}

// installedApp reports whether a program is an app installed on this computer: its main program, or
// one of the helper apps that run its windows and terminals. The tools that an app brings along
// (Xcode's make and clang, a bundled java or node) are part of the work that uses them.
func installedApp(path string) bool {
	if runtime.GOOS == "windows" {
		return sysinfo.InstalledWindowsApp(path)
	}
	bundle, ok := sysinfo.AppBundle(path)
	if !ok || sysinfo.AgentKind(&sysinfo.Proc{Exe: path}) != "" {
		return false
	}
	rest := strings.TrimPrefix(path, bundle+"/Contents/")
	if !strings.HasPrefix(rest, "MacOS/") && !(strings.HasPrefix(rest, "Frameworks/") && strings.Contains(rest, ".app/Contents/MacOS/")) {
		return false
	}
	home, _ := os.UserHomeDir()
	for _, dir := range []string{"/Applications/", "/System/", filepath.Join(home, "Applications") + "/"} {
		if strings.HasPrefix(bundle, dir) {
			return true
		}
	}
	return false
}

// startedBy finds the agent that a process with a marker belongs to. ok is false when an app or a
// terminal stands between them: the marker was passed on to what the developer does there.
func (g *guard) startedBy(p runaway.Proc, byID map[uint64]runaway.Proc) (agent uint64, ok bool) {
	for i := 0; i < 64; i++ {
		up, live := byID[p.Parent]
		if !live {
			return 0, true
		}
		path := g.path(up.PID)
		info, _ := g.info(up.PID)
		if sysinfo.AgentKind(&sysinfo.Proc{Exe: path, Args: strings.Join(info.Argv, " ")}) != "" {
			return up.ID, true
		}
		if up.TTY != 0 || installedApp(path) {
			return 0, false
		}
		p = up
	}
	return 0, true
}

// watchForks looks for the shells of awaited commands right after an agent started something. It
// has a goroutine of its own: ending a run takes a while, and a shell may live a few milliseconds.
func (m *core) watchForks(ctx context.Context, forks <-chan struct{}) {
	g := m.guard
	t := time.NewTimer(time.Hour)
	defer t.Stop()
	next := len(burst) // nothing to look for
	for {
		if next < len(burst) {
			t.Reset(burst[next])
		}
		select {
		case <-ctx.Done():
			return
		case <-forks:
			next = 0 // look at once, and follow this one from the start
		case <-t.C:
		}
		if next >= len(burst) {
			continue
		}
		next++
		m.guarded("looking for a shell", func() {
			if !g.lookForShells(m.now()) {
				next = len(burst)
			}
		})
	}
}

// lookForShells reports whether any command is still awaited.
func (g *guard) lookForShells(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.waiting) == 0 {
		return false
	}
	if table := g.table(); table != nil {
		g.read(table)
		g.findRoots(table, now)
		g.findLeft(table, now)
	}
	return true
}

// findRoots finds the first process of each awaited command: a shell below its agent that was
// given that command.
func (g *guard) findRoots(table []runaway.Proc, now time.Time) {
	// Oldest first: a subshell shows the same arguments as the shell that started it.
	table = slices.SortedFunc(slices.Values(table), func(a, b runaway.Proc) int { return cmp.Compare(a.Order, b.Order) })
	byID := make(map[uint64]runaway.Proc, len(table))
	for _, p := range table {
		byID[p.ID] = p
	}
	below := func(p runaway.Proc, agent uint64) bool {
		for i := 0; i < 64; i++ {
			if p.Parent == agent {
				return true
			}
			up, ok := byID[p.Parent]
			if !ok {
				return false
			}
			p = up
		}
		return false
	}
	for _, w := range g.waiting {
		for _, p := range table {
			if p.Parent == w.agentID && p.Order > w.order && g.started[p.ID] == nil && !g.member(p.ID) {
				g.started[p.ID] = &child{Proc: p, agentID: w.agentID}
			}
		}
	}
	for _, p := range table {
		e := g.markers[p.ID]
		if e == nil || g.claimed(p) {
			continue
		}
		best := -1
		for i, w := range g.waiting {
			if p.Order <= w.order || !below(p, w.agentID) || !runsCommand(e.argv, w.cmd) {
				continue
			}
			if best < 0 || len(w.cmd) > len(g.waiting[best].cmd) {
				best = i
			}
		}
		if best >= 0 {
			w := g.waiting[best]
			g.waiting = append(g.waiting[:best:best], g.waiting[best+1:]...)
			g.start(*w, p, model.RunMarker(w.session, p.PID))
			delete(g.started, p.ID)
			continue
		}
		if c := g.started[p.ID]; c != nil && e.looks >= envLooks {
			c.known = true
		}
		// Its shell was gone before it was seen, or this lane started after it: the marker
		// alone says which session's command it came from.
		if p.Run != "" && !p.App && p.TTY == 0 && !g.retired[p.Run] {
			agent, ok := g.startedBy(p, byID)
			if !ok {
				g.retire(p.Run)
				continue
			}
			a := awaited{session: model.MarkerSession(p.Run), agent: "claude", shown: "a command", at: now, order: p.Order - 1, agentID: agent, limits: runaway.Limits{Processes: 200}}
			if g.limit > 0 {
				a.limits.Processes = g.limit
			}
			from := -1
			for i, w := range g.waiting {
				if w.session == a.session && p.Order > w.order {
					if from >= 0 {
						from = -2 // more than one could have started it
						break
					}
					from = i
				}
			}
			if from >= 0 {
				a = *g.waiting[from]
				g.waiting = append(g.waiting[:from:from], g.waiting[from+1:]...)
			}
			g.start(a, p, p.Run)
		}
	}
}

// findLeft finds what a shell left running that was gone before it could be recognised.
func (g *guard) findLeft(table []runaway.Proc, now time.Time) {
	alive, groups := map[uint64]bool{}, map[int]runaway.Proc{}
	for _, p := range table {
		alive[p.ID] = true
		if old, ok := groups[p.Group]; !ok || p.Order < old.Order {
			groups[p.Group] = p
		}
	}
	for id, c := range g.started {
		if alive[id] {
			continue
		}
		delete(g.started, id)
		first, left := groups[c.PID]
		if c.known || !left || first.Order <= c.Order || g.member(first.ID) {
			continue
		}
		a := awaited{agentID: c.agentID, shown: "a command", at: now, order: c.Order}
		from, several, leftOf := -1, false, ""
		for i, w := range g.waiting {
			if w.agentID == c.agentID && c.Order > w.order {
				a.session, a.agent, a.cwd, a.project, a.limits = w.session, w.agent, w.cwd, w.project, w.limits
				several = from >= 0
				from = i
			}
		}
		if from < 0 {
			continue
		}
		if !several {
			// It may have been a hook that left something behind: the command stays awaited, and
			// this run settles nothing for it.
			a = *g.waiting[from]
			a.incident, leftOf = "", a.incident
		}
		root := c.Proc
		root.Group = root.PID
		g.start(a, root, model.RunMarker(a.session, root.PID))
		g.runs[len(g.runs)-1].leftOf = leftOf
	}
}

func (g *guard) start(a awaited, root runaway.Proc, marker string) {
	g.runs = append(g.runs, &agentRun{awaited: a, family: runaway.NewFamily(root, marker), written: map[uint64]uint64{}})
}

// adoptMarked takes up the commands that were already running when the lane started.
func (g *guard) adoptMarked(now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	table := g.table()
	if table == nil {
		return
	}
	g.read(table)
	g.findRoots(table, now)
	if len(g.runs) > 0 {
		g.nudge()
	}
}

var blanks = strings.NewReplacer("'", "", `"`, "", `\`, "", " ", "", "\n", "", "\t", "", "\r", "")

// runsCommand reports whether a process is a shell that was given cmd to run. Agents wrap a
// command differently (Claude Code: eval '…' after its own setup), and quote it on the way, so
// both sides are compared without quotes and blanks.
func runsCommand(argv []string, cmd string) bool {
	if len(argv) < 2 {
		return false
	}
	given, want := blanks.Replace(argv[len(argv)-1]), blanks.Replace(cmd)
	if want == "" {
		return false
	}
	return given == want || strings.Contains(given, "eval"+want) || len(want) >= 12 && strings.Contains(given, want)
}

// retire stops a marker from starting a run again.
func (g *guard) retire(marker string) {
	if len(g.retired) > 10000 {
		clear(g.retired)
	}
	g.retired[marker] = true
}

type verdict struct {
	run     *agentRun
	finding *runaway.Finding
}

func (g *guard) judgeRuns(table []runaway.Proc, r runaway.Reading, now time.Time) (verdicts []verdict, done []*agentRun) {
	lives := make([][]runaway.Proc, len(g.runs))
	var mostMem, mostDisk *agentRun
	for i, x := range g.runs {
		live := x.family.Observe(table)
		x.family.Trim(keepMembers)
		lives[i] = live
		if len(live) != x.live || len(live) > quietProcs {
			x.steady = time.Time{}
		} else if x.steady.IsZero() {
			x.steady = now
		}
		x.live, x.memMB, x.wroteB = len(live), 0, 0
		was := x.written
		x.written = make(map[uint64]uint64, len(live))
		for _, p := range live {
			wrote := was[p.ID]
			if mem, now, ok := g.usage(p.PID); ok {
				x.memMB, wrote = x.memMB+mem, max(wrote, now)
			}
			x.written[p.ID] = wrote
			x.wroteB += wrote
			delete(was, p.ID)
		}
		for _, w := range was {
			x.gone += w
		}
		x.wroteB += x.gone
		if mostMem == nil || x.memMB > mostMem.memMB {
			mostMem = x
		}
		if mostDisk == nil || x.wroteB > mostDisk.wroteB {
			mostDisk = x
		}
	}
	agents := map[uint64]bool{}
	for _, p := range table {
		agents[p.ID] = true
	}
	kept := g.runs[:0]
	for i, x := range g.runs {
		after := forgetAfter
		if x.agentID == 0 {
			after = forgetUnknown
		}
		if !x.ending && !agents[x.agentID] && !x.steady.IsZero() && now.Sub(x.steady) > after {
			g.retire(x.family.Marker())
			done = append(done, x)
			continue
		}
		if len(lives[i]) == 0 && x.empty.IsZero() {
			// One look can fall between a process that hands over to its copy and that copy.
			x.empty = now
		}
		if len(lives[i]) > 0 {
			x.empty = time.Time{}
		} else if now.Sub(x.empty) < emptyFor {
			kept = append(kept, x)
			continue
		} else {
			g.retire(x.family.Marker()) // whoever still carries it is not the command's
			if !x.ending {
				done = append(done, x)
			}
			continue
		}
		kept = append(kept, x)
		if x.ending {
			continue
		}
		look := r
		look.MemMB, look.WrittenB, look.MostMem, look.MostDisk = x.memMB, x.wroteB, x == mostMem, x == mostDisk
		free, ok := g.freeAt(x.cwd, now)
		if look.FreeB = free; !ok {
			look.FreeB = 1 << 62
		}
		if f := x.judge.Look(x.family, lives[i], look, x.limits); f != nil && !g.off {
			x.ending = true
			verdicts = append(verdicts, verdict{x, f})
		}
	}
	clear(g.runs[len(kept):])
	g.runs = kept
	return verdicts, done
}

// ---- ending it ----

// endRun freezes the run, records what happened, ends it, and then reads the project's code. The
// record comes before the end, so that the hook after the command finds it; the code comes last,
// so that nothing stays frozen meanwhile. Where nothing can be frozen (exact), the record comes first. It does not give up while processes are left and the
// lane runs.
func (m *core) endRun(ctx context.Context, x *agentRun, f *runaway.Finding, now time.Time) {
	g := m.guard
	var meant runaway.Proc // the one that Same has just looked at
	send := func(pid int, sig syscall.Signal) error {
		if g.exact != nil {
			return g.exact(meant)
		}
		return g.signal(pid, sig)
	}
	machine := runaway.Machine{
		Members: func() ([]runaway.Proc, bool) {
			g.mu.Lock()
			defer g.mu.Unlock()
			table := g.table()
			if table == nil {
				return nil, false
			}
			g.read(table)
			return x.family.Observe(table), true
		},
		Same:   func(p runaway.Proc) bool { meant = p; return g.id(p.PID) == p.ID },
		Freeze: func(pid int) error { return send(pid, stopSignal) },
		Kill:   func(pid int) error { return send(pid, killSignal) },
		Sleep:  g.pause,
	}
	ended := false
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("runaway protection failed", "while", "ending a command", "panic", r)
		}
		if !ended {
			_ = machine.KillAll() // never leave anything frozen
		}
	}()
	froze := 0
	if g.exact == nil {
		froze = machine.FreezeAll()
	}

	n := &runaway.Incident{ID: newID(), Project: x.project, Agent: x.agent, Session: x.session, Command: x.shown, Runs: x.keys,
		Finding: *f, Peak: max(f.Count, froze), PeakMB: f.MemMB}
	n.Program = runaway.ProgramName(f.Program)
	m.mu.Lock()
	var again bool
	var i *runaway.Incident
	m.st.Incidents, i, again = runaway.Record(m.st.Incidents, n, now)
	id, title := i.ID, "Stopped "+i.Command
	m.event("RUNAWAY stopped %s of %s (%s): %d processes, %s, %.1f GB", i.Command, short(x.session), f.Why, i.Peak, i.Program, f.MemMB/1024)
	m.mu.Unlock()

	if g.exact != nil {
		machine.FreezeAll() // nothing can be frozen here: this ends them, as fast as they come
	}
	ended = machine.KillAll() == nil
	left := ""
	if !ended {
		m.mu.Lock()
		m.onIncident(id, func(i *runaway.Incident) { i.Left = true })
		m.event("RUNAWAY some processes of %s did not end yet; trying again", x.shown)
		m.mu.Unlock()
		left = " Some of its processes are still there."
	}
	if again {
		m.notify("Your decision is needed", fmt.Sprintf("%s ran away a second time and was stopped.%s Allow one run or keep it blocked, under Settings > Resources.", x.shown, left))
	} else {
		m.notify(title, "It was about to overload this computer. The agent was asked to fix the cause."+left)
	}
	// Before the agent has had time to change the code, and beside any further tries.
	var reading sync.WaitGroup
	defer reading.Wait()
	reading.Add(1)
	go func() {
		defer reading.Done()
		m.guarded("reading the project's code", func() { m.keepCode(ctx, id, x) })
	}()
	for try := 1; !ended && ctx.Err() == nil; try++ {
		select {
		case <-ctx.Done(): // the lane stops: one last try
		case <-time.After(min(time.Duration(try)*g.retry, 10*time.Second)):
		}
		if ended = machine.KillAll() == nil; ended {
			m.mu.Lock()
			m.onIncident(id, func(i *runaway.Incident) { i.Left = false })
			m.mu.Unlock()
		}
	}
}

// keepCode notes the project's code as it was when the command was stopped, for telling later
// whether it changed.
func (m *core) keepCode(ctx context.Context, id string, x *agentRun) {
	if x.cwd == "" || ctx.Err() != nil {
		return
	}
	g := m.guard
	repo, _ := sysinfo.GitHead(x.cwd)
	g.mu.Lock()
	var files []string
	for _, k := range x.keys {
		files = append(files, g.files[k]...)
	}
	g.mu.Unlock()
	code := g.code(repo, x.cwd, files, codeAfterStop)
	m.mu.Lock()
	m.onIncident(id, func(i *runaway.Incident) {
		if i.Code == "" { // a retry may have read it first
			i.Code = code
		}
	})
	m.mu.Unlock()
}

// onIncident changes one incident. Must hold mu.
func (m *core) onIncident(id string, change func(*runaway.Incident)) {
	for _, i := range m.st.Incidents {
		if i.ID == id {
			change(i)
			m.dirty = true
		}
	}
}

// ---- telling the agent, and the developer's answer ----

// incidentNotes are the messages for a session. Must hold mu.
func (m *core) incidentNotes(session string, now time.Time) []api.IncidentNote {
	var out []api.IncidentNote
	for _, i := range runaway.Untold(m.st.Incidents, session, now) {
		out = append(out, api.IncidentNote{ID: i.ID, Text: i.Message()})
	}
	return out
}

// told records the messages that a hook wrote to its agent.
func (m *core) told(c api.Caller, r api.Req) (any, []Effect, error) {
	n := 0
	for _, id := range r.IncidentIDs {
		m.onIncident(id, func(i *runaway.Incident) {
			if i.Session != c.Session {
				return
			}
			if n++; r.Reminder {
				i.Reminded = true
			} else {
				i.Told = append(i.Told, c.Session)
			}
		})
	}
	return &api.CountResp{N: n}, nil, nil
}

// turnEnd is the reminder for an agent that ends its turn with a runaway open. It counts as given
// once the hook says it was (/told).
func (m *core) turnEnd(c api.Caller, _ api.Req) (any, []Effect, error) {
	out := &api.InboxResp{}
	if text, ids := runaway.Remind(m.st.Incidents, c.Session, m.now()); text != "" {
		out.Incidents = []api.IncidentNote{{ID: strings.Join(ids, ","), Text: text}}
	}
	return out, nil, nil
}

// answerIncident is the developer's answer to the one question.
func (m *core) answerIncident(c api.Caller, r api.Req) (any, []Effect, error) {
	if r.Approve == nil {
		return nil, nil, errors.New("say whether to allow one run or keep it blocked")
	}
	for _, i := range m.st.Incidents {
		if i.ID != r.IncidentID {
			continue
		}
		what := "keep blocking " + i.Command
		if *r.Approve {
			what = "allow one run of " + i.Command
		}
		if err := m.privileged(c, what); err != nil {
			return nil, nil, err
		}
		if !i.Answer(*r.Approve, m.now()) {
			return nil, nil, fmt.Errorf("%s is already closed", i.ID)
		}
		m.event("RUNAWAY you chose to %s", what)
		return &api.CountResp{N: 1, Note: i.State}, nil, nil
	}
	return nil, nil, fmt.Errorf("no incident %q", r.IncidentID)
}
