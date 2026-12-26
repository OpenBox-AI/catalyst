package runaway

import (
	"slices"
	"strings"
	"time"
)

// Incident states.
const (
	Waiting  = "waiting"   // the agent was told, and has not fixed it yet
	Trial    = "trial"     // the code changed: one run with a tighter limit
	NeedsYou = "needs_you" // it ran away again: only the developer decides
	Allowed  = "allowed"   // the developer allowed one run
	Blocked  = "blocked"   // the developer keeps it blocked
	Resolved = "resolved"
)

// Expiry is how long an incident holds a command.
const Expiry = 30 * 24 * time.Hour

// maxIncidents bounds what is kept.
const maxIncidents = 100

// Incident is one runaway in one project, and what became of it.
type Incident struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Agent   string `json:"agent"`
	Session string `json:"session"`
	// Command is what is shown: secrets removed, one line. Runs is what it executes, hashed
	// by the caller, and is what a retry is compared with.
	Command string   `json:"command"`
	Runs    []string `json:"runs"`
	// Also is what the same incident ran away as before.
	Also [][]string `json:"also,omitempty"`
	Code string     `json:"code"` // the project's code when it ran away
	Finding
	Peak    int       `json:"peak"`
	PeakMB  float64   `json:"peak_mb"`
	State   string    `json:"state"`
	Times   int       `json:"times"` // how often it ran away
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	Left    bool      `json:"left,omitempty"` // some processes did not end
	// Told are the sessions that were given the message. Reminded: the agent ended its turn with
	// this open and was reminded; Unresolved: it ended another one after that.
	Told       []string `json:"told,omitempty"`
	Reminded   bool     `json:"reminded,omitempty"`
	Unresolved bool     `json:"unresolved,omitempty"`
}

// Open reports whether the incident still decides about its command.
func (i *Incident) Open(now time.Time) bool {
	return i.State != Resolved && now.Sub(i.Updated) < Expiry
}

// matches reports whether a command that executes runs executes all that the incident's did.
func (i *Incident) matches(runs []string) bool {
	return within(i.Runs, runs) || slices.ContainsFunc(i.Also, func(old []string) bool { return within(old, runs) })
}

func within(all, runs []string) bool {
	return len(all) > 0 && !slices.ContainsFunc(all, func(r string) bool { return !slices.Contains(runs, r) })
}

// Match returns the open incident that a command in project belongs to, or nil.
func Match(list []*Incident, project string, runs []string, now time.Time) *Incident {
	for k := len(list) - 1; k >= 0; k-- {
		if i := list[k]; i.Project == project && i.Open(now) && i.matches(runs) {
			return i
		}
	}
	return nil
}

// Answer is what the agent may do with a command.
type Answer struct {
	Refuse string // the reason, or "" to let it run
	Trial  bool   // it runs with the tighter limit
	Free   bool   // the developer allowed it: twice the limit, and memory and disk are left alone
}

// Decide answers a command that matches i. code is the project's code now, and running whether
// a run for this incident is still alive.
func (i *Incident) Decide(code string, running bool, now time.Time) Answer {
	switch i.State {
	case Waiting:
		if code == "" {
			return Answer{Refuse: i.refusal("Catalyst could not read the project's code, so it cannot tell whether that changed. The developer can allow one run, in Catalyst under Settings > Resources.")}
		}
		if i.Code == "" {
			i.Code = code
			return Answer{Refuse: i.refusal("Catalyst could not read the project's code when it stopped the command, so it compares with the code from now on. If you have fixed the cause already, the developer can allow one run, in Catalyst under Settings > Resources.")}
		}
		if code == i.Code {
			return Answer{Refuse: i.refusal("The code has not changed since then, so Catalyst did not start it. If the cause is outside this project, the developer can allow one run, in Catalyst under Settings > Resources.")}
		}
		i.State, i.Updated = Trial, now
		return Answer{Trial: true}
	case Trial:
		if running {
			return Answer{Refuse: i.refusal("The one trial run is still going. Wait for it to finish.")}
		}
		return Answer{Trial: true}
	case Allowed:
		if running {
			return Answer{Refuse: i.refusal("The one run that the developer allowed is still going. Wait for it to finish.")}
		}
		return Answer{Free: true}
	case NeedsYou:
		return Answer{Refuse: i.refusal("It ran away again after a change, so only the developer can allow it, in Catalyst under Settings > Resources. Do not try it in another form. Tell the developer what you changed and what you think starts the program, then stop.")}
	case Blocked:
		return Answer{Refuse: i.refusal("The developer keeps it blocked. Do not try it in another form.")}
	}
	return Answer{}
}

// Finished settles the incident whose trial or allowed run ended within its limits.
func (i *Incident) Finished(now time.Time) bool {
	if i.State != Trial && i.State != Allowed {
		return false
	}
	i.State, i.Updated, i.Unresolved = Resolved, now, false
	return true
}

// Record files a runaway. One that repeats an open incident, by its command or by the program
// that multiplied, counts as that incident and goes to the developer. It returns the list, the
// incident, and whether it is a repeat.
func Record(list []*Incident, n *Incident, now time.Time) ([]*Incident, *Incident, bool) {
	n.Created, n.Updated, n.State, n.Times = now, now, Waiting, 1
	for _, i := range list {
		if i.Project != n.Project || !i.Open(now) {
			continue
		}
		same := i.matches(n.Runs) || i.Why == Processes && n.Why == Processes && n.Program != "" && !Shell(n.Program) && i.Program == n.Program
		if !same {
			continue
		}
		i.Finding, i.Peak, i.PeakMB = n.Finding, max(i.Peak, n.Peak), max(i.PeakMB, n.PeakMB)
		if !slices.Equal(i.Runs, n.Runs) {
			i.Also = append(i.Also, i.Runs)
			i.Also = i.Also[max(0, len(i.Also)-10):]
		}
		i.Command, i.Runs, i.Code, i.Left = n.Command, n.Runs, n.Code, n.Left
		i.Agent, i.Session, i.Updated, i.Times = n.Agent, n.Session, now, i.Times+1
		i.State, i.Told, i.Reminded, i.Unresolved = NeedsYou, nil, false, false
		return list, i, true
	}
	list = append(list, n)
	if len(list) > maxIncidents {
		list = slices.Clone(list[len(list)-maxIncidents:])
	}
	return list, n, false
}

// Shell reports whether a program is a shell or a tool that every command uses: two commands
// that both ran many of it have nothing in common.
func Shell(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "dash", "fish", "ksh", "sleep", "env", "node", "python", "python3", "Python", "go", "make",
		"cargo", "rustc", "clang", "java", "ruby", "perl", "git", "powershell", "pwsh", "cmd":
		return true
	}
	return false
}

// Answer records what the developer decided: allow one run, or keep it blocked. They need not
// wait for the second runaway: the fix may lie outside the project's code.
func (i *Incident) Answer(allow bool, now time.Time) bool {
	if i.State == Resolved {
		return false
	}
	i.State, i.Updated, i.Unresolved = Blocked, now, false
	if allow {
		i.State = Allowed
	}
	return true
}

// Untold returns the messages for session that it has not been given.
func Untold(list []*Incident, session string, now time.Time) []*Incident {
	var out []*Incident
	for _, i := range list {
		if i.Session == session && (i.State == Waiting || i.State == NeedsYou) && i.Open(now) && !slices.Contains(i.Told, session) {
			out = append(out, i)
		}
	}
	return out
}

// Remind returns the reminder for a session that ends its turn and the incidents it names, once
// for each that the session left open. One that was reminded before is shown to the developer as
// unresolved.
func Remind(list []*Incident, session string, now time.Time) (text string, ids []string) {
	var out []string
	for _, i := range list {
		if i.Session != session || i.State != Waiting || !i.Open(now) {
			continue
		}
		if i.Reminded {
			i.Unresolved = true
			continue
		}
		ids = append(ids, i.ID)
		out = append(out, "Catalyst stopped `"+i.Command+"` during this task, and its cause is still open. Fix it now if it belongs to your task. If not, tell the developer that it is not fixed.")
	}
	return strings.Join(out, "\n\n"), ids
}
