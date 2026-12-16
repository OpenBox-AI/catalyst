package vaultlane

import (
	"context"
	"errors"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vault"
)

// TeamSource is the Team Vault as the lane uses it.
type TeamSource interface {
	// Accounts lists the team accounts the developer may ask for, named with vault.TeamPrefix.
	Accounts(ctx context.Context) ([]model.VaultAccount, error)
	// Request asks the platform for a grant of acct for an approved ask, signed by this
	// machine. approved is false while an organization approver has yet to decide.
	Request(ctx context.Context, acct model.VaultAccount, ask model.VaultAsk) (grantID string, approved bool, err error)
	// Fetch collects an approved grant's credential, once. ErrTeamPending: not decided yet.
	Fetch(ctx context.Context, acct model.VaultAccount, grantID string) (vault.Material, time.Time, error)
}

// ErrTeamPending is a grant an organization approver has not decided yet.
var ErrTeamPending = errors.New("waiting for an organization approver")

// ErrTeamPlan is the platform refusing the Team Vault because the organization's plan
// does not include it: the Team Vault is part of Catalyst's paid team plan. It is an
// answer, not an outage, so the lane stops offering team accounts until the plan changes.
var ErrTeamPlan = errors.New("your organization's plan does not include the Team Vault, which is part of Catalyst's team plan")
