//go:build darwin || linux

package vaultlane

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vault"
)

// The Team Vault: accounts the organization
// keeps on the platform, lent per grant. The lane reaches the platform only through a
// TeamSource its caller supplies, so this package still talks to no OpenBox server: the
// source holds the developer's login and signs with the machine's approval key.

const (
	// teamRefresh is how often the team accounts are listed again.
	teamRefresh = time.Minute
	// teamPoll is how often a grant waiting for an approver is asked about.
	teamPoll = 10 * time.Second
	// stateAwaiting is an approval the developer gave whose team grant awaits an approver.
	stateAwaiting = "awaiting_approver"
)

// lookup is the account an ask names: the developer's own, or the Team Vault's. Must hold mu.
func (k *Keeper) lookup(name string) *model.VaultAccount {
	if vault.IsTeamName(name) {
		return k.teamAccts[name]
	}
	return k.accounts[name]
}

// teamList is the team accounts, sorted. Must hold mu.
func (k *Keeper) teamList() []*model.VaultAccount {
	out := make([]*model.VaultAccount, 0, len(k.teamAccts))
	for _, a := range k.teamAccts {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// runTeam keeps the team accounts current and collects grants that were waiting for an
// approver, until ctx ends. The network calls run outside the lock.
func (k *Keeper) runTeam(ctx context.Context) {
	if k.team == nil {
		return
	}
	k.refreshTeam(ctx)
	accounts := time.NewTicker(teamRefresh)
	poll := time.NewTicker(teamPoll)
	defer accounts.Stop()
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-accounts.C:
			k.refreshTeam(ctx)
		case <-poll.C:
			k.collectTeam(ctx)
		}
	}
}

// refreshTeam lists the team accounts. A listing that fails keeps what was known: the
// platform being unreachable for a minute does not end anyone's grant.
func (k *Keeper) refreshTeam(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	list, err := k.team.Accounts(cctx)
	cancel()
	k.mu.Lock()
	defer func() {
		k.saveLocked()
		k.mu.Unlock()
	}()
	switch {
	case errors.Is(err, ErrTeamPlan):
		// The plan does not include the Team Vault: as if every account were removed,
		// so grants end and waiting requests fail, until the plan changes.
		if !k.teamPlan {
			k.log.Info("vault: team: the organization's plan does not include the Team Vault")
		}
		k.teamPlan, k.teamErr, list = true, "", nil
	case err != nil:
		if k.teamErr != err.Error() {
			k.log.Warn("vault: team: could not list the Team Vault's accounts", "err", err)
		}
		k.teamErr = err.Error()
		return
	default:
		k.teamPlan, k.teamErr = false, ""
	}
	next := map[string]*model.VaultAccount{}
	for i := range list {
		a := list[i]
		if err := vault.CheckTeamAccount(&a); err != nil {
			k.log.Warn("vault: team: account skipped", "err", err)
			continue
		}
		next[a.Name] = &a
	}
	now := k.now()
	var rs []*revocation
	for name, old := range k.teamAccts {
		if nw := next[name]; nw != nil && reflect.DeepEqual(old, nw) {
			continue
		}
		for _, a := range k.approvals {
			if a.Vault != nil && a.Vault.Account == name && (a.State == "pending" || a.State == "minting" || a.State == stateAwaiting) {
				a.State, a.Error = "failed", "the team account was changed or removed; ask again"
			}
		}
		for _, g := range k.grants {
			if g.Account == name && g.Ended == nil {
				rs = append(rs, k.end(g, "the team account was changed or removed", now))
			}
		}
	}
	k.teamAccts = next
	k.revokeLater(rs)
}

// collectTeam asks after every grant that was waiting for an approver.
func (k *Keeper) collectTeam(ctx context.Context) {
	type waiting struct {
		a     *model.Approval
		acct  model.VaultAccount
		ask   model.VaultAsk
		grant string
	}
	k.mu.Lock()
	var ws []waiting
	for _, a := range k.approvals {
		if a.State != stateAwaiting || a.Vault == nil {
			continue
		}
		acct := k.teamAccts[a.Vault.Account]
		if acct == nil {
			a.State, a.Error = "failed", "the team account was removed"
			continue
		}
		a.State = "minting"
		ws = append(ws, waiting{a: a, acct: *acct, ask: *a.Vault, grant: a.TeamGrant})
	}
	k.mu.Unlock()
	for _, w := range ws {
		cred, err := k.fetchTeam(ctx, w.acct, w.ask, w.grant)
		k.mu.Lock()
		if errors.Is(err, ErrTeamPending) {
			if w.a.State == "minting" {
				w.a.State = stateAwaiting
			}
			k.mu.Unlock()
			continue
		}
		_, _ = k.finish(w.a, w.acct, w.ask, cred, err)
		k.saveLocked()
		k.mu.Unlock()
	}
}

// fetchTeam collects a grant's credential and makes it usable here.
func (k *Keeper) fetchTeam(ctx context.Context, acct model.VaultAccount, ask model.VaultAsk, grantID string) (*vault.Credential, error) {
	var base string
	var err error
	if acct.Kind == model.VaultAPIKey {
		if base, err = k.ensureProxy(); err != nil {
			return nil, err
		}
	}
	fctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	m, expires, err := k.team.Fetch(fctx, acct, grantID)
	cancel()
	if err != nil {
		return nil, err
	}
	defer clear(m)
	return vault.MintTeam(acct, m, expires, vault.Opts{Client: k.client, ProxyBase: base, Now: k.now()})
}

// answerTeam is the app approving a request for a team account, after Touch ID: the platform
// is asked for the grant, signed by this machine, and the credential collected at once, or
// once an organization approver has decided.
func (k *Keeper) answerTeam(ctx context.Context, a *model.Approval, acct model.VaultAccount, ask model.VaultAsk) (any, error) {
	if k.team == nil {
		k.mu.Lock()
		defer k.mu.Unlock()
		a.State, a.Error = "failed", "the Team Vault is not reachable from this lane"
		return nil, errors.New(a.Error)
	}
	rctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	id, approved, err := k.team.Request(rctx, acct, ask)
	cancel()
	var cred *vault.Credential
	if err == nil && approved {
		cred, err = k.fetchTeam(ctx, acct, ask, id)
	}
	k.mu.Lock()
	defer func() {
		k.saveLocked()
		k.mu.Unlock()
	}()
	if err == nil && !approved || errors.Is(err, ErrTeamPending) {
		if a.State == "minting" {
			a.State, a.TeamGrant = stateAwaiting, id
			k.dirty = true
			k.log.Info("vault: team: grant waits for an organization approver", "approval", a.ID, "account", acct.Name)
		}
		return &api.ApprovalResp{Approval: copyApproval(a)}, nil
	}
	a.TeamGrant = id
	return k.finish(a, acct, ask, cred, err)
}

// teamAccountChanged reports whether acct is no longer the team account the lane lists, while
// its credential was being made. Must hold mu.
func (k *Keeper) teamAccountChanged(acct model.VaultAccount) bool {
	cur := k.teamAccts[acct.Name]
	return cur == nil || !reflect.DeepEqual(*cur, acct)
}

// teamStatus says how the Team Vault stands, for the Vault page: "" without one,
// "connected", "needs_plan" when the organization's plan lacks it, or "unreachable: why".
func (k *Keeper) teamStatus() string {
	switch {
	case k.team == nil:
		return ""
	case k.teamPlan:
		return "needs_plan"
	case k.teamErr != "":
		return fmt.Sprintf("unreachable: %s", k.teamErr)
	}
	return "connected"
}
