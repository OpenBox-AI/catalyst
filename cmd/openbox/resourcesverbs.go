package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/manager"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

const resourcesUsage = `openbox resources: memory for the agent sessions on this machine

Leases (an agent's hooks take these by themselves; these are for scripts and waiting)
  openbox resources acquire --kind K --purpose "why" [--mem GB] [--ttl MIN] [--until MIN] [--wait]
  openbox resources release LEASE | --all          release a lease, or all of yours
  openbox resources claim RESOURCE --purpose "why" adopt something already running
  openbox resources disown RESOURCE                "not mine", answering a question about it
  openbox resources yield LEASE --cost none|low|high [--restart-seconds N]
  openbox resources inbox                          questions waiting for this session
  openbox resources whoami                         who the lane takes you for

Looking
  openbox resources status [--json] [--stopped]    memory, leases, what is running
  openbox resources review [--all] [--json]        pause/stop decisions to mark right or wrong
  openbox resources review mark ID right|wrong [--note "..."]
  openbox resources receipt [--days 7] [--json]    what was freed, found, made to wait and restored

Acting (from a terminal, pinning, settings and overriding others wait for approval in the OpenBox app)
  openbox resources stop RESOURCE                  stop something now (it can be restored)
  openbox resources resume RESOURCE | --all        thaw something that was paused
  openbox resources restore RESOURCE | --last      bring back something that was stopped
  openbox resources collect                        stop now what ended sessions left
  openbox resources leak accept|dismiss LEAK       restart (or stop) a leaking process, or leave it
  openbox resources pin RESOURCE | unpin RESOURCE  never / again pause or stop it
  openbox resources priority SESSION urgent|normal
  openbox resources bypass [MINUTES|off]           let everything through for a while
  openbox resources config [--dry-run=BOOL] [--auto-stop LEVEL=on|off] [--grace MIN] [--headroom GB] [--idle MIN] [--pause MIN]
                                                   [--runaway-stop=BOOL]
  openbox resources incident ID allow|block        allow one run of a command that ran away twice, or keep it blocked
  openbox resources approve|deny APPROVAL          answer a waiting approval (the OpenBox app only)

  openbox resources serve                          the lane itself (installed by openbox init)

Every verb takes --dir (default <OpenBox home>/resources) and --json (the answer as one JSON line).
`

// resourcesFlags is every flag the verbs read; each verb uses its own few.
type resourcesFlags struct {
	dir, kind, purpose, cost, dryRun, autoStop, note string
	runawayStop                                      string
	mem, headroom                                    float64
	ttl, until, grace, idle, pause, days, restart    int
	wait, all, last, asJSON, stopped                 bool
}

// resourcesVerb runs one client verb against the lane's socket.
func (a *app) resourcesVerb(verb string, args []string) int {
	if verb == "help" || verb == "-h" || verb == "--help" {
		fmt.Fprint(a.stdout, resourcesUsage)
		return exitOK
	}
	var pos []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	var f resourcesFlags
	fs := flag.NewFlagSet("resources "+verb, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	fs.StringVar(&f.dir, "dir", "", "the lane's directory (default <OpenBox home>/resources)")
	fs.StringVar(&f.kind, "kind", "", "lease kind")
	fs.StringVar(&f.purpose, "purpose", "", "why you need it")
	fs.Float64Var(&f.mem, "mem", 0, "memory in GB (default: the lane's estimate)")
	fs.IntVar(&f.ttl, "ttl", 0, "lease lifetime in minutes")
	fs.IntVar(&f.until, "until", 0, "you need it for this many minutes; the lease ends then")
	fs.BoolVar(&f.wait, "wait", false, "if queued, stay until the lease is granted (at most 30 minutes)")
	fs.BoolVar(&f.all, "all", false, "all of yours / everything")
	fs.BoolVar(&f.last, "last", false, "the most recent one")
	fs.BoolVar(&f.asJSON, "json", false, "print the answer as one JSON line")
	fs.BoolVar(&f.stopped, "stopped", false, "status: also list what was stopped")
	fs.StringVar(&f.dryRun, "dry-run", "", "config: true or false")
	fs.StringVar(&f.runawayStop, "runaway-stop", "", "config: true or false; end a command that starts too many processes or uses up memory or disk")
	fs.StringVar(&f.autoStop, "auto-stop", "", "config: level=on|off (owner_gone, unclaimed, idle_lease, engine_restart, xcode_helpers)")
	fs.IntVar(&f.grace, "grace", 0, "config: minutes something may run unclaimed before it is paused")
	fs.Float64Var(&f.headroom, "headroom", 0, "config: GB kept free after any grant")
	fs.IntVar(&f.idle, "idle", 0, "config: minutes unused before a holder is asked")
	fs.IntVar(&f.pause, "pause", -1, "config: minutes paused before it is stopped (0 stops directly)")
	fs.StringVar(&f.note, "note", "", "review: a note with the mark")
	fs.StringVar(&f.cost, "cost", "", "yield: none, low or high")
	fs.IntVar(&f.restart, "restart-seconds", 0, "yield: how long bringing it back would take")
	fs.IntVar(&f.days, "days", 7, "receipt: how many days back")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	pos = append(pos, fs.Args()...)
	dir := f.dir
	if dir == "" {
		home, err := devconfig.Home()
		if err != nil {
			fmt.Fprintln(a.stderr, "resources:", err)
			return exitError
		}
		dir = resourcesDir(home)
	}
	api.SocketPath = lane.SocketPath(dir)
	c := resourcesClient{stdout: a.stdout, stderr: a.stderr, f: f, pos: pos}
	return c.run(verb)
}

type resourcesClient struct {
	stdout, stderr io.Writer
	f              resourcesFlags
	pos            []string
}

func (c resourcesClient) arg(i int) string {
	if i < len(c.pos) {
		return c.pos[i]
	}
	return ""
}

// out prints v as one JSON line with --json, else runs text.
func (c resourcesClient) out(v any, text func()) {
	if c.f.asJSON {
		if b, err := resourcesJSON(v); err == nil {
			fmt.Fprintf(c.stdout, "%s\n", b)
		}
		return
	}
	text()
}

// resourcesJSON is v as the one-line document the desktop app reads: an
// object carrying the schema version, as `resources status --json` does.
func resourcesJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil || doc == nil {
		return nil, fmt.Errorf("resources: the answer is not a JSON object")
	}
	doc["schema_version"] = json.RawMessage(strconv.Itoa(resourcesSchemaVersion))
	return json.Marshal(doc)
}

func (c resourcesClient) run(verb string) int {
	f := c.f
	req := api.Req{Via: "cli"}
	req.Cwd, _ = os.Getwd()
	var err error
	switch verb {
	case "acquire":
		return c.acquire(req)
	case "release":
		req.LeaseID, req.All = c.arg(0), f.all
		if req.LeaseID == "" && !f.all {
			return c.usage("give a lease id, or --all for every lease of yours")
		}
		var r api.CountResp
		if err = c.callApproved("/release", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintf(c.stdout, "released %d lease(s)\n", r.N) })
		}
	case "renew":
		var r api.CountResp
		if err = api.Call("/renew", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintf(c.stdout, "renewed %d lease(s)\n", r.N) })
		}
	case "claim":
		req.ResourceID, req.Purpose, req.TTLMinutes, req.UntilMinutes = c.arg(0), f.purpose, f.ttl, f.until
		var r api.ClaimResp
		if err = api.Call("/claim", req, &r); err == nil {
			c.out(r, func() {
				v := "verified"
				if !r.Verified {
					v = "UNVERIFIED"
				}
				fmt.Fprintf(c.stdout, "%s is held by lease %s (%s: %s)\n", req.ResourceID, r.Lease.ID, v, r.Evidence)
			})
		}
	case "yield":
		req.LeaseID, req.Cost, req.RestartSeconds = c.arg(0), f.cost, f.restart
		var r api.CountResp
		if err = api.Call("/yield", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintln(c.stdout, r.Note) })
		}
	case "disown":
		req.ResourceID = c.arg(0)
		if err = api.Call("/disown", req, nil); err == nil {
			c.out(map[string]bool{"ok": true}, func() { fmt.Fprintln(c.stdout, "noted: not yours") })
		}
	case "whoami":
		var r api.Caller
		if err = api.Call("/whoami", req, &r); err == nil {
			c.out(r, func() { b, _ := json.Marshal(r); fmt.Fprintf(c.stdout, "%s\n", b) })
		}
	case "inbox":
		req.All = true
		var r api.InboxResp
		if err = api.Call("/inbox", req, &r); err == nil {
			c.out(r, func() {
				if len(r.Questions) == 0 {
					fmt.Fprintln(c.stdout, "no questions")
				}
				for _, q := range r.Questions {
					fmt.Fprintln(c.stdout, q)
				}
			})
		}
	case "pin", "unpin":
		on := verb == "pin"
		req.ResourceID, req.Pinned = c.arg(0), &on
		if err = c.callApproved("/pin", req, nil); err == nil {
			c.out(map[string]bool{"pinned": on}, func() { fmt.Fprintf(c.stdout, "%sned %s\n", verb, req.ResourceID) })
		}
	case "priority":
		v, ok := map[string]int{"urgent": 1, "normal": 0}[c.arg(1)]
		if c.arg(0) == "" || !ok {
			return c.usage("openbox resources priority SESSION urgent|normal")
		}
		req.ResourceID, req.Priority = c.arg(0), &v
		if err = c.callApproved("/priority", req, nil); err == nil {
			c.out(map[string]int{"priority": v}, func() { fmt.Fprintf(c.stdout, "%s is now %s\n", c.arg(0), c.arg(1)) })
		}
	case "stop":
		req.ResourceID = c.arg(0)
		var r api.StopResp
		if err = c.callApproved("/stop", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintf(c.stdout, "stopping %s. Bring it back with: %s\n", req.ResourceID, r.Restart) })
		}
	case "resume":
		req.ResourceID, req.All = c.arg(0), f.all
		var r api.CountResp
		if err = api.Call("/resume", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintf(c.stdout, "resumed %d\n", r.N) })
		}
	case "restore":
		req.ResourceID, req.All = c.arg(0), f.last
		var r api.AcquireResp
		if err = api.CallTimeout(30*time.Second, "/restore", req, &r); err == nil {
			if !r.Granted {
				c.out(r, func() { fmt.Fprintln(c.stderr, "refused:", r.Reason) })
				return exitUsage
			}
			c.out(r, func() {
				fmt.Fprintf(c.stdout, "restoring; it is held by lease %s\n", r.Lease.ID)
				if r.Note != "" {
					fmt.Fprintln(c.stdout, r.Note)
				}
			})
		}
	case "collect":
		var r api.CountResp
		if err = c.callApproved("/collect", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintf(c.stdout, "collecting %d thing(s) ended sessions left (%s)\n", r.N, r.Note) })
		}
	case "config":
		req.GraceMinutes, req.HeadroomGB, req.IdleMinutes = f.grace, f.headroom, f.idle
		if f.dryRun != "" {
			v, perr := parseResourcesBool(f.dryRun)
			if perr != nil {
				return c.usage("--dry-run: " + perr.Error())
			}
			req.DryRun = &v
		}
		if f.runawayStop != "" {
			v, perr := parseResourcesBool(f.runawayStop)
			if perr != nil {
				return c.usage("--runaway-stop: " + perr.Error())
			}
			req.RunawayStop = &v
		}
		if f.pause >= 0 {
			p := f.pause
			req.PauseMinutes = &p
		}
		if f.autoStop != "" {
			level, s, ok := strings.Cut(f.autoStop, "=")
			v, perr := parseResourcesBool(s)
			if !ok || level == "" || perr != nil {
				return c.usage(fmt.Sprintf("--auto-stop wants level=on|off, got %q", f.autoStop))
			}
			req.AutoStop = map[string]bool{level: v}
		}
		var cfg model.Config
		if err = c.callApproved("/config", req, &cfg); err == nil {
			c.out(cfg, func() { b, _ := json.MarshalIndent(cfg, "", "  "); fmt.Fprintf(c.stdout, "%s\n", b) })
		}
	case "review":
		if c.arg(0) == "mark" {
			req.DecisionID, req.Verdict, req.Note = c.arg(1), c.arg(2), f.note
		}
		req.All = f.all
		var r api.ReviewResp
		if err = api.Call("/review", req, &r); err == nil {
			c.out(r, func() { printResourcesReview(c.stdout, &r) })
		}
	case "leak":
		ok := c.arg(0) == "accept"
		if (!ok && c.arg(0) != "dismiss") || c.arg(1) == "" {
			return c.usage("openbox resources leak accept|dismiss LEAK (see openbox resources status)")
		}
		req.ResourceID, req.Approve = c.arg(1), &ok
		var r api.CountResp
		if err = c.callApproved("/leak", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintln(c.stdout, r.Note) })
		}
	case "incident":
		ok := c.arg(1) == "allow"
		if c.arg(0) == "" || (!ok && c.arg(1) != "block") {
			return c.usage("openbox resources incident ID allow|block (see openbox resources status)")
		}
		req.IncidentID, req.Approve = c.arg(0), &ok
		var r api.CountResp
		if err = c.callApproved("/incident", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintf(c.stdout, "%s: %s\n", c.arg(0), r.Note) })
		}
	case "approve", "deny":
		ok := verb == "approve"
		req.ApprovalID, req.Approve = c.arg(0), &ok
		var r api.ApprovalResp
		if err = api.Call("/approve", req, &r); err == nil {
			c.out(r, func() { fmt.Fprintf(c.stdout, "%s: %s\n", r.Approval.ID, r.Approval.State) })
		}
	case "bypass":
		n := 60
		switch v := c.arg(0); v {
		case "", "on":
		case "off", "0":
			n = 0
		default:
			m, perr := strconv.Atoi(v)
			if perr != nil || m < 0 {
				return c.usage("openbox resources bypass [MINUTES|off]")
			}
			n = m
		}
		req.UntilMinutes = n
		var r api.BypassResp
		if err = api.Call("/bypass", req, &r); err == nil {
			c.out(r, func() {
				if r.Until.IsZero() {
					fmt.Fprintln(c.stdout, "the resource lane is managing memory again")
					return
				}
				fmt.Fprintf(c.stdout, "everything is let through until %s; nothing is paused or stopped automatically. End it early: openbox resources bypass off\n",
					r.Until.Format("15:04"))
			})
		}
	case "receipt":
		req.Days = f.days
		var r api.Receipt
		if err = api.Call("/receipt", req, &r); err == nil {
			c.out(r, func() {
				fmt.Fprintf(c.stdout, "%s to %s: %s\n", r.Since.Format("Jan 2"), r.Until.Format("Jan 2"), r.Text)
			})
		}
	default:
		fmt.Fprintf(c.stderr, "openbox resources: unknown command %q\n\n%s", verb, resourcesUsage)
		return exitUsage
	}
	return c.fail(err)
}

// acquire asks for a lease; with --wait a queued request stays connected
// until it is granted (the lane answers then: nothing polls).
func (c resourcesClient) acquire(req api.Req) int {
	f := c.f
	if f.kind == "" || f.purpose == "" {
		return c.usage("--kind and --purpose are required")
	}
	req.Kind, req.Purpose, req.MemGB, req.TTLMinutes, req.UntilMinutes = f.kind, f.purpose, f.mem, f.ttl, f.until
	deadline := time.Now().Add(30 * time.Minute)
	for {
		var r api.AcquireResp
		asked, held := time.Now(), req.WaitSeconds > 0
		if err := api.CallTimeout(time.Duration(req.WaitSeconds)*time.Second+5*time.Second, "/acquire", req, &r); err != nil {
			return c.fail(err)
		}
		if r.Granted {
			c.out(r, func() {
				fmt.Fprintf(c.stdout, "granted lease %s: %s, %.1f GB%s\n", r.Lease.ID, r.Lease.Kind, r.Lease.MemGB,
					map[bool]string{true: " (reused)"}[r.Reused])
				fmt.Fprintf(c.stdout, "release it when done: openbox resources release %s\n", r.Lease.ID)
			})
			return exitOK
		}
		left := time.Until(deadline)
		if !f.wait || left <= 0 {
			c.out(r, func() {
				if r.Queue > 0 {
					fmt.Fprintf(c.stderr, "queued (number %d): %s\n", r.Queue, r.Reason)
					return
				}
				fmt.Fprintln(c.stderr, "refused:", r.Reason)
			})
			return exitUsage
		}
		if req.WaitSeconds == 0 && !f.asJSON {
			fmt.Fprintf(c.stderr, "waiting (number %d in the queue): %s\n", r.Queue, resourcesTrunc(r.Reason, 160))
		}
		req.WaitSeconds = max(1, int(left.Seconds()))
		// Not queued (a full disk, a busy CPU): it answered at once, so pace the retries here.
		if held && time.Since(asked) < 5*time.Second {
			pause := 20 * time.Second
			if left < pause {
				pause = left
			}
			time.Sleep(pause)
		}
	}
}

func (c resourcesClient) usage(msg string) int {
	fmt.Fprintln(c.stderr, "openbox resources:", msg)
	return exitUsage
}

func (c resourcesClient) fail(err error) int {
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, api.ErrDaemonDown):
		fmt.Fprintln(c.stderr, "openbox resources: the resource lane is not running; run `openbox init` to install it")
		return exitUnreachable
	default:
		fmt.Fprintln(c.stderr, "openbox resources:", err)
		return exitError
	}
}

// callApproved makes a privileged call; from a terminal it waits for the
// developer's answer in the OpenBox app.
func (c resourcesClient) callApproved(path string, req api.Req, out any) error {
	err := api.Call(path, req, out)
	var na *api.NeedsApproval
	if !errors.As(err, &na) {
		return err
	}
	fmt.Fprintf(c.stderr, "%s\nWaiting for your answer in the OpenBox app (2 minutes)...\n", na.Message)
	deadline := time.Now().Add(2*time.Minute + 5*time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		var r api.ApprovalResp
		if err := api.Call("/approval", api.Req{ApprovalID: na.ID}, &r); err != nil {
			return err
		}
		switch r.Approval.State {
		case "approved":
			if out != nil && r.Result != nil {
				b, _ := json.Marshal(r.Result)
				_ = json.Unmarshal(b, out)
			}
			return nil
		case "failed":
			return errors.New(r.Error)
		case "denied":
			return errors.New("denied in the OpenBox app")
		case "expired":
			return errors.New("not answered in time")
		}
	}
	return errors.New("not answered in time")
}

// parseResourcesBool reads a yes/no value. Anything else is an error, never a
// silent false.
func parseResourcesBool(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "t", "yes", "y", "on", "1":
		return true, nil
	case "false", "f", "no", "n", "off", "0":
		return false, nil
	}
	return false, fmt.Errorf("%q is not true or false (also accepted: yes/no, on/off, 1/0)", s)
}

func printResourcesReview(w io.Writer, r *api.ReviewResp) {
	rate := "no reviews yet"
	if r.FalseRate >= 0 {
		rate = fmt.Sprintf("%d of %d reviewed decisions were wrong (%.1f%%)", r.Wrong, r.Reviewed, 100*r.FalseRate)
	}
	fmt.Fprintln(w, "REVIEW  "+rate)
	if len(r.Decisions) == 0 {
		fmt.Fprintln(w, "  nothing to review")
		return
	}
	for _, d := range r.Decisions {
		v := d.Verdict
		if v == "" {
			v = "-"
		}
		dry := ""
		if d.DryRun {
			dry = " (would)"
		}
		fmt.Fprintf(w, "  %-8s %s %-7s%-8s %-26s %5.1f GB  %-5s %s\n", d.ID, d.Time.Format("Jan 2 15:04"), d.Action, dry,
			resourcesTrunc(d.Resource, 26), d.MemMB/1024, v, resourcesTrunc(d.Why, 60))
	}
	fmt.Fprintln(w, "\nmark one: openbox resources review mark ID right|wrong [--note \"why\"]")
}

func resourcesTrunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// printResourcesDetail is the text status beyond memory and what runs: what
// waits, leases, sessions and questions.
func printResourcesDetail(w io.Writer, st api.Status, showStopped bool) {
	mode := "auto-stop off: decisions are reported, nothing is paused or stopped"
	if !st.Config.DryRun {
		mode = "auto-stop on"
	}
	fmt.Fprintf(w, "headroom: %.1f GB can be granted now (%.1f GB promised, %.1f GB kept free); %s\n",
		max(0, st.HeadroomMB)/1024, st.PendingMB/1024, st.Config.HeadroomGB, mode)
	if st.HotSince != nil {
		fmt.Fprintf(w, "hot since %s: builds are refused and busy agents asked to ease off until it cools\n", st.HotSince.Local().Format("15:04"))
	}
	if st.FailOpen != "" {
		fmt.Fprintln(w, "open:", st.FailOpen+": every request is granted, nothing is paused or stopped")
	}
	if line := manager.AccuracyLine(st.Accuracy); line != "" {
		fmt.Fprintln(w, "accuracy:", line)
	}
	for _, n := range st.Notes {
		fmt.Fprintln(w, "note:", n)
	}
	if !st.Config.RunawayStop {
		fmt.Fprintln(w, "runaway protection: off")
	}
	for _, i := range st.Incidents {
		if !i.Open(time.Now()) {
			continue
		}
		fmt.Fprintf(w, "stopped: %s (%s, %s) in %s, %d processes at most; %s\n", i.Command, i.Agent, i.Why, i.Project, i.Peak, i.State)
		if i.State != runaway.Allowed && i.State != runaway.Trial {
			fmt.Fprintf(w, "  your answer: openbox resources incident %s allow|block\n", i.ID)
		}
	}
	for i, wt := range st.Waiters {
		fmt.Fprintf(w, "waiting: %d. %s wants %.1f GB for %s (since %s)\n", i+1, resourcesTrunc(wt.Session, 12), wt.NeedMB/1024, wt.Kind, wt.Since.Format("15:04:05"))
	}
	for _, ap := range st.Approvals {
		if ap.State == "pending" {
			fmt.Fprintf(w, "approve: %s: %s (answer in the OpenBox app)\n", ap.ID, ap.What)
		}
	}
	for _, l := range st.Leaks {
		ask := fmt.Sprintf("%s it: openbox resources leak accept %s", l.Action, l.ID)
		if l.Dismissed {
			ask = "left alone"
		}
		fmt.Fprintf(w, "leaking: %s (pid %d) %.1f -> %.1f GB since %s, %+.0f MB/h; %s\n", l.Name, l.PID, l.StartMB/1024,
			l.NowMB/1024, l.Since.Format("15:04"), l.RateMBh, ask)
	}
	ls := make([]*model.Lease, 0, len(st.Leases))
	for _, l := range st.Leases {
		ls = append(ls, l)
	}
	sort.Slice(ls, func(i, j int) bool { return ls[i].Created.Before(ls[j].Created) })
	fmt.Fprintf(w, "leases: %d\n", len(ls))
	for _, l := range ls {
		fmt.Fprintf(w, "  %-8s %-14s %5.1f GB  %-7s %-14s %s\n", l.ID, l.Kind, l.MemGB, l.Agent, resourcesTrunc(l.Session, 14), resourcesTrunc(l.Purpose, 50))
	}
	ss := make([]*model.Session, 0, len(st.Sessions))
	for _, s := range st.Sessions {
		if s.EndedAt == nil {
			ss = append(ss, s)
		}
	}
	sort.Slice(ss, func(i, j int) bool { return ss[i].LastSeen.After(ss[j].LastSeen) })
	fmt.Fprintf(w, "sessions: %d live\n", len(ss))
	for _, s := range ss {
		fmt.Fprintf(w, "  %-14s %-8s using %5.1f GB  %s\n", resourcesTrunc(s.ID, 14), s.Agent, s.FootprintMB/1024, s.Cwd)
	}
	if showStopped {
		fmt.Fprintln(w, "stopped (newest last; bring one back with openbox resources restore ID):")
		for _, s := range st.Stopped {
			why := resourcesTrunc(s.Why, 70)
			if s.Resource.RestartBlocked != "" {
				why += " (cannot be restored: start it yourself)"
			}
			fmt.Fprintf(w, "  %-26s %s  %s\n", resourcesTrunc(s.Resource.ID, 26), s.StoppedAt.Format("Jan 2 15:04"), why)
		}
	}
}
