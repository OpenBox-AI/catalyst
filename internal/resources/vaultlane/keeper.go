//go:build darwin || linux

// Package vaultlane is the vault's part of the resource lane: an agent asks for access to an
// account (a GitHub App, an API key, AWS, a login) and says why; the developer approves it in
// the OpenBox app with Touch ID; the app's signed native helper reads the account's secret from
// the macOS Keychain and the app hands it to the lane, which mints a short-lived credential and
// keeps it in memory for as long as the grant lasts. The same agent process asking again for no
// more than it was given gets it without asking. A grant ends when it expires, when it is
// revoked, when its agent process exits, when its account changes, or when the lane stops.
// Nothing secret is ever written to disk, logged or put in a response other than the one that
// hands the credential to the command that asked.
package vaultlane

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vault"
)

const (
	// A vault request waits longer than a click would: the agent is blocked on it, and the
	// developer may be reading what it asks.
	approvalTTL = 5 * time.Minute
	// After a denial the same agent is refused that account for this long, so it cannot keep
	// the request coming.
	deniedQuiet = 2 * time.Minute
	keepGrants  = 200
	// An agent may have this many vault requests open at once.
	maxPending = 3
	// How often grants whose agent process is gone are looked for.
	sessionCheckEvery = 5 * time.Second
)

// StateFile is the vault's record in the lane's directory: the accounts (no secrets) and the
// grants given (no credentials).
const StateFile = "vault.json"

// Keeper holds the vault's accounts, the requests waiting for the developer, and the grants,
// with their credentials in memory only. The zero value is not usable: use New.
type Keeper struct {
	dir    string
	now    func() time.Time
	client *http.Client
	log    *slog.Logger

	// identify says who is on the other end of the socket; a seam for tests.
	identify func(ctx context.Context, path string, peer int, r api.Req) api.Caller
	// procStartID names one process with its PID; a seam for tests.
	procStartID func(pid int) (uint64, bool)
	proxyAddr   string
	team        TeamSource // nil: no Team Vault

	mu        sync.Mutex
	accounts  map[string]*model.VaultAccount
	teamAccts map[string]*model.VaultAccount // the Team Vault's, held in memory only
	teamErr   string                         // why the last listing failed
	teamPlan  bool                           // the organization's plan lacks the Team Vault
	grants    []*model.VaultGrant
	approvals map[string]*model.Approval
	// offers are the keys the lane offered for waiting requests (/vault/offer), newest last
	// and at most maxOffers each: a secret for one comes only sealed to one of its keys.
	offers    map[string][]*offered
	live      map[string]*liveGrant
	tok       map[string]string // proxy token -> grant ID
	dirty     bool
	lastCheck time.Time

	proxyOnce sync.Once
	proxyBase string
	proxyErr  error
	proxySrv  *http.Server

	wg sync.WaitGroup // revocations in flight
}

// liveGrant is a grant's credential, in memory only.
type liveGrant struct {
	cred *vault.Credential
	acct model.VaultAccount
	// ended is closed when the grant ends: the proxy cuts the requests it is still serving.
	ended chan struct{}
}

type revocation struct {
	acct  model.VaultAccount
	cred  *vault.Credential
	grant string
}

// Options configures a Keeper. Every field may be left zero.
type Options struct {
	Dir    string // where vault.json is kept; "" keeps nothing on disk
	Now    func() time.Time
	Client *http.Client // for GitHub, AWS and revocations
	Logger *slog.Logger
	// Identify replaces the process-table identity of callers (tests only).
	Identify func(ctx context.Context, path string, peer int, r api.Req) api.Caller
	// ProcStartID replaces the kernel's process start times (tests only).
	ProcStartID func(pid int) (uint64, bool)
	// ProxyAddr is where the API-key proxy listens (default 127.0.0.1:0).
	ProxyAddr string
	// Team reaches the organization's Team Vault; nil lists no team accounts.
	Team TeamSource
}

// New makes a Keeper and reads what an earlier lane recorded. Grants that were live when it
// stopped are ended: their credentials were in its memory.
func New(o Options) *Keeper {
	k := &Keeper{dir: o.Dir, now: o.Now, client: o.Client, log: o.Logger, identify: o.Identify,
		procStartID: o.ProcStartID, proxyAddr: o.ProxyAddr, team: o.Team,
		accounts: map[string]*model.VaultAccount{}, teamAccts: map[string]*model.VaultAccount{},
		approvals: map[string]*model.Approval{},
		offers:    map[string][]*offered{},
		live:      map[string]*liveGrant{}, tok: map[string]string{}}
	if k.now == nil {
		k.now = time.Now
	}
	if k.client == nil {
		k.client = &http.Client{Timeout: 20 * time.Second}
	}
	if k.log == nil {
		k.log = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	if k.identify == nil {
		k.identify = IdentifyFromProcs
	}
	if k.procStartID == nil {
		k.procStartID = sysinfo.ProcStartID
	}
	if k.proxyAddr == "" {
		k.proxyAddr = "127.0.0.1:0"
	}
	k.load()
	return k
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// ---- the record on disk ----

type stateDoc struct {
	Accounts map[string]*model.VaultAccount `json:"accounts"`
	Grants   []*model.VaultGrant            `json:"grants"`
}

func (k *Keeper) load() {
	if k.dir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(k.dir, StateFile))
	if err != nil {
		return
	}
	var st stateDoc
	if err := json.Unmarshal(b, &st); err != nil {
		k.log.Warn("vault: the record is unreadable; starting empty", "err", err)
		return
	}
	if st.Accounts != nil {
		k.accounts = st.Accounts
	}
	// Team accounts are never kept: one in the record was put there by hand.
	for name := range k.accounts {
		if vault.IsTeamName(name) {
			delete(k.accounts, name)
		}
	}
	k.grants = st.Grants
	now := k.now()
	n := 0
	for _, g := range k.grants {
		if g.Ended == nil {
			t := now
			g.Ended, g.EndReason = &t, "the resource lane restarted (grants live in its memory only)"
			// Its credential went with the previous lane's memory, so it cannot be revoked: a
			// provider that could have revoked it lets it run to its own end.
			if g.Kind == model.VaultGitHub {
				g.Revocation = model.RevocationUnavailable
			}
			n++
		}
	}
	if n > 0 {
		k.dirty = true
		k.log.Info("vault: ended grants of the previous lane", "n", n)
	}
	k.saveLocked()
}

// saveLocked writes the record if it changed. Must hold mu (or be the only user).
func (k *Keeper) saveLocked() {
	if !k.dirty {
		return
	}
	if excess := len(k.grants) - keepGrants; excess > 0 {
		// Active grants must remain reachable for expiry, revocation, and shutdown.
		k.grants = slices.DeleteFunc(k.grants, func(g *model.VaultGrant) bool {
			if excess > 0 && g.Ended != nil {
				excess--
				return true
			}
			return false
		})
	}
	if k.dir == "" {
		return
	}
	b, err := json.Marshal(stateDoc{Accounts: k.accounts, Grants: k.grants})
	if err != nil {
		return
	}
	if err := writeFileAtomic(filepath.Join(k.dir, StateFile), b); err != nil {
		k.log.Warn("vault: could not write the record", "err", err)
		return
	}
	k.dirty = false
}

func writeFileAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".vault-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---- identity ----

// IdentifyFromProcs says who a caller is from the process table: an agent (the nearest agent
// process above it), the developer (a GUI app above it, and no agent), the OpenBox app itself
// (its bundled CLI run by the app, signed by the same team), or detached. What the request
// claims names a session only below an agent the table proves.
func IdentifyFromProcs(ctx context.Context, path string, peer int, r api.Req) api.Caller {
	c := api.Caller{PID: peer, Agent: "detached", Session: "detached"}
	if peer <= 0 {
		return c
	}
	if e2eAppPaths[path] && e2eSameBinary(peer) {
		return api.Caller{PID: peer, Agent: "you", Session: "you", Human: true, ViaApp: true, App: "e2e"}
	}
	procs := sysinfo.Procs.Lookup(peer)
	if procs == nil {
		return c
	}
	if gui := sysinfo.CallerGUI(procs, peer); gui.ViaApp {
		// The app is the developer; a connection accepted just after the lane was frozen is not
		// trusted to be it (its PID may have been reused while the lane could not look).
		if sysinfo.PeerSuspect(ctx) {
			return c
		}
		return api.Caller{PID: peer, Agent: "you", Session: "you", Human: true, ViaApp: true, App: gui.App}
	}
	if agentPID, agent := sysinfo.AgentAncestor(procs, peer); agentPID > 0 {
		c.AgentPID, c.Agent = agentPID, agent
		c.Session = fmt.Sprintf("%s:%d", agent, agentPID)
		if s := strings.TrimSpace(r.Session); s != "" && len(s) <= 128 {
			c.Session += ":" + s
		}
		return c
	}
	if gui := sysinfo.CallerGUI(procs, peer); gui.Found {
		return api.Caller{PID: peer, Agent: "you", Session: "you", Human: true, App: gui.App}
	}
	return c
}

// ---- requests ----

// errApproval: the request waits for the developer; the lane answers 202 with its ID.
type errApproval struct{ a *model.Approval }

func (e *errApproval) Error() string {
	return e.a.What + ". Approve it in the OpenBox app (Vault) with Touch ID."
}
func (e *errApproval) PendingApprovalID() string { return e.a.ID }

// Prefix is the paths the vault serves in the lane.
const Prefix = "/vault/"

// HandleCtx serves the vault's paths. It implements the lane's Handler.
func (k *Keeper) HandleCtx(ctx context.Context, path string, peer int, r api.Req) (any, error) {
	c := k.identify(ctx, path, peer, r)
	if path == "/vault/answer" {
		return k.answer(ctx, c, &r)
	}
	if path == "/vault/offer" {
		k.mu.Lock()
		defer k.mu.Unlock()
		return k.offer(c, r)
	}
	k.mu.Lock()
	defer func() {
		k.saveLocked()
		k.mu.Unlock()
	}()
	switch path {
	case "/vault/list":
		return k.list(c), nil
	case "/vault/status":
		return k.status(c)
	case "/vault/request":
		return k.request(c, r)
	case "/vault/approval":
		return k.approvalStatus(c, r)
	case "/vault/revoke":
		return k.revoke(c, r)
	case "/vault/accounts":
		return k.setAccounts(c, r)
	case "/vault/session_end":
		return k.sessionEnd(c, r)
	}
	return nil, fmt.Errorf("%s is not a vault endpoint", path)
}

func (k *Keeper) accountList() []*model.VaultAccount {
	out := make([]*model.VaultAccount, 0, len(k.accounts))
	for _, a := range k.accounts {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// allAccounts is the developer's accounts, then the Team Vault's. Must hold mu.
func (k *Keeper) allAccounts() []*model.VaultAccount {
	return append(k.accountList(), k.teamList()...)
}

func (k *Keeper) grant(id string) *model.VaultGrant {
	for _, g := range k.grants {
		if g.ID == id {
			return g
		}
	}
	return nil
}

func (k *Keeper) names() string {
	var names []string
	for _, a := range k.allAccounts() {
		names = append(names, a.Name+" ("+a.Kind+")")
	}
	if len(names) == 0 {
		return "the vault has no accounts yet: the developer adds them in the OpenBox app, under Vault"
	}
	return "accounts: " + strings.Join(names, ", ")
}

// list: the accounts, and the grants of the session asking (every grant, for the developer).
func (k *Keeper) list(c api.Caller) *api.VaultListResp {
	out := &api.VaultListResp{Accounts: k.allAccounts(), Grants: []*model.VaultGrant{}}
	for _, g := range k.grants {
		if c.Human || g.Session == c.Session {
			gc := *g
			out.Grants = append(out.Grants, &gc)
		}
	}
	return out
}

// StatusResp is what the desktop's Vault page shows: the accounts, every grant, and the
// requests waiting for an answer. Nothing in it is secret.
type StatusResp struct {
	Accounts  []*model.VaultAccount `json:"accounts"`
	Grants    []*model.VaultGrant   `json:"grants"`
	Approvals []*model.Approval     `json:"approvals"`
	ProxyBase string                `json:"proxy_base,omitempty"`
	// ViaApp says whether the caller is the OpenBox app: only it may answer or change accounts,
	// so the CLI refuses before showing a Touch ID prompt that could not count.
	ViaApp bool `json:"via_app"`
	// Offers says this lane takes a secret only sealed to a key it offers (/vault/offer). A
	// lane from before that leaves it out, and the app sends it no secret.
	Offers bool `json:"offers,omitempty"`
	// Team says how the organization's Team Vault stands: "" when this lane has none,
	// "connected", "needs_plan" when the organization's plan does not include it, or
	// "unreachable: why" when it could not be listed.
	Team string `json:"team,omitempty"`
}

// status is the developer's view; an agent is refused (it would see other sessions' purposes).
func (k *Keeper) status(c api.Caller) (*StatusResp, error) {
	if !c.Human {
		return nil, fmt.Errorf("the vault's status is the developer's; an agent may run `openbox vault list`")
	}
	now := k.now()
	out := &StatusResp{Accounts: k.allAccounts(), Grants: copyGrants(k.grants),
		Approvals: []*model.Approval{}, ProxyBase: k.proxyBase, ViaApp: c.ViaApp, Offers: true, Team: k.teamStatus()}
	for _, a := range k.approvals {
		if a.State == "pending" && !now.Before(a.Expires) {
			a.State = "expired"
		}
		out.Approvals = append(out.Approvals, copyApproval(a))
	}
	sort.Slice(out.Approvals, func(i, j int) bool { return out.Approvals[i].Created.Before(out.Approvals[j].Created) })
	return out, nil
}

// request hands out a grant this agent process already has, or asks the developer for one.
func (k *Keeper) request(c api.Caller, r api.Req) (any, error) {
	if c.Session == "" || c.Session == "detached" {
		return nil, fmt.Errorf("a detached process cannot ask the vault: ask from the agent's own shell")
	}
	acct := k.lookup(r.Account)
	if acct == nil {
		return nil, fmt.Errorf("no vault account %q; %s", r.Account, k.names())
	}
	if _, err := vault.APIEndpoint(*acct); err != nil {
		return nil, err
	}
	ask := model.VaultAsk{Scope: r.Scope, Repos: r.Repos, Minutes: r.TTLMinutes, Purpose: strings.TrimSpace(r.Purpose),
		Reveal: r.Reveal, Session: c.Session, Agent: c.Agent, AgentPID: c.AgentPID, Repo: r.Repo, Cwd: r.Cwd, RequestedMinutes: r.TTLMinutes}
	if c.AgentPID > 0 {
		ask.AgentStart, _ = k.procStartID(c.AgentPID)
	}
	if err := vault.Normalize(acct, &ask); err != nil {
		return nil, err
	}
	now := k.now()
	// The developer is not one process: anything that passes for them (a terminal an agent
	// drives) would share their grants, so theirs are asked for every time. An agent's grant
	// goes again only to the agent process it was given to (VaultAsk.AgentPID and AgentStart).
	for i := len(k.grants) - 1; i >= 0 && !c.Human && c.AgentPID > 0; i-- {
		g := k.grants[i]
		live := k.live[g.ID]
		if live == nil || !g.Live(now) || g.AgentPID != c.AgentPID || g.AgentStart != ask.AgentStart || !vault.Covers(g, &ask) {
			continue
		}
		t := now
		g.Uses++
		g.LastUsed = &t
		k.dirty = true
		gc := *g
		return &api.VaultResp{Grant: &gc, Env: live.cred.Env, Unset: live.cred.Unset}, nil
	}
	// Waiting requests and denials count against the agent process as well as the session: a
	// fresh session name per request would get round both.
	open := 0
	for _, a := range k.approvals {
		if a.Vault == nil || (a.Vault.Session != ask.Session && (c.AgentPID == 0 || a.Vault.AgentPID != c.AgentPID)) {
			continue
		}
		waiting := (a.State == "pending" && now.Before(a.Expires)) || a.State == "minting" || a.State == stateAwaiting
		if waiting {
			open++
		}
		if a.Vault.Account != ask.Account {
			continue
		}
		same := a.Vault.Scope == ask.Scope && slices.Equal(a.Vault.Repos, ask.Repos) && a.Vault.Reveal == ask.Reveal
		switch {
		case waiting && same:
			return nil, &errApproval{a: a}
		case a.State == "denied" && now.Sub(a.Created) < deniedQuiet+approvalTTL:
			return nil, fmt.Errorf("access to %s was denied a moment ago; ask the developer in the chat before asking again", ask.Account)
		}
	}
	if open >= maxPending {
		return nil, fmt.Errorf("this session already has %d vault requests waiting for the developer; wait for their answer", open)
	}
	who := agentTitle(c.Agent) + " session " + short(c.Session)
	if ask.Repo != "" {
		who += " in " + ask.Repo
	}
	a := &model.Approval{ID: newID(), What: who + " wants " + vault.Describe(&ask) + ". Why: " + trunc(ask.Purpose, 200),
		Created: now, Expires: now.Add(approvalTTL), Path: "/vault/request", From: c.App, State: "pending", Vault: &ask}
	k.approvals[a.ID] = a
	k.pruneApprovals(now)
	k.log.Info("vault: request waiting for the developer", "approval", a.ID, "what", vault.Describe(&ask), "session", ask.Session)
	return nil, &errApproval{a: a}
}

// pruneApprovals forgets answered requests once nothing can depend on them. Must hold mu.
func (k *Keeper) pruneApprovals(now time.Time) {
	for id, a := range k.approvals {
		keep := approvalTTL + deniedQuiet + time.Hour
		if a.State == stateAwaiting {
			keep = 25 * time.Hour // an organization approver has a day to decide
		}
		if now.Sub(a.Created) > keep {
			delete(k.approvals, id)
		}
	}
	k.pruneOffers(now)
}

// pruneOffers drops the keys offered for requests that are no longer waiting. Must hold mu.
func (k *Keeper) pruneOffers(now time.Time) {
	for id := range k.offers {
		if a := k.approvals[id]; a == nil || a.State != "pending" || !now.Before(a.Expires) {
			delete(k.offers, id)
		}
	}
}

// approvalStatus: how a request the caller made stands (the agent polls it while it waits).
func (k *Keeper) approvalStatus(c api.Caller, r api.Req) (*api.ApprovalResp, error) {
	a := k.approvals[r.ApprovalID]
	if a == nil || a.Vault == nil || (!c.Human && a.Vault.Session != c.Session && (c.AgentPID == 0 || a.Vault.AgentPID != c.AgentPID)) {
		return nil, fmt.Errorf("no vault request %s", r.ApprovalID)
	}
	if a.State == "pending" && !k.now().Before(a.Expires) {
		a.State = "expired"
	}
	return &api.ApprovalResp{Approval: copyApproval(a), Error: a.Error}, nil
}

// answer is the app answering a request. Approving carries the account's secret, read from the
// Keychain by the signed helper after Touch ID; it is used to mint the credential outside the
// lock (a network call) and kept only in memory. Only the OpenBox app may answer.
func (k *Keeper) answer(ctx context.Context, c api.Caller, r *api.Req) (any, error) {
	// On every path, a refused or failed answer included. Read when this runs, not now:
	// answerCheck puts the opened secret in r.
	defer func() { clear(r.Material) }()
	defer func() { k.mu.Lock(); k.pruneOffers(k.now()); k.mu.Unlock() }()
	k.mu.Lock()
	a, acct, ask, done, err := k.answerCheck(c, r)
	if err != nil || done != nil {
		k.saveLocked()
		k.mu.Unlock()
		return done, err
	}
	a.State = "minting"
	k.mu.Unlock()
	if acct.Team != nil {
		return k.answerTeam(ctx, a, acct, ask)
	}

	var base string
	if acct.Kind == model.VaultAPIKey {
		base, err = k.ensureProxy()
	}
	var cred *vault.Credential
	if err == nil {
		mctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		cred, err = vault.Mint(mctx, acct, vault.Material(r.Material), ask, vault.Opts{Client: k.client, ProxyBase: base, Now: k.now()})
		cancel()
	}
	clear(r.Material)

	k.mu.Lock()
	defer func() {
		k.saveLocked()
		k.mu.Unlock()
	}()
	return k.finish(a, acct, ask, cred, err)
}

// finish records what minting made of an approved request: the grant, or why there is none.
// Must hold mu.
func (k *Keeper) finish(a *model.Approval, acct model.VaultAccount, ask model.VaultAsk, cred *vault.Credential, err error) (any, error) {
	now := k.now()
	// While the credential was being made the account may have changed or the request ended:
	// then what was made is thrown away.
	if err == nil {
		changed := acct.Team != nil && k.teamAccountChanged(acct)
		if acct.Team == nil {
			cur := k.accounts[acct.Name]
			changed = cur == nil || !reflect.DeepEqual(*cur, acct)
		}
		if changed || a.State != "minting" {
			k.revokeLater([]*revocation{{acct: acct, cred: cred, grant: "(discarded)"}})
			err = fmt.Errorf("the account %s was changed while access was being made; ask again", acct.Name)
			if a.Error == errSessionEnded {
				err = errors.New(a.Error)
			}
		}
	}
	if err != nil {
		a.State, a.Error = "failed", err.Error()
		k.log.Warn("vault: could not give access", "account", ask.Account, "session", ask.Session, "err", err)
		return nil, fmt.Errorf("approved, but %w", err)
	}
	expires := now.Add(time.Duration(ask.Minutes) * time.Minute)
	if !cred.Expires.IsZero() && cred.Expires.Before(expires) {
		expires = cred.Expires
	}
	g := &model.VaultGrant{ID: "g" + newID(), VaultAsk: ask, Created: now, Expires: expires, Note: cred.Note}
	if !cred.Expires.IsZero() {
		at := cred.Expires.UTC()
		g.CredentialExpires = &at
	}
	k.grants = append(k.grants, g)
	k.live[g.ID] = &liveGrant{cred: cred, acct: acct, ended: make(chan struct{})}
	if cred.ProxyToken != "" {
		k.tok[cred.ProxyToken] = g.ID
	}
	a.State = "approved"
	k.dirty = true
	k.log.Info("vault: granted", "grant", g.ID, "agent", ask.Agent, "session", ask.Session,
		"until", expires.Format(time.RFC3339), "what", vault.Describe(&ask))
	// The agent may have exited while the credential was being made.
	if g.AgentPID > 0 {
		if start, ok := k.procStartID(g.AgentPID); !ok || start != g.AgentStart {
			k.revokeLater([]*revocation{k.end(g, "its session had ended", now)})
		}
	}
	gc := *g
	return &api.ApprovalResp{Approval: copyApproval(a), Result: &gc}, nil
}

func copyGrants(gs []*model.VaultGrant) []*model.VaultGrant {
	out := make([]*model.VaultGrant, len(gs))
	for i, g := range gs {
		gc := *g
		out[i] = &gc
	}
	return out
}

func copyApproval(a *model.Approval) *model.Approval {
	c := *a
	if a.Vault != nil {
		v := *a.Vault
		c.Vault = &v
	}
	return &c
}

// answerCheck finds the request being answered. done is the response when there is nothing to
// mint (denied, already answered). Must hold mu.
func (k *Keeper) answerCheck(c api.Caller, r *api.Req) (a *model.Approval, acct model.VaultAccount, ask model.VaultAsk, done any, err error) {
	// ViaApp is a caller class (see sysinfo.AppCaller), not an identity: the secret itself is
	// protected by the sealed box (unseal), not by this check.
	if !c.ViaApp {
		return nil, acct, ask, nil, fmt.Errorf("vault requests are answered only in the OpenBox app, with Touch ID")
	}
	a = k.approvals[r.ApprovalID]
	if a == nil || a.Vault == nil {
		return nil, acct, ask, nil, fmt.Errorf("no vault request %s", r.ApprovalID)
	}
	if a.State != "pending" {
		return a, acct, ask, &api.ApprovalResp{Approval: copyApproval(a)}, nil
	}
	if !k.now().Before(a.Expires) {
		a.State = "expired"
		return a, acct, ask, &api.ApprovalResp{Approval: copyApproval(a)}, nil
	}
	if r.Approve == nil || !*r.Approve {
		a.State = "denied"
		k.log.Info("vault: denied", "approval", a.ID, "what", a.What)
		return a, acct, ask, &api.ApprovalResp{Approval: copyApproval(a)}, nil
	}
	p := k.lookup(a.Vault.Account)
	if p == nil || p.Kind != a.Vault.Kind {
		a.State, a.Error = "failed", "the account was removed or changed"
		return a, acct, ask, nil, errors.New(a.Error)
	}
	if p.Team == nil {
		if err := k.unseal(a.ID, r); err != nil {
			return a, acct, ask, nil, err
		}
	}
	if p.Team == nil && len(r.Material) == 0 {
		return a, acct, ask, nil, fmt.Errorf("no secret came with the approval of %s", a.Vault.Account)
	}
	// What the developer approved is what the app showed them. Something in the lane's place
	// could have shown a smaller request than this one: the app sends back what it showed, and
	// it must be this request, field for field.
	if r.VaultShown == nil || !sameShown(r.VaultShown, a.Vault) {
		a.State, a.Error = "failed", "the request you approved is not the one the vault holds (what was shown may have been altered); nothing was given. Ask the agent to ask again"
		k.log.Warn("vault: an approval was for a request other than the one held; refused", "approval", a.ID)
		return a, acct, ask, nil, errors.New(a.Error)
	}
	// The app sends the account as saved in the Keychain, beside the secret. The lane's copy is
	// in vault.json, which anything running as the developer can edit: to send the key to
	// another address, or widen what may be asked. The secret is used only with the settings
	// saved with it.
	// A team account has no secret here: its settings come from the platform, and the grant
	// is minted there.
	if p.Team == nil && (len(r.VaultAccounts) != 1 || !sameAccount(&r.VaultAccounts[0], p)) {
		a.State, a.Error = "failed", "the settings of "+p.Name+" in the resource lane are not the ones saved with its secret (vault.json may have been edited); nothing was given. Save the account again in the OpenBox app"
		k.log.Warn("vault: the lane's account settings differ from the saved ones; refused", "account", p.Name, "approval", a.ID)
		return a, acct, ask, nil, errors.New(a.Error)
	}
	// The account may have been narrowed since the agent asked: the ask must still fit it.
	ask = *a.Vault
	again := ask
	if err := vault.Normalize(p, &again); err != nil || again.Scope != ask.Scope || !slices.Equal(again.Repos, ask.Repos) || again.Minutes != ask.Minutes {
		a.State, a.Error = "failed", "the account's limits changed since it was asked; ask again"
		return a, acct, ask, nil, errors.New(a.Error)
	}
	if r.TTLMinutes > 0 && r.TTLMinutes < ask.Minutes { // the developer may give less time than asked
		ask.Minutes = r.TTLMinutes
		if ask.Kind == model.VaultAWS {
			ask.Minutes = max(ask.Minutes, 15)
		}
	}
	return a, *p, ask, nil, nil
}

// end ends a grant and forgets its credential. It returns what to revoke at the provider (nil
// when nothing), to run outside the lock. Must hold mu.
func (k *Keeper) end(g *model.VaultGrant, why string, now time.Time) *revocation {
	if g == nil || g.Ended != nil {
		return nil
	}
	t := now
	g.Ended, g.EndReason = &t, why
	k.dirty = true
	live := k.live[g.ID]
	delete(k.live, g.ID)
	if live == nil {
		return nil
	}
	close(live.ended)
	if live.cred.ProxyToken != "" {
		delete(k.tok, live.cred.ProxyToken)
	}
	k.log.Info("vault: grant ended", "grant", g.ID, "account", g.Account, "session", g.Session, "why", why)
	if live.cred.Token == "" {
		return nil
	}
	if live.acct.Kind == model.VaultGitHub {
		g.Revocation = model.RevocationRequested
	}
	return &revocation{acct: live.acct, cred: live.cred, grant: g.ID}
}

// revokeLater revokes at the providers, outside the lock. Callers may hold mu.
func (k *Keeper) revokeLater(rs []*revocation) {
	rs = slices.DeleteFunc(rs, func(r *revocation) bool { return r == nil })
	if len(rs) == 0 {
		return
	}
	k.wg.Add(1)
	go func() {
		defer k.wg.Done()
		for _, r := range rs {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := vault.Revoke(ctx, r.acct, r.cred, vault.Opts{Client: k.client})
			cancel()
			if err != nil {
				k.log.Warn("vault: could not revoke at the provider; it stops working by itself",
					"grant", r.grant, "kind", r.acct.Kind, "at", r.cred.Expires.Format(time.RFC3339), "err", err)
			} else {
				k.log.Info("vault: revoked at the provider", "grant", r.grant, "kind", r.acct.Kind)
			}
			k.revoked(r, err)
		}
	}()
}

// revoked records how revoking r's grant at its provider went, on the grant the record keeps.
func (k *Keeper) revoked(r *revocation, err error) {
	if r.acct.Kind != model.VaultGitHub {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	g := k.grant(r.grant)
	if g == nil || g.Revocation != model.RevocationRequested {
		return
	}
	g.Revocation = model.RevocationConfirmed
	if err != nil {
		g.Revocation = model.RevocationFailed
	}
	k.dirty = true
	k.saveLocked()
}

// Tick ends what expired and what belonged to an agent process that has exited. The lane calls
// it every second.
func (k *Keeper) Tick() {
	k.mu.Lock()
	defer func() {
		k.saveLocked()
		k.mu.Unlock()
	}()
	now := k.now()
	var rs []*revocation
	checkAgents := now.Sub(k.lastCheck) >= sessionCheckEvery
	if checkAgents {
		k.lastCheck = now
	}
	for _, g := range k.grants {
		if g.Ended != nil {
			continue
		}
		switch {
		case !now.Before(g.Expires):
			rs = append(rs, k.end(g, "expired", now))
		case checkAgents && g.AgentPID > 0:
			if start, ok := k.procStartID(g.AgentPID); !ok || start != g.AgentStart {
				rs = append(rs, k.end(g, "its session ended (the agent process exited)", now))
			}
		}
	}
	k.revokeLater(rs)
}

// Run calls Tick every second until ctx ends, then closes the vault.
func (k *Keeper) Run(ctx context.Context) {
	go k.runTeam(ctx)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			k.Close()
			return
		case <-t.C:
			k.Tick()
		}
	}
}

// sessionEnd ends the access of a session that has ended (its SessionEnd hook), and the requests
// that still wait for it: an approval given after the end would serve the next chat. An agent may
// end only its own, the developer any. `openbox vault run` cannot say which chat it runs in, so
// an agent's end covers its whole process. One that holds several chats asks again in the others.
func (k *Keeper) sessionEnd(c api.Caller, r api.Req) (*api.CountResp, error) {
	session := c.Session
	if c.Human && r.Session != "" {
		session = r.Session
	}
	if session == "" || session == "detached" {
		return nil, fmt.Errorf("no session to end")
	}
	ended := func(a *model.VaultAsk) bool {
		return a.Session == session || !c.Human && c.AgentPID > 0 && a.AgentPID == c.AgentPID
	}
	for _, a := range k.approvals {
		if a.Vault != nil && ended(a.Vault) && (a.State == "pending" || a.State == "minting" || a.State == stateAwaiting) {
			a.State, a.Error = "failed", errSessionEnded
		}
	}
	now := k.now()
	var rs []*revocation
	n := 0
	for _, g := range k.grants {
		if g.Ended == nil && ended(&g.VaultAsk) {
			rs = append(rs, k.end(g, "its session ended", now))
			n++
		}
	}
	k.revokeLater(rs)
	return &api.CountResp{N: n}, nil
}

const errSessionEnded = "the session that asked has ended; ask again"

// Close ends every grant and revokes what can be, waiting a few seconds at most: the lane is
// stopping, and its memory (where the credentials are) goes with it.
func (k *Keeper) Close() {
	k.mu.Lock()
	var rs []*revocation
	for _, g := range k.grants {
		if g.Ended == nil {
			rs = append(rs, k.end(g, "the resource lane stopped", k.now()))
		}
	}
	k.revokeLater(rs)
	k.saveLocked()
	srv := k.proxySrv
	k.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
	done := make(chan struct{})
	go func() { k.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

// Wait waits for revocations in flight (tests).
func (k *Keeper) Wait() { k.wg.Wait() }

// revoke: an agent may revoke its own grants, the developer any.
func (k *Keeper) revoke(c api.Caller, r api.Req) (*api.CountResp, error) {
	if r.GrantID == "" && !r.All {
		return nil, fmt.Errorf("name a grant to revoke, or --all")
	}
	now := k.now()
	var rs []*revocation
	n := 0
	for _, g := range k.grants {
		if g.Ended != nil || (!r.All && g.ID != r.GrantID) {
			continue
		}
		if !c.Human && g.Session != c.Session {
			if !r.All {
				return nil, fmt.Errorf("grant %s belongs to another session", g.ID)
			}
			continue
		}
		who := "its session"
		if c.Human {
			who = "you"
		}
		rs = append(rs, k.end(g, "revoked by "+who, now))
		n++
	}
	if n == 0 && !r.All {
		return nil, fmt.Errorf("no live grant %s", r.GrantID)
	}
	k.revokeLater(rs)
	return &api.CountResp{N: n}, nil
}

// setAccounts replaces the account list. Only the OpenBox app may: it saved the secrets, and an
// agent must not be able to point an account's API address somewhere else. Grants and waiting
// requests of an account that changed end.
func (k *Keeper) setAccounts(c api.Caller, r api.Req) (*api.VaultListResp, error) {
	if !c.ViaApp {
		return nil, fmt.Errorf("vault accounts are changed only in the OpenBox app")
	}
	next := map[string]*model.VaultAccount{}
	for i := range r.VaultAccounts {
		a := r.VaultAccounts[i]
		if err := vault.CheckAccount(&a); err != nil {
			return nil, err
		}
		if next[a.Name] != nil {
			return nil, fmt.Errorf("two accounts are named %s", a.Name)
		}
		next[a.Name] = &a
	}
	now := k.now()
	var rs []*revocation
	var changed []string
	for name, old := range k.accounts {
		if nw := next[name]; nw == nil || !reflect.DeepEqual(old, nw) {
			changed = append(changed, name)
			for _, a := range k.approvals {
				if a.Vault != nil && a.Vault.Account == name && (a.State == "pending" || a.State == "minting") {
					a.State, a.Error = "failed", "the account was changed or removed; ask again"
				}
			}
			for _, g := range k.grants {
				if g.Account == name && g.Ended == nil {
					rs = append(rs, k.end(g, "the account was changed or removed", now))
				}
			}
		}
	}
	for name := range next {
		if k.accounts[name] == nil {
			changed = append(changed, name)
		}
	}
	k.accounts = next
	k.dirty = true
	k.revokeLater(rs)
	if len(changed) > 0 {
		sort.Strings(changed)
		k.log.Info("vault: accounts changed", "accounts", strings.Join(changed, ","))
	}
	return &api.VaultListResp{Accounts: k.accountList(), Grants: copyGrants(k.grants)}, nil
}

// ---- the API-key proxy ----

// ensureProxy starts the API-key proxy on a loopback port, once.
func (k *Keeper) ensureProxy() (string, error) {
	k.proxyOnce.Do(func() {
		ln, err := net.Listen("tcp", k.proxyAddr)
		if err != nil {
			k.proxyErr = fmt.Errorf("could not start the vault proxy: %w", err)
			return
		}
		srv := &http.Server{Handler: vault.NewProxy(k.proxyLookup), ReadHeaderTimeout: 10 * time.Second}
		k.mu.Lock()
		k.proxyBase = "http://" + ln.Addr().String()
		k.proxySrv = srv
		k.mu.Unlock()
		k.log.Info("vault: proxy listening", "addr", ln.Addr().String())
		go func() { _ = srv.Serve(ln) }()
	})
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.proxyBase, k.proxyErr
}

func (k *Keeper) proxyLookup(tok string) (vault.Route, string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	id := k.tok[tok]
	g, live := k.grant(id), k.live[id]
	if g == nil || live == nil {
		return vault.Route{}, "this token was not issued by this OpenBox, or its grant ended; ask again with openbox vault run", false
	}
	now := k.now()
	if !g.Live(now) {
		return vault.Route{}, "the grant for " + g.Account + " ended; ask again with openbox vault run", false
	}
	u, err := vault.APIEndpoint(live.acct)
	if err != nil {
		return vault.Route{}, "the account's API address is not valid", false
	}
	header, prefix := live.acct.Header, live.acct.Prefix
	if header == "" {
		header = "Authorization"
	}
	if prefix == "" && !live.acct.RawKey && strings.EqualFold(header, "Authorization") {
		prefix = "Bearer "
	}
	t := now
	g.Uses++
	g.LastUsed = &t
	k.dirty = true
	return vault.Route{Transport: k.client.Transport, Upstream: u, Header: header, Prefix: prefix, Key: live.cred.ProxyKey, ReadOnly: g.Scope == "read", Ended: live.ended}, "", true
}

// ---- helpers ----

// sameAccount compares two accounts as they would be saved: an empty list and none are the same.
func sameAccount(a, b *model.VaultAccount) bool {
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ja, jb)
}

// sameShown compares the request the app showed with the one held, on every field the approval
// shows.
func sameShown(shown, held *model.VaultAsk) bool {
	return shown.Account == held.Account && shown.Kind == held.Kind && shown.Scope == held.Scope &&
		slices.Equal(shown.Repos, held.Repos) && shown.Minutes == held.Minutes && shown.Purpose == held.Purpose &&
		shown.Reveal == held.Reveal && shown.Session == held.Session && shown.Agent == held.Agent && shown.Repo == held.Repo
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func short(s string) string {
	if len(s) > 24 {
		return s[:24]
	}
	return s
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// agentTitle starts a request's description: "Your session", or an agent's name.
func agentTitle(agent string) string {
	switch agent {
	case "you":
		return "Your"
	case "":
		return "An agent"
	}
	return model.AgentName(agent)
}

// maxOffers is how many keys a request may have on offer at once. A new offer does not cancel
// the ones before it, so a caller asking for a key cannot make the app's answer fail; past the
// cap the oldest goes.
const maxOffers = 4

// offered is a key the lane offered for one waiting request.
type offered struct {
	session *approvalsig.Session
	expires time.Time
}

// offer makes a fresh key for a waiting vault request and signs it, with the request as the
// lane holds it, over the app's challenge: the app seals the secret to it, so nothing that
// stands on the socket in the lane's place can read the secret. Must hold mu.
func (k *Keeper) offer(c api.Caller, r api.Req) (*api.OfferResp, error) {
	if !c.ViaApp {
		return nil, fmt.Errorf("vault requests are answered only in the OpenBox app, with Touch ID")
	}
	a := k.approvals[r.ApprovalID]
	if a == nil || a.Vault == nil || a.State != "pending" || !k.now().Before(a.Expires) {
		return nil, fmt.Errorf("no waiting vault request %s", r.ApprovalID)
	}
	raw, err := hex.DecodeString(r.Challenge)
	var ch approvalsig.Challenge
	if err != nil || len(raw) != len(ch) {
		return nil, errors.New("an offer needs a fresh challenge")
	}
	copy(ch[:], raw)
	held, err := json.Marshal(a.Vault)
	if err != nil {
		return nil, err
	}
	o, s, err := approvalsig.OfferProcessSession(ch, a.ID, held)
	if err != nil {
		return nil, fmt.Errorf("the resource lane cannot reach the approval key (%w); run openbox init again", err)
	}
	list := append(k.offers[a.ID], &offered{session: s, expires: a.Expires})
	if len(list) > maxOffers {
		list = list[len(list)-maxOffers:]
	}
	k.offers[a.ID] = list
	return &api.OfferResp{Key: o.Key, Sig: o.Sig, Held: held}, nil
}

// unseal opens r's sealed secret with a key offered for approval id and puts it in r. A secret
// in plaintext is refused: only a box sealed to the lane's key reaches it alone. A box that
// does not open leaves the offers in place; one that opens ends them all. Must hold mu.
func (k *Keeper) unseal(id string, r *api.Req) error {
	if len(r.Material) > 0 || len(r.VaultAccounts) > 0 {
		clear(r.Material)
		return errors.New("a secret is taken only sealed to the resource lane's key; update OpenBox")
	}
	if len(r.Sealed) == 0 {
		return nil
	}
	var plain []byte
	offered := false
	for _, o := range k.offers[id] {
		if !k.now().Before(o.expires) {
			continue
		}
		offered = true
		if p, err := o.session.Open(id, r.Sealed); err == nil {
			plain = p
			break
		}
	}
	if !offered {
		return fmt.Errorf("no key was offered for %s; answer it again in the OpenBox app", id)
	}
	if plain == nil {
		return errors.New("the answer was not sealed for this request; nothing was given")
	}
	delete(k.offers, id)
	var sa api.SealedAnswer
	err := json.Unmarshal(plain, &sa)
	clear(plain)
	if err != nil {
		return errors.New("the sealed answer is not one the OpenBox app makes")
	}
	r.Material, r.VaultAccounts = sa.Material, sa.VaultAccounts
	return nil
}
