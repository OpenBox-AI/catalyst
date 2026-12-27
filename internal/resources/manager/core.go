package manager

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/store"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// core is what runaway protection needs of the lane that hosts it: the settings and the saved
// state behind one mutex, the event feed, and the guard. The Manager is built on it, and so is
// the smaller lane that runs where there is no Manager (RunawayLane).
type core struct {
	mu sync.Mutex

	cfg     model.Config
	st      model.State
	dir     string
	version string
	started time.Time

	events   []model.Event
	eventSeq int

	guard        *guard // runaway protection (runaway.go)
	guardMem     sync.Once
	guardTotal   float64
	readPressure func() int
	readFast     func() sysinfo.MemStats // live pressure, load and disk; tests replace it
	// shellLimit: the agents' shells can set themselves a process limit, so it is published.
	shellLimit bool

	dirty    bool
	cfgDirty bool
	saver    *store.Saver
	evlog    io.Writer
	log      *slog.Logger
	notify   func(title, msg string)
	now      func() time.Time
}

// Effect is an action on a resource decided under the lock and carried out outside it.
type Effect struct {
	Op  string // pause, resume, stop, restore, restart
	Res model.Resource
	Why string
	By  string // who asked: "openbox" or a session
	// Stopped is the record a restore was taken from: put back if the restore fails, so that
	// what was stopped can still be found and restored.
	Stopped *model.Stopped
	// Prepared is the prediction a pause or resume is made for (its ID), when it is one: a pause
	// ahead of a likely request, or undoing one (prepare.go).
	Prepared string
}

// handler answers one request of a caller. Effects run after the lock is released.
type handler func(c api.Caller, r api.Req) (any, []Effect, error)

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// event records something the user may want to know. Must be called with mu held.
func (m *core) event(format string, a ...any) {
	text := fmt.Sprintf(format, a...)
	m.eventSeq++
	kind, _, _ := strings.Cut(text, " ")
	now := m.now()
	m.events = append(m.events, model.Event{Seq: m.eventSeq, Time: now, Kind: kind, Text: text})
	if len(m.events) > 200 {
		m.events = m.events[len(m.events)-200:]
	}
	fmt.Fprintln(m.evlog, now.Format("2006-01-02 15:04:05 ")+text)
	m.log.Info(text, "event", kind)
	m.dirty = true
}

// persistState hands the settings and the state to disk if they changed. fill puts in what the
// caller keeps elsewhere; it runs with mu held.
func (m *core) persistState(fill func()) {
	if m.saver == nil {
		return
	}
	m.mu.Lock()
	if m.cfgDirty {
		cfg := m.cfg
		m.cfgDirty = false
		m.mu.Unlock()
		if err := store.SaveConfig(m.dir, cfg); err != nil {
			m.log.Error("settings not saved", "err", err)
		}
		m.mu.Lock()
	}
	if !m.dirty {
		m.mu.Unlock()
		return
	}
	fill()
	b, err := json.MarshalIndent(m.st, "", "  ")
	m.dirty = false
	m.mu.Unlock()
	if err == nil {
		m.saver.Queue(b)
	}
}

// errApproval asks the dispatcher to hold a privileged request for a click in the app. a is set
// when the handler made the approval itself.
type errApproval struct {
	what string
	a    *model.Approval
}

func (e *errApproval) Error() string { return e.what }

// privileged checks that c may do what. It returns errApproval when the app must confirm.
func (m *core) privileged(c api.Caller, what string) error {
	if !c.Human {
		return fmt.Errorf("only a person can %s; an agent cannot", what)
	}
	if m.cfg.RequireAppApproval && !c.ViaApp {
		return &errApproval{what: what}
	}
	if !c.ViaApp {
		m.event("OVERRIDE from %s: %s", orDash(c.App), what)
	}
	return nil
}

// facts is what the process table says about a caller, gathered before taking the lock
// because reading the table may run ps.
type facts struct {
	pid      int
	agentPID int
	agent    string
	gui      bool
	app      string
	appPID   int // the GUI app's process, when gui
	viaApp   bool
	// procs is the table the facts were read from: it says which agent processes are alive.
	// nil when unknown.
	procs map[int]*sysinfo.Proc
}

func gatherFacts(pid int) facts {
	f := facts{pid: pid}
	if pid <= 0 {
		return f
	}
	procs := sysinfo.Procs.Lookup(pid)
	f.procs = procs
	f.agentPID, f.agent = sysinfo.AgentAncestor(procs, pid)
	g := sysinfo.CallerGUI(procs, pid)
	f.gui, f.app, f.appPID, f.viaApp = g.Found, g.App, g.AppPID, g.ViaApp
	return f
}

// reservedSession: names that are never an agent's session. "you" is the person: an agent
// that took it would be handed what the person was given.
func reservedSession(id string) bool {
	return id == "you" || id == "detached"
}

func orDash(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func short(s string) string { return trunc(s, 12) }

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// snapshot deep-copies a response through its JSON form, so nothing in it aliases the state.
// The JSON form is all a client ever sees, so nothing is lost.
func snapshot(v any) any {
	rv := reflect.ValueOf(v)
	if v == nil || rv.Kind() != reflect.Pointer || rv.IsNil() {
		return v
	}
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	out := reflect.New(rv.Elem().Type())
	if json.Unmarshal(b, out.Interface()) != nil {
		return v
	}
	return out.Interface()
}

// readOnly requests change nothing and are not recorded.
var readOnly = map[string]bool{"/status": true, "/whoami": true, "/approval": true, "/receipt": true}
