package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"os"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// `openbox auth --login`: link this machine's registered developer agents to
// the developer. The developer signs in once through their organization's
// OIDC device flow; for each agent, Core issues a one-time nonce to that
// agent's workload identity, and the Backend claims the agent for the
// signed-in user with that nonce. The user token lives only in this
// process and is discarded when it ends; nothing user-scoped is written.

type registeredAgent struct {
	tool    string
	agentID string
}

type loginDeps struct {
	agents func() []registeredAgent
	login  func(ctx context.Context) (string, error)
	nonce  func(ctx context.Context, tool string) (string, error)
	claim  func(ctx context.Context, userToken, agentID, nonce string) error
	// signingKey fetches the org's bundle signing key as one tool's agent
	// (its runtime key, the credential the bundle fetch uses), to pin on that
	// tool after the sign-in linked it. Nil skips pinning.
	signingKey func(ctx context.Context, tool string) (*backend.SigningKey, error)
	// org is the organization alias the sign-in is for; a served signing
	// key must name the same organization.
	org string
	// repin replaces an already pinned key that differs from the served one.
	repin bool
}

// cliClientID is the x-openbox-client the backend expects beside a
// developer's own bearer: the openbox-cli client the login was issued to.
const cliClientID = "openbox-cli"

// loginOrganization is the organization alias a developer login is for, the
// one `openbox auth` stored (or OPENBOX_ORGANIZATION). It is required: the
// login's token must name exactly one organization.
func loginOrganization(verb string) (string, error) {
	org, _, err := devconfig.ResolveOrganizationWithSource()
	if err != nil {
		return "", err
	}
	if org == "" {
		return "", fmt.Errorf("%s needs your organization alias: run `openbox auth` first, or set %s", verb, devconfig.EnvOrganization)
	}
	return org, nil
}

// userAccessToken runs the developer login (the same device grant and claim
// checks as `openbox auth`) and returns its access token in memory only.
// The refresh token is not stored here: this login authorizes one command.
func (a *app) userAccessToken(ctx context.Context, backendURL, org string) (string, error) {
	res, err := a.newLogin(ctx, backendURL, org)
	if err != nil {
		return "", err
	}
	return res.AccessToken, nil
}

func (a *app) runAuthLogin(repin bool) int {
	org, err := loginOrganization("openbox auth --login")
	if err != nil {
		return a.errorf("%v", err)
	}
	if devconfig.RequireEnrollment {
		if err := a.ensureEnrollmentAuthority(); err != nil {
			return a.errorf("%v", err)
		}
		d, err := devconfig.CurrentDeployment()
		if err != nil || d.Organization != org {
			return a.errorf("%v", devconfig.ErrEnrollment)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		return a.claimAgents(ctx, cloudLoginDeps(a, d.Backend, org, repin))
	}
	backendURL := devconfig.ResolveBackendURL()
	if backendURL == "" {
		return a.errorf("%v", devconfig.ErrEnrollment)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	return a.claimAgents(ctx, cloudLoginDeps(a, backendURL, org, repin))
}

// cloudLoginDeps wires a sign-in to this machine's tools and the backend at
// backendURL.
func cloudLoginDeps(a *app, backendURL, org string, repin bool) loginDeps {
	return loginDeps{
		agents: registeredAgents,
		login: func(ctx context.Context) (string, error) {
			return a.userAccessToken(ctx, backendURL, org)
		},
		nonce: func(ctx context.Context, tool string) (string, error) {
			dc, err := devconfig.ResolveCredentialsFor(tool)
			if err != nil {
				return "", err
			}
			if dc.BackendURL != backendURL {
				return "", devconfig.ErrEnrollment
			}
			cl, err := hookflow.Credentials{BaseURL: dc.BaseURL, APIKey: dc.APIKey, AgentID: dc.AgentID,
				WorkloadPrivateKey: dc.WorkloadPrivateKey, TokenCachePath: dc.TokenCachePath}.NewClient(nil)
			if err != nil {
				return "", err
			}
			n, err := cl.IssueClaimNonce(ctx)
			return n.Nonce, err
		},
		claim: func(ctx context.Context, userToken, agentID, nonce string) error {
			_, err := backend.New(backendURL, userToken, cliClientID).Claim(ctx, agentID, nonce)
			return err
		},
		signingKey: func(ctx context.Context, tool string) (*backend.SigningKey, error) {
			dc, err := devconfig.ResolveCredentialsFor(tool)
			if err != nil {
				return nil, err
			}
			if dc.BackendURL != backendURL {
				return nil, devconfig.ErrEnrollment
			}
			return backend.NewAgent(backendURL, dc.APIKey).BundleSigningKey(ctx)
		},
		org:   org,
		repin: repin,
	}
}

// registeredAgents lists the tools on this machine with a registered agent:
// complete credentials and an agent id. A standalone tool's local identity
// has neither and is never listed.
func registeredAgents() []registeredAgent {
	var out []registeredAgent
	for _, tool := range provider.Supported() {
		if id := registeredAgentID(tool); id != "" {
			out = append(out, registeredAgent{tool: tool, agentID: id})
		}
	}
	return out
}

func registeredAgentID(tool string) string {
	creds, err := devconfig.ResolveCredentialsFor(tool)
	if err != nil {
		return ""
	}
	return creds.AgentID
}

func (a *app) claimAgents(ctx context.Context, d loginDeps) int {
	agents := d.agents()
	if setuptransaction.Active() {
		state, err := setuptransaction.Read(os.Getenv(setuptransaction.Env))
		if err != nil {
			return a.errorf("read setup selection: %v", err)
		}
		selected := agents[:0:0]
		for _, agent := range agents {
			if slices.Contains(state.Providers, agent.tool) {
				selected = append(selected, agent)
			}
		}
		agents = selected
	}
	if len(agents) == 0 {
		return a.errorf("no developer agent is registered on this machine; run `openbox init` first%s", standaloneRegisterHint())
	}
	userToken, err := d.login(ctx)
	if err != nil {
		return a.errorf("sign-in did not complete: %v", err)
	}
	defer func() { userToken = "" }()
	linked, failed := 0, 0
	var owned []string
	for _, ag := range agents {
		// One nonce per agent, requested after sign-in: it expires in
		// minutes and the sign-in may take longer.
		nonce, err := d.nonce(ctx, ag.tool)
		if err == nil {
			err = d.claim(ctx, userToken, ag.agentID, nonce)
		}
		var apiErr *backend.APIError
		switch {
		case err == nil:
			linked++
			owned = append(owned, ag.tool)
			fmt.Fprintf(a.stdout, "  %s: agent %s is now linked to you\n", ag.tool, ag.agentID)
			a.event("linked_agent", map[string]any{"provider": ag.tool, "agent_id": ag.agentID})
		case errors.As(err, &apiErr) && apiErr.StatusCode == 409:
			// A re-claim by the same owner succeeds, so a conflict means
			// another person owns this agent: it is not linked to you and its
			// mode is left alone.
			failed++
			fmt.Fprintf(a.stderr, "  %s: agent %s is owned by someone else; it was not linked to you and its mode is unchanged. "+
				"Ask its owner or an admin to release it, or register a new agent with `openbox init --provider %s`\n", ag.tool, ag.agentID, ag.tool)
		case errors.As(err, &apiErr) && apiErr.StatusCode == 403:
			failed++
			fmt.Fprintf(a.stderr, "  %s: your account may not claim developer agents (Developer role needed)\n", ag.tool)
		case errors.As(err, &apiErr) && apiErr.StatusCode == 401:
			failed++
			fmt.Fprintf(a.stderr, "  %s: the claim was refused (sign-in or one-time nonce not accepted)\n", ag.tool)
		default:
			failed++
			fmt.Fprintf(a.stderr, "  %s: could not link agent %s: %v\n", ag.tool, ag.agentID, err)
		}
	}
	pinFailed := false
	if len(owned) > 0 && d.signingKey != nil {
		var refused map[string]bool
		pinFailed, refused = a.pinOrgSigningKeys(ctx, d, owned)
		// A key for another organization may be an impersonation: the tool
		// that was served it stays in its current mode.
		kept := owned[:0:0]
		for _, tool := range owned {
			if !refused[tool] {
				kept = append(kept, tool)
			}
		}
		owned = kept
	}
	fmt.Fprintln(a.stdout, "Your sign-in token was used only for this and was not stored.")
	a.switchToCloud(owned)
	if pinFailed || (failed > 0 && (linked == 0 || setuptransaction.Active())) {
		return exitError
	}
	return exitOK
}
