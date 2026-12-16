package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/multiplayer"
)

// `openbox session peers` and `openbox session handoff`: personal
// Multiplayer (docs/architecture.md). Peers is read
// by the terminal and the app; a handoff is the developer's terminal only
// (the app no longer offers it: sessions coordinate through the room).

// peerView is one live session in `session peers --json`.
type peerView struct {
	Tool         string    `json:"tool"`
	Provider     string    `json:"provider"`
	SessionID    string    `json:"session_id"`
	SessionRef   string    `json:"session_ref,omitempty"`
	Checkout     string    `json:"checkout"`
	Branch       string    `json:"branch,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	LastActiveAt time.Time `json:"last_active_at"`
	Goal         string    `json:"goal,omitempty"`
	Restrictions []string  `json:"restrictions"`
	Areas        []string  `json:"areas"`
	RecentEdits  []string  `json:"recent_edits"`
	// Todo is the session's to-do list (its agent's plan); local only.
	Todo []string `json:"todo"`
	// Claims are the parts of the repository it claimed in the room.
	Claims []claimView `json:"claims"`
	// Shared is exactly what team presence publishes for this session, when
	// it is on and the repository has an origin remote.
	Shared *multiplayer.Heartbeat `json:"shared,omitempty"`
}

// repoView is one repository's live sessions.
type repoView struct {
	Repo string `json:"repo"`
	// Remote is the repository's origin as the team shares it, if any.
	Remote   string     `json:"remote,omitempty"`
	Sessions []peerView `json:"sessions"`
	// Teammates are teammates' sessions here (team presence),
	// from the list the resource lane last fetched.
	Teammates []teammateView `json:"teammates,omitempty"`
	// Messages are the room's questions, replies and notices between these
	// sessions, oldest first (kept two hours).
	Messages []messageView `json:"messages"`
}

type claimView struct {
	Path   string    `json:"path"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

type messageView struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	From      string    `json:"from_session_id"`
	FromTool  string    `json:"from_tool"`
	To        string    `json:"to_session_id"`
	InReplyTo string    `json:"in_reply_to,omitempty"`
	Text      string    `json:"text"`
	Release   []string  `json:"release"`
	At        time.Time `json:"at"`
	// Answered is set on a question once a reply to it has been sent.
	Answered bool `json:"answered,omitempty"`
}

type teammateView struct {
	Name       string    `json:"name"`
	Tool       string    `json:"tool"`
	Branch     string    `json:"branch,omitempty"`
	GoalTitle  string    `json:"goal_title,omitempty"`
	Areas      []string  `json:"areas"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

type peersOutput struct {
	Enabled bool `json:"enabled"`
	// Team is team presence: "" while it is off, "on", or "needs_plan" when the
	// organization's plan does not include it (it is part of Catalyst's team plan).
	Team string `json:"team,omitempty"`
	// UpgradeURL is the billing page for a hosted organization whose plan lacks team
	// presence; absent otherwise, and always for a self-hosted one.
	UpgradeURL string     `json:"upgrade_url,omitempty"`
	Repos      []repoView `json:"repos"`
}

// multiplayerClock is the registry's clock (tests); time.Now when nil.
var multiplayerClock func() time.Time

func multiplayerStore() (*multiplayer.Store, error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	s := multiplayer.Open(home)
	s.Now = multiplayerClock
	return s, nil
}

func (a *app) runSessionPeers(args []string) int {
	fs := a.newFlagSet("openbox session peers")
	asJSON := fs.Bool("json", false, "print the sessions as JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.errorf("usage: openbox session peers [--json]")
	}
	s, err := multiplayerStore()
	if err != nil {
		return a.errorf("%v", err)
	}
	out := peersOutput{Enabled: devconfig.ResolveMultiplayer(), Repos: []repoView{}}
	if out.Enabled && devconfig.ResolveTeamPresence() {
		out.Team = "on"
		if s.TeamState() == multiplayer.TeamStateNeedsPlan {
			out.Team = multiplayer.TeamStateNeedsPlan
			out.UpgradeURL = devconfig.PlanUpgradeURL(devconfig.ResolveBackendURL())
		}
	}
	byRepo := map[string]int{}
	for _, p := range s.LiveSessions() {
		in := hookflow.IntentOf(constraintsOrZero(p.Scope))
		v := peerView{
			Tool: multiplayer.ToolName(p.Scope.Provider), Provider: p.Scope.Provider, SessionID: p.Scope.SessionID,
			SessionRef: hookflow.PinnedSessionRef(p.Scope.Provider, p.Scope.SessionID),
			Checkout:   p.Scope.Checkout, Branch: p.Branch, StartedAt: p.StartedAt, LastActiveAt: p.Active,
			Goal: in.Goal, Restrictions: nonNil(in.Restrictions), Areas: nonNil(in.Areas), RecentEdits: []string{},
			Todo: nonNil(in.Todo), Claims: []claimView{},
		}
		for _, c := range p.Claims {
			v.Claims = append(v.Claims, claimView{Path: c.Path, Reason: c.Reason, At: c.At})
		}
		if p.Remote != "" && devconfig.ResolveTeamPresence() {
			if groups, ok := devconfig.ResolveTeamPresenceGroups(); ok {
				hb := multiplayer.HeartbeatFor(p, in, groups)
				v.Shared = &hb
			}
		}
		for i := len(p.Edits) - 1; i >= 0 && len(v.RecentEdits) < 10; i-- {
			v.RecentEdits = append(v.RecentEdits, p.Edits[i].Path)
		}
		i, ok := byRepo[p.Repo]
		if !ok {
			i = len(out.Repos)
			byRepo[p.Repo] = i
			rv := repoView{Repo: p.Repo, Remote: p.Remote, Messages: roomMessages(s, p.Repo)}
			if p.Remote != "" && devconfig.ResolveTeamPresence() {
				if c, err := s.Team(p.Remote); err == nil {
					for _, tm := range c.Teammates {
						rv.Teammates = append(rv.Teammates, teammateView{Name: tm.Name(), Tool: multiplayer.ToolName(tm.Tool),
							Branch: tm.Branch, GoalTitle: tm.GoalTitle, Areas: nonNil(tm.Areas), LastSeenAt: tm.LastSeenAt})
					}
				}
			}
			out.Repos = append(out.Repos, rv)
		}
		out.Repos[i].Sessions = append(out.Repos[i].Sessions, v)
	}
	if *asJSON {
		return a.printJSON(out)
	}
	if !out.Enabled {
		fmt.Fprintln(a.stdout, "Multiplayer is off (`openbox config set multiplayer true` turns it on).")
	}
	if out.Team == multiplayer.TeamStateNeedsPlan {
		fmt.Fprintln(a.stdout, "Team presence is not on your organization's plan: it is part of Catalyst's team plan. Your own sessions still share with each other. "+
			devconfig.TeamPlanAdvice(devconfig.ResolveBackendURL()))
	}
	if len(out.Repos) == 0 {
		fmt.Fprintln(a.stdout, "No live sessions.")
		return exitOK
	}
	now := time.Now()
	if multiplayerClock != nil {
		now = multiplayerClock()
	}
	for _, r := range out.Repos {
		fmt.Fprintf(a.stdout, "%s\n", repoLabel(r.Repo))
		for _, v := range r.Sessions {
			line := fmt.Sprintf("  %s %s", v.Tool, multiplayer.ShortID(v.SessionID))
			if v.Branch != "" {
				line += " on " + v.Branch
			}
			line += ", active " + multiplayer.Ago(now, v.LastActiveAt) + " (" + v.Checkout + ")"
			fmt.Fprintln(a.stdout, line)
			if v.Goal != "" {
				fmt.Fprintf(a.stdout, "    goal: %s\n", constraints.Quoted(v.Goal))
			}
			for _, rs := range v.Restrictions {
				fmt.Fprintf(a.stdout, "    restriction: %s\n", constraints.Quoted(rs))
			}
			if len(v.RecentEdits) > 0 {
				fmt.Fprintf(a.stdout, "    recently edited: %s\n", strings.Join(v.RecentEdits, ", "))
			}
			for _, t := range v.Todo {
				fmt.Fprintf(a.stdout, "    to-do: %s\n", constraints.Quoted(t))
			}
			for _, c := range v.Claims {
				fmt.Fprintf(a.stdout, "    claimed %s: %s\n", c.Path, constraints.Quoted(c.Reason))
			}
			if sh := v.Shared; sh != nil {
				line := fmt.Sprintf("    shared with your team (%s): %s", sh.AudienceType, sh.Repo)
				if sh.Branch != "" {
					line += " on " + sh.Branch
				}
				if len(sh.Areas) > 0 {
					line += ", in " + strings.Join(sh.Areas, ", ")
				}
				if sh.GoalTitle != "" {
					line += ", goal " + constraints.Quoted(sh.GoalTitle)
				}
				fmt.Fprintln(a.stdout, line)
			}
		}
		for _, tm := range r.Teammates {
			line := fmt.Sprintf("  teammate %s, %s", tm.Name, tm.Tool)
			if tm.Branch != "" {
				line += " on " + tm.Branch
			}
			line += ", active " + multiplayer.Ago(now, tm.LastSeenAt)
			fmt.Fprintln(a.stdout, line)
			if tm.GoalTitle != "" {
				fmt.Fprintf(a.stdout, "    goal: %s\n", constraints.Quoted(tm.GoalTitle))
			}
			if len(tm.Areas) > 0 {
				fmt.Fprintf(a.stdout, "    works in: %s\n", strings.Join(tm.Areas, ", "))
			}
		}
		for _, m := range r.Messages {
			line := fmt.Sprintf("  %s %s from %s %s (%s): %s", m.Kind, m.ID, m.FromTool, multiplayer.ShortID(m.From),
				multiplayer.Ago(now, m.At), constraints.Quoted(m.Text))
			if len(m.Release) > 0 {
				line += "; released " + strings.Join(m.Release, ", ")
			}
			fmt.Fprintln(a.stdout, line)
		}
	}
	return exitOK
}

// repoLabel shows a repository by its folder: the common dir's parent for
// "<repo>/.git".
func repoLabel(repo string) string {
	if strings.HasSuffix(repo, "/.git") {
		return strings.TrimSuffix(repo, "/.git")
	}
	return repo
}

func constraintsOrZero(scope constraints.Scope) constraints.State {
	if !devconfig.ResolveLocalConstraints() {
		return constraints.State{}
	}
	st, err := constraints.Load(scope)
	if err != nil {
		return constraints.State{}
	}
	return st
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

const sessionHandoffUsage = "usage: openbox session handoff --from <session id> --to <session id> [--json]"

type handoffOutput struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Goal     string   `json:"goal,omitempty"`
	GoalSet  bool     `json:"goal_set"`
	KeptGoal string   `json:"kept_goal,omitempty"`
	Added    []string `json:"added"`
	Already  int      `json:"already"`
}

func (a *app) runSessionHandoff(args []string) int {
	fs := a.newFlagSet("openbox session handoff")
	from := fs.String("from", "", "the session whose goal and restrictions are handed over")
	to := fs.String("to", "", "the session to hand them to")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 || *from == "" || *to == "" {
		return a.errorf("%s", sessionHandoffUsage)
	}
	if !devconfig.ResolveLocalConstraints() {
		return a.errorf("a handoff copies a session's goal memory, and local goal memory is off (local_constraints)")
	}
	src, err := resolveSession(*from, nil)
	if err != nil {
		return a.errorf("--from: %v", err)
	}
	out := handoffOutput{From: src.state.SessionID, Added: []string{}}
	dst, err := resolveWritableSession(*to, "")
	if err != nil {
		return a.errorf("--to: %v", err)
	}
	res, err := hookflow.ApplyHandoff(src.scope(), dst.scope())
	if errors.Is(err, hookflow.ErrNothingToHandOff) {
		return a.errorf("%v", err)
	}
	if err != nil {
		return a.errorf("cannot hand off: %v", err)
	}
	for _, c := range res.Added {
		a.compileAdded(res.To, c, res.Revision)
		out.Added = append(out.Added, c.ID+" "+c.Text)
	}
	out.To, out.Goal, out.GoalSet, out.KeptGoal, out.Already = dst.state.SessionID, res.Goal, res.GoalSet, res.KeptGoal, res.Already
	if *asJSON {
		return a.printJSON(out)
	}
	switch {
	case res.GoalSet:
		fmt.Fprintf(a.stdout, "goal: %s\n", constraints.Quoted(res.Goal))
	case res.KeptGoal != "":
		fmt.Fprintf(a.stdout, "goal kept: %s (you set it there; a handoff never replaces it)\n", constraints.Quoted(res.KeptGoal))
	}
	for _, c := range res.Added {
		fmt.Fprintf(a.stdout, "%s %s (added)\n", c.ID, constraints.Quoted(c.Text))
	}
	if res.Already > 0 {
		fmt.Fprintf(a.stdout, "%d restriction(s) were already there\n", res.Already)
	}
	fmt.Fprintln(a.stdout, "The session is told on its next prompt.")
	return exitOK
}

// roomMessages is the room's messages in repo for the desktop's view. A
// message to a session that has since ended names no session.
func roomMessages(s *multiplayer.Store, repo string) []messageView {
	sid := map[string]string{}
	for _, p := range s.LiveSessions() {
		sid[p.Key()] = p.Scope.SessionID
	}
	msgs := s.RoomMessages(repo)
	answered := map[string]bool{}
	for _, m := range msgs {
		if m.Kind == multiplayer.KindReply {
			answered[m.InReplyTo] = true
		}
	}
	out := []messageView{}
	for _, m := range msgs {
		out = append(out, messageView{ID: m.ID, Kind: m.Kind, From: m.From.SessionID, FromTool: multiplayer.ToolName(m.From.Provider),
			To: sid[m.To], InReplyTo: m.InReplyTo, Text: m.Text, Release: nonNil(m.Release), At: m.At,
			Answered: m.Kind == multiplayer.KindAsk && answered[m.ID]})
	}
	return out
}
