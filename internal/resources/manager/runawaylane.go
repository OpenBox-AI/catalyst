package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/store"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// RunawayLane is runaway protection without the rest of the Manager, for Windows: it serves the
// same requests of the hooks and the app on the same kind of socket, and keeps the same files.
// Nothing here is about Windows itself, so it is tested on any system.
type RunawayLane struct {
	core

	notes []string
	who   func(pid int) facts
}

// NewRunawayLane reads the lane's settings and incidents from dir. The caller holds the lane's lock.
func NewRunawayLane(dir, version string, log *slog.Logger) *RunawayLane {
	mem := sysinfo.ReadFast()
	l := &RunawayLane{who: gatherFacts, core: core{dir: dir, version: version, now: time.Now, started: time.Now(), log: log,
		notify: func(string, string) {}, guard: newGuard(), readFast: sysinfo.ReadFast, readPressure: sysinfo.PressureLevel}}
	cfg, notes := store.LoadConfig(dir, mem.TotalMB)
	st, more := store.LoadState(dir, l.now())
	l.cfg, l.st, l.notes = cfg, st, append(notes, more...)
	l.dirty = true // what loading cleaned is written again
	for _, n := range l.notes {
		log.Warn(n)
	}
	l.evlog = store.NewRotatingFile(filepath.Join(dir, "events.log"), 5<<20, 3)
	l.saver = store.NewSaver(dir, time.Second, func(err error) { log.Error("state not saved", "err", err) })
	return l
}

// Run watches until ctx ends. A command that is being ended then is ended first.
func (l *RunawayLane) Run(ctx context.Context) {
	l.startWatch(ctx)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			l.persistState(func() {})
		case <-ctx.Done():
			l.stopWatch()
			releaseTable()
			l.persistState(func() {})
			l.saver.Close()
			if c, ok := l.evlog.(io.Closer); ok {
				_ = c.Close()
			}
			return
		}
	}
}

// HandleCtx serves one request, as Manager.HandleCtx does.
func (l *RunawayLane) HandleCtx(ctx context.Context, path string, peerPID int, req api.Req) (any, error) {
	f := l.who(peerPID)
	if sysinfo.PeerSuspect(ctx) {
		f.viaApp = false
	}
	handle, ok := l.routes()[path]
	if !ok {
		return nil, fmt.Errorf("%s is not available on this system: only runaway protection runs here", path)
	}
	req.Repo, req.Branch = "", ""
	if path == "/touch" && req.Gate && req.Cmd != "" {
		if req.Cwd != "" {
			req.Repo, req.Branch = sysinfo.GitHead(req.Cwd)
		}
		l.readCode(&req)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	resp, err := handle(l.caller(f, &req), req)
	if !readOnly[path] {
		l.dirty = true
	}
	var ask *errApproval
	if errors.As(err, &ask) {
		err = errAnswerInApp
	}
	return snapshot(resp), err
}

var errAnswerInApp = errors.New("only you can do this, in the Catalyst app under Settings > Resources")

// caller is who asks. Under an agent it is that agent, whatever the request says. The app is the
// developer. Everybody else is nobody: a terminal cannot be told from a program here.
func (l *RunawayLane) caller(f facts, req *api.Req) api.Caller {
	c := api.Caller{PID: f.pid, AgentPID: f.agentPID, Agent: "detached", Session: "detached"}
	switch {
	case f.agent != "":
		c.Agent, c.Session = f.agent, fmt.Sprintf("%s-%d", f.agent, f.agentPID)
		if req.Via == "hook" && req.Session != "" && (req.Agent == "" || req.Agent == f.agent) && !reservedSession(req.Session) {
			c.Session = req.Session
		}
	case f.viaApp:
		c.Agent, c.Session, c.Human, c.ViaApp, c.App = "you", "you", true, true, f.app
	}
	return c
}

type laneHandler func(c api.Caller, r api.Req) (any, error)

func (l *RunawayLane) routes() map[string]laneHandler {
	plain := func(h handler) laneHandler {
		return func(c api.Caller, r api.Req) (any, error) {
			out, _, err := h(c, r)
			return out, err
		}
	}
	return map[string]laneHandler{
		"/touch":    l.touch,
		"/renew":    l.renew,
		"/inbox":    l.inbox,
		"/end":      func(api.Caller, api.Req) (any, error) { return &api.CountResp{}, nil },
		"/told":     plain(l.told),
		"/turn-end": plain(l.turnEnd),
		"/incident": l.developer(plain(l.answerIncident)),
		"/config":   l.developer(l.config),
		"/status":   l.status,
		"/whoami":   func(c api.Caller, _ api.Req) (any, error) { return &c, nil },
	}
}

// developer lets only the app through.
func (l *RunawayLane) developer(h laneHandler) laneHandler {
	return func(c api.Caller, r api.Req) (any, error) {
		if !c.ViaApp {
			return nil, errAnswerInApp
		}
		return h(c, r)
	}
}

func (l *RunawayLane) touch(c api.Caller, r api.Req) (any, error) {
	if r.Cmd == "" || !r.Gate {
		return &api.TouchResp{}, nil
	}
	refuse, limit := l.judgeCommand(c, r, l.now())
	return &api.TouchResp{Refuse: refuse, RunLimit: limit}, nil
}

func (l *RunawayLane) renew(c api.Caller, r api.Req) (any, error) {
	if r.Via == "hook" && r.Cmd != "" && !r.RunInBackground {
		l.commandDone(c.Session, r.Cmd, l.now())
	}
	return &api.CountResp{}, nil
}

func (l *RunawayLane) inbox(c api.Caller, _ api.Req) (any, error) {
	return &api.InboxResp{Incidents: l.incidentNotes(c.Session, l.now())}, nil
}

// config changes the one setting that has a meaning here.
func (l *RunawayLane) config(c api.Caller, r api.Req) (any, error) {
	if r.RunawayStop == nil {
		return nil, errors.New("only runaway protection can be changed on this system")
	}
	l.cfg.RunawayStop, l.cfgDirty = *r.RunawayStop, true
	l.event("CONFIG runaway_stop=%v", l.cfg.RunawayStop)
	l.guard.nudge()
	cfg := l.cfg
	return &cfg, nil
}

func (l *RunawayLane) status(api.Caller, api.Req) (any, error) {
	return &api.Status{APIVersion: api.Version, DaemonVersion: l.version, Mem: l.readFast(), Config: l.cfg, StartedAt: l.started,
		Events: l.events, Notes: l.notes, Incidents: l.st.Incidents, Sources: map[string]string{}}, nil
}
