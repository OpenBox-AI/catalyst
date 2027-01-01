//go:build darwin || linux || windows

package hookflow

// The resource lane in the hooks.
//
// A heavy shell command gets a lease from the lane before it runs; one that
// does not fit is held with the reason and the session's place in the queue.
// After a tool call and with a prompt, the session renews what it holds and
// is given the lane's questions (is this still yours? the Mac is running hot)
// as context on the hook's one answer line. At SessionEnd the lane collects
// what the session left.
//
// It is never a governance control: every call has a short budget, and a lane
// that is not installed, not running, of another version, slow or wrong is a
// lane that is not there. Nothing here denies a call for any reason but the
// lane's own refusal, and nothing here panics into the hook.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// The lane's budgets inside a hook. The gate decides whether a command runs,
// so it waits a little longer; the rest are notes and bookkeeping. Codex
// clamps SessionEnd to 3 s for everything the hook does.
const (
	resourceGateBudget = 2 * time.Second
	resourceNoteBudget = time.Second
	resourceEndBudget  = time.Second
	// The Vault's part of resourceEndBudget. It is asked first, so a slow sweep of what the
	// session left cannot keep a grant alive.
	vaultEndBudget = 400 * time.Millisecond
)

// resourceSocket is the lane's socket under the OpenBox home, or "" when none
// is there: nothing is dialled for a lane that is not installed. A variable
// for tests.
var resourceSocket = func() string {
	home, err := devconfig.Home()
	if err != nil {
		return ""
	}
	sock := lane.SocketPath(filepath.Join(home, "resources"))
	if fi, err := os.Lstat(sock); err != nil || fi.Mode()&os.ModeSocket == 0 {
		return ""
	}
	return sock
}

var errNoResourceLane = errors.New("no resource lane")

// ResourceEvent is what a hook tells the lane. Agent is the lane's name for
// the tool: claude, codex or muse.
type ResourceEvent struct {
	Agent      string
	Session    string
	Cwd        string
	Tool       string
	Input      json.RawMessage
	Background bool   // the shell command runs in the background
	Reason     string // SessionEnd's reason
	Subagent   bool   // the session is a subagent's, and its parent goes on
	Output     string // what a failed call printed, to recognise the process limit
}

func (e ResourceEvent) req() api.Req {
	return api.Req{Session: e.Session, Agent: e.Agent, Cwd: e.Cwd, Via: "hook", Reason: e.Reason}
}

// isResourceShell reports whether a tool runs a shell command that the lane is
// told about. Claude Code's PowerShell tool is one on Windows only.
func isResourceShell(goos, tool string) bool {
	return tool == "Shell" || check.KindOf(tool) == check.KindShell || goos == "windows" && tool == "PowerShell"
}

// command is the shell command the call runs, or "".
func (e ResourceEvent) command() string {
	if !isResourceShell(runtime.GOOS, e.Tool) {
		return ""
	}
	cmd, ok := shellcmd.FromToolInput(e.Input)
	if !ok {
		return ""
	}
	return strings.TrimSpace(cmd)
}

// inputInBackground reads a shell tool's own "run it in the background" flag.
func inputInBackground(input json.RawMessage) bool {
	var in struct {
		RunInBackground bool `json:"run_in_background"`
		IsBackground    bool `json:"is_background"`
	}
	_ = json.Unmarshal(input, &in)
	return in.RunInBackground || in.IsBackground
}

func resourceCall(budget time.Duration, path string, req api.Req, out any) error {
	sock := resourceSocket()
	if sock == "" {
		return errNoResourceLane
	}
	api.SocketPath = sock
	return api.CallTimeout(budget, path, req, out)
}

// ResourceGate asks the lane for a lease when a PreToolUse call runs a heavy
// shell command. It returns the reason to hold the call with, or "" to let it
// go on; every failure lets it go on.
func ResourceGate(logger *log.Logger, ev ResourceEvent) (deny string) {
	defer func() {
		if r := recover(); r != nil {
			logger.Printf("resources: gate: %v (the call goes on)", r)
			deny = ""
		}
	}()
	cmd := ev.command()
	if cmd == "" {
		return ""
	}
	req := ev.req()
	req.Cmd, req.CmdShown, req.Gate = cmd, redact(cmd), true
	var resp api.TouchResp
	if err := resourceCall(resourceGateBudget, "/touch", req, &resp); err != nil {
		if !errors.Is(err, errNoResourceLane) {
			logger.Printf("resources: gate: %v (the call goes on)", err)
		}
		return ""
	}
	if resp.Refuse != "" {
		return TruncateBytes(resp.Refuse, 3800)
	}
	if resp.Acquire != nil && !resp.Acquire.Granted {
		return ResourceDenyText(resp.Kind, resp.Acquire.Reason)
	}
	writeTrialLimit(logger, ev, cmd, resp.RunLimit)
	return ""
}

// ResourceDenyText is the reason a held heavy command is given.
func ResourceDenyText(kind, reason string) string {
	return TruncateBytes("OpenBox held this command: there is not enough memory for a "+kind+" lease right now. "+reason+
		" If you hold something you no longer need, free it (openbox resources release LEASE); "+
		"`openbox resources status` shows who holds what. Do not try to get around this check.", 3800)
}

// ResourceRenew renews what the session holds. After a tool call the shell
// command is reported too, so what it started is credited to the session. It
// reports whether the lane answered.
func ResourceRenew(logger *log.Logger, ev ResourceEvent) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			logger.Printf("resources: renew: %v", r)
			ok = false
		}
	}()
	req := ev.req()
	if cmd := ev.command(); cmd != "" {
		req.Cmd, req.CmdShown, req.RunInBackground = cmd, redact(cmd), ev.Background || inputInBackground(ev.Input)
		writeTrialLimit(logger, ev, cmd, 0) // it has read its limit by now
	}
	if err := resourceCall(resourceNoteBudget, "/renew", req, nil); err != nil {
		if !errors.Is(err, errNoResourceLane) {
			logger.Printf("resources: renew: %v", err)
		}
		return false
	}
	return true
}

// ResourceNotes is what a hook adds to its answer from the lane.
type ResourceNotes struct {
	Text string
	// told tells the lane that the agent was given the runaway messages in Text. They count
	// as told only then, so one that was never written is given again.
	told func()
}

// ResourceNote renews what the session holds (ResourceRenew) and returns the
// lane's messages for it, for the hook's additionalContext: what was stopped,
// then the lane's questions. Questions it returns count as delivered: call it
// only on a hook whose answer the tool reads.
func ResourceNote(logger *log.Logger, ev ResourceEvent) (note ResourceNotes) {
	if !ResourceRenew(logger, ev) {
		return ResourceNotes{}
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Printf("resources: inbox: %v", r)
			note = ResourceNotes{}
		}
	}()
	var inbox api.InboxResp
	if err := resourceCall(resourceNoteBudget, "/inbox", ev.req(), &inbox); err != nil {
		logger.Printf("resources: inbox: %v", err)
		return ResourceNotes{}
	}
	var parts, ids []string
	size := 0
	for _, i := range inbox.Incidents {
		if size += len(i.Text) + 2; size > warningContextBytes {
			break // the rest is given with the next answer
		}
		parts, ids = append(parts, i.Text), append(ids, i.ID)
	}
	if len(ids) == 0 && ev.command() != "" && processRefused(ev.Output) {
		if limit := publishedLimit(); limit > 0 {
			parts = append(parts, runaway.RefusedNote(limit))
		}
	}
	note.Text = TruncateBytes(strings.Join(append(parts, inbox.Questions...), "\n\n"), warningContextBytes)
	if len(ids) > 0 {
		note.told = func() {
			req := ev.req()
			req.IncidentIDs = ids
			if err := resourceCall(resourceNoteBudget, "/told", req, nil); err != nil {
				logger.Printf("resources: told: %v", err)
			}
		}
	}
	return note
}

// ResourceTurnEnd is the reminder for an agent that ends its turn with a
// runaway unfixed, or nil. The lane gives it until it was sent once.
func ResourceTurnEnd(logger *log.Logger, ev ResourceEvent) *CleanupAsk {
	var resp api.InboxResp
	if err := resourceCall(resourceNoteBudget, "/turn-end", ev.req(), &resp); err != nil {
		if !errors.Is(err, errNoResourceLane) {
			logger.Printf("resources: turn end: %v", err)
		}
		return nil
	}
	if len(resp.Incidents) == 0 {
		return nil
	}
	note := resp.Incidents[0]
	return &CleanupAsk{Text: TruncateBytes(note.Text, warningContextBytes), Sent: func() {
		req := ev.req()
		req.IncidentIDs, req.Reminder = strings.Split(note.ID, ","), true
		if err := resourceCall(resourceNoteBudget, "/told", req, nil); err != nil {
			logger.Printf("resources: told: %v", err)
		}
	}}
}

// ResourceEnd tells the lane the session is over: its leases are released and
// what it left is collected (paused, then stopped, restorably; in dry run only
// reported). The Vault ends the access it was given, so the next chat of the
// same agent process asks the developer again.
func ResourceEnd(logger *log.Logger, ev ResourceEvent) {
	defer func() {
		if r := recover(); r != nil {
			logger.Printf("resources: end: %v", r)
		}
	}()
	deadline := time.Now().Add(resourceEndBudget)
	if !ev.Subagent {
		if err := resourceCall(vaultEndBudget, "/vault/session_end", ev.req(), nil); err != nil && !errors.Is(err, errNoResourceLane) {
			logger.Printf("resources: vault end: %v", err)
		}
	}
	if err := resourceCall(time.Until(deadline), "/end", ev.req(), nil); err != nil && !errors.Is(err, errNoResourceLane) {
		logger.Printf("resources: end: %v", err)
	}
}

// WithResourceNote merges the lane's messages into the hook's one answer line
// (WithContextNote), and tells the lane once the line that carries them was
// written.
func WithResourceNote(stdout io.Writer, hook string, note ResourceNotes, maxBytes int) (io.Writer, func()) {
	if note.told == nil || stdout == nil {
		return WithContextNote(stdout, hook, note.Text, maxBytes)
	}
	seen := &writtenLine{w: stdout}
	w, finish := WithContextNote(seen, hook, note.Text, maxBytes)
	return w, func() {
		finish()
		if seen.carried {
			note.told()
		}
	}
}

// writtenLine notices a runaway message that was written whole.
type writtenLine struct {
	w       io.Writer
	carried bool
}

func (s *writtenLine) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err == nil && n == len(p) && bytes.Contains(p, []byte("Catalyst stopped `")) {
		s.carried = true
	}
	return n, err
}
