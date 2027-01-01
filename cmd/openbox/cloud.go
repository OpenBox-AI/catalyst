package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cloudlink"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

const cloudUsage = "usage: openbox cloud connect [--repo DIR]... [--new-key] | serve [--addr " + cloudlink.DefaultAddr + "] | status [--json] | disconnect"

// runCloud links coding agents on cloud machines to this computer's Catalyst.
// `hook`, `check` and `sync` are the connector's own, for the cloud machine; everything
// else is the developer's and is refused in an agent's shell.
func (a *app) runCloud(args []string) int {
	if len(args) == 0 {
		return a.errorf("%s", cloudUsage)
	}
	switch args[0] {
	case "hook":
		return a.runCloudHook(args[1:])
	case "check":
		// The normal hook, but for the connector's home: a Catalyst installed on
		// the same machine checks with its own rules, not the developer's, so this
		// one never stands down for it or moves to its home (pinHookEnvironment).
		if len(args) != 2 || a.getenv(hookflow.EnvCloudThread) == "" {
			return exitError
		}
		a.cloudCheck = true
		return a.run([]string{"hook", cloudlink.Provider, args[1]})
	case "sync":
		return a.runCloudSync()
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v", err)
	}
	store := cloudlink.Store{Home: home}
	if args[0] == "status" {
		return a.runCloudStatus(store, args[1:])
	}
	if code, stop := a.refuseInAgentSession("openbox cloud " + args[0]); stop {
		return code
	}
	switch args[0] {
	case "connect":
		return a.runCloudConnect(store, args[1:])
	case "serve":
		return a.runCloudServe(store, args[1:])
	case "disconnect":
		if len(args) != 1 {
			return a.errorf("%s", cloudUsage)
		}
		if err := store.Disconnect(context.Background()); err != nil {
			return a.errorf("%v", err)
		}
		fmt.Fprintln(a.stdout, "Cloud threads can no longer reach this computer. Their history stays here.")
		return exitOK
	}
	return a.errorf("%s", cloudUsage)
}

type stringList []string

func (l *stringList) String() string     { return fmt.Sprint(*l) }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

var _ flag.Value = (*stringList)(nil)

func (a *app) runCloudConnect(store cloudlink.Store, args []string) int {
	fs := a.newFlagSet("openbox cloud connect")
	var dirs stringList
	fs.Var(&dirs, "repo", "a folder of a repository whose saved rules cloud threads may use; repeat for more")
	fresh := fs.Bool("new-key", false, "replace the key; the old one stops working")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		return a.errorf("%s", cloudUsage)
	}
	ctx := context.Background()
	// Every folder is checked before anything is saved.
	repos := map[string]string{}
	for _, dir := range dirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return a.errorf("%v", err)
		}
		root, repo := checkoutRepo(abs)
		if repo == "" {
			return a.errorf("%s is not a Git repository with an origin such as github.com/owner/name", dir)
		}
		repos[repo] = root
	}
	for repo, root := range repos {
		if err := store.ConnectRepo(ctx, repo, root); err != nil {
			return a.errorf("%v", err)
		}
		fmt.Fprintf(a.stdout, "Cloud threads of %s use the rules saved for %s.\n", repo, root)
	}
	o, err := store.Overview()
	if err != nil {
		return a.errorf("%v", err)
	}
	if o.Connected && !*fresh {
		if len(repos) == 0 {
			fmt.Fprintln(a.stdout, "A key exists already. Use --new-key to replace it.")
		}
		return exitOK
	}
	key, err := store.NewKey(ctx)
	if err != nil {
		return a.errorf("%v", err)
	}
	fmt.Fprintf(a.stdout, `
Key for the cloud environment, shown once:

  %s=%s

It can read your rules, ask you questions and add history. It cannot approve.

Next:
  1. Run `+"`openbox cloud serve`"+` and keep it open.
  2. Point a tunnel you trust at http://%s
  3. In the cloud environment, set %s to the tunnel's https:// address and add the key.
`, cloudlink.EnvKey, key, cloudlink.DefaultAddr, cloudlink.EnvURL)
	return exitOK
}

// checkoutRepo is the checkout that holds dir and its canonical repository,
// "" when it has none.
func checkoutRepo(dir string) (root, repo string) {
	root, err := sessionstate.CanonicalCheckout(dir)
	if err != nil {
		return dir, ""
	}
	return root, orgconstraints.CanonicalRepo(obgit.Git{Dir: root}.CanonicalRemote())
}

func (a *app) runCloudServe(store cloudlink.Store, args []string) int {
	fs := a.newFlagSet("openbox cloud serve")
	addr := fs.String("addr", cloudlink.DefaultAddr, "the loopback address to listen on")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		return a.errorf("%s", cloudUsage)
	}
	o, err := store.Overview()
	if err != nil {
		return a.errorf("%v", err)
	}
	if !o.Connected {
		return a.errorf("%v", cloudlink.ErrNotConnected)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Cloud threads are Claude Code, so its content capture setting on this
	// computer decides what is kept here.
	release, err := devconfig.BindProvider(cloudlink.Provider)
	if err != nil {
		return a.errorf("%v", err)
	}
	defer release()
	srv := &cloudlink.Server{Store: store, TraceDir: resolveTraceDir(a.getenv), Capture: devconfig.ResolveContentCapture}
	if err := srv.Serve(ctx, *addr, func(at net.Addr) {
		fmt.Fprintf(a.stdout, "Waiting for cloud threads on http://%s\nTheir questions appear in Decisions. Press Control-C to stop.\n", at)
	}); err != nil {
		return a.errorf("%v", err)
	}
	return exitOK
}

func (a *app) runCloudStatus(store cloudlink.Store, args []string) int {
	fs := a.newFlagSet("openbox cloud status")
	asJSON := fs.Bool("json", false, "print the status as JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		return a.errorf("%s", cloudUsage)
	}
	o, err := store.Overview()
	if err != nil {
		return a.errorf("%v", err)
	}
	if *asJSON {
		return a.printJSON(o)
	}
	if !o.Connected {
		fmt.Fprintln(a.stdout, "No cloud thread can reach this computer. Run `openbox cloud connect` to set it up.")
		return exitOK
	}
	last := "never"
	if !o.LastUse.IsZero() {
		last = o.LastUse.Local().Format(time.DateTime)
	}
	fmt.Fprintf(a.stdout, "A key is set. Last used: %s. Questions waiting: %d.\n", last, o.Waiting)
	names := make([]string, 0, len(o.Repos))
	for repo := range o.Repos {
		names = append(names, repo)
	}
	slices.Sort(names)
	for _, repo := range names {
		fmt.Fprintf(a.stdout, "  %s uses the rules saved for %s\n", repo, o.Repos[repo])
	}
	return exitOK
}

// cloudDecisions are the questions a cloud thread's session asked through the
// link, in the same form as a rule question.
func cloudDecisions(r sessionRef) (waiting, resolved []attentionItem) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, nil
	}
	asks, err := cloudlink.Store{Home: home}.SessionAsks(r.state.SessionID)
	if err != nil {
		return nil, nil
	}
	now := time.Now()
	for _, q := range asks {
		item := attentionItemOf(r, constraints.AskRecord{ID: q.ID, Path: q.Action, Method: constraints.MethodExact, Label: q.Summary, Reason: q.Reason, AskedAt: q.AskedAt})
		item.CloudAction, item.findingRefs = true, q.Refs
		if item.Reason == "" {
			item.Reason = q.Summary // the title may be cut
		}
		switch {
		case q.Status(now) == cloudlink.StatusWaiting:
			waiting = append(waiting, item)
		case q.Answer == cloudlink.StatusOnce:
			resolved = append(resolved, resolvedAs(item, askOutcome(constraints.AskContinue), q.AnsweredAt))
		case q.Answer == cloudlink.StatusNo:
			resolved = append(resolved, resolvedAs(item, askOutcome(constraints.AskStop), q.AnsweredAt))
		default:
			resolved = append(resolved, resolvedAs(item, decisionExpired, q.AskedAt.Add(cloudlink.AskLife)))
		}
	}
	return waiting, resolved
}

func cloudAskSummary(home string, r sessionRef, id string) string {
	asks, _ := cloudlink.Store{Home: home}.SessionAsks(r.state.SessionID)
	for _, q := range asks {
		if q.ID == id {
			return q.Action
		}
	}
	return id
}

// answerCloudQuestion is `session answer` for a cloud thread's question. The
// caller has already asked for the out-of-band confirmation an answer that
// releases needs.
func (a *app) answerCloudQuestion(r sessionRef, id string, once bool) error {
	home, err := devconfig.Home()
	if err != nil {
		return err
	}
	if once && lmsGOOS == "windows" && approvalsig.SignerConfirms() {
		// There the guard leaves the confirmation to the window that signs the
		// answer, and nothing is signed here.
		if e := confirmLasting(a.stderr, "openbox session answer", "let your agent in a cloud thread do this once: "+cloudAskSummary(home, r, id)); e != nil {
			return e
		}
	}
	q, err := cloudlink.Store{Home: home}.Answer(context.Background(), r.state.SessionID, id, once)
	if errors.Is(err, cloudlink.ErrNoAsk) && q.Answer != "" {
		answer := constraints.AskStop
		if q.Answer == cloudlink.StatusOnce {
			answer = constraints.AskContinue
		}
		return &constraints.AlreadyResolvedError{ID: q.ID, Answer: answer, At: q.AnsweredAt, Via: constraints.AnsweredInApp}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	if once {
		fmt.Fprintf(a.stdout, "%s: allowed once. The cloud thread can do exactly this action one time within the next hour.\n", q.ID)
	} else {
		fmt.Fprintf(a.stdout, "%s: kept blocked. The cloud thread is told not to do this.\n", q.ID)
	}
	return nil
}
