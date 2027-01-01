package store

import (
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

// minLearnMB is the smallest peak worth learning from; smaller learned values came from leases
// that never ran anything (a bug fixed in state version 2).
const minLearnMB = 100

// Migrate brings a loaded state to model.StateVersion and resets what does not survive a
// restart. It returns a note for each migration applied.
func Migrate(st *model.State, now time.Time) []string {
	var notes []string
	fresh := model.NewState()
	if st.Leases == nil {
		st.Leases = fresh.Leases
	}
	if st.Sessions == nil {
		st.Sessions = fresh.Sessions
	}
	if st.Resources == nil {
		st.Resources = fresh.Resources
	}
	if st.Pinned == nil {
		st.Pinned = fresh.Pinned
	}
	if st.Touches == nil {
		st.Touches = fresh.Touches
	}
	if st.Learned == nil {
		st.Learned = fresh.Learned
	}
	if st.LearnedDev == nil {
		st.LearnedDev = fresh.LearnedDev
	}
	if st.AgentSessions == nil {
		st.AgentSessions = fresh.AgentSessions
	}
	if st.Approvals == nil {
		st.Approvals = fresh.Approvals
	}
	if st.Leftovers == nil {
		st.Leftovers = fresh.Leftovers
	}
	if st.Trees == nil {
		st.Trees = fresh.Trees
	}

	// v0/v1 → v2: leases from before use tracking have no LastUsed; learned values below the
	// minimum came from leases that never ran anything.
	if st.Version < 2 {
		for _, l := range st.Leases {
			if l.LastUsed.IsZero() {
				l.LastUsed, l.IdleAsked = now, nil
				if l.Evidence == "" {
					l.Evidence = "held before evidence tracking"
				}
			}
		}
		for k, mb := range st.Learned {
			if mb < minLearnMB {
				delete(st.Learned, k)
				delete(st.LearnedDev, k)
			}
		}
		notes = append(notes, "migrated state to version 2 (use tracking, learned estimates cleaned)")
	}
	// v2 → v3: stopped list, approvals and decisions (initialised above); nothing to convert.
	if st.Version < 3 {
		notes = append(notes, "migrated state to version 3 (restore list, approvals, decision log)")
	}
	// v3 → v4: commands as typed are taken out of the logs (cleanLogs, in LoadState).
	if st.Version < 4 {
		for _, l := range st.Leases {
			if l != nil {
				l.Cmd, l.Purpose = "", withoutCommand(l.Purpose, l.Kind)
			}
		}
		for _, w := range st.Waiters {
			if w != nil {
				w.Cmd, w.Purpose = "", withoutCommand(w.Purpose, w.Kind)
			}
		}
		notes = append(notes, "migrated state to version 4 (no commands as typed in the logs)")
	}
	dropUnkept(st)
	st.Version = model.StateVersion

	// Not carried across a restart: orphan clocks restart, and questions are asked again.
	for _, r := range st.Resources {
		r.OrphanSince = nil
	}
	// Except what was said about heat: a session that eased off is owed the news that it cooled.
	kept := fresh.Questions
	for key, q := range st.Questions {
		if q != nil && (strings.HasPrefix(key, "hot:") || strings.HasPrefix(key, "cool:")) {
			kept[key] = q
		}
	}
	st.Questions = kept
	// A lease asked about before the restart is asked again: the clock on an answer to a
	// question that no longer exists would release it unheard.
	for _, l := range st.Leases {
		l.IdleAsked, l.TaskDoneAt, l.TaskDoneWhy = nil, nil, ""
	}
	// Approvals expire; a restart is a good moment to drop the stale ones.
	for id, a := range st.Approvals {
		if now.After(a.Expires) {
			delete(st.Approvals, id)
		}
	}
	return notes
}

// withoutCommand is a purpose with a command as typed replaced by its kind.
func withoutCommand(purpose, kind string) string {
	if strings.HasPrefix(purpose, model.AutoPurpose) {
		return model.AutoPurpose + kind
	}
	return purpose
}

// dropUnkept removes from a loaded state what older versions kept for a restart and this one
// does not: variables outside model.SplitEnv's list and command lines that hold a credential.
// Every load does it, as an older version may have written the file since.
func dropUnkept(st *model.State) {
	clean := func(argv, env *[]string, without *[]string) {
		kept, names := model.SplitEnv(*env)
		*env = kept
		for _, n := range names {
			if !slices.Contains(*without, n) {
				*without = append(*without, n)
			}
		}
		model.SortWithout(*without)
		*argv = model.SplitArgv(*argv)
	}
	res := func(r *model.Resource) {
		clean(&r.RestartArgv, &r.RestartEnv, &r.RestartWithout)
		r.Detail = model.HideStored(r.Detail)
	}
	for _, r := range st.Resources {
		if r != nil {
			res(r)
		}
	}
	for _, s := range st.Stopped {
		if s != nil {
			res(&s.Resource)
		}
	}
	for _, l := range st.Leases {
		if l != nil {
			l.Cmd, l.Purpose = model.HideStored(l.Cmd), model.HideStored(l.Purpose)
		}
	}
	for _, w := range st.Waiters {
		if w != nil {
			w.Cmd, w.Purpose = model.HideStored(w.Cmd), model.HideStored(w.Purpose)
		}
	}
	for _, i := range st.Incidents {
		if i != nil {
			i.Command = model.HideStored(i.Command)
		}
	}
	for _, a := range st.Approvals {
		if a != nil {
			a.What = model.HideStored(a.What)
		}
	}
	for _, l := range st.Leftovers {
		if l != nil {
			clean(&l.Argv, &l.Env, &l.Without)
		}
	}
}
