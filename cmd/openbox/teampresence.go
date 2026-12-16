//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/multiplayer"
)

// Team presence in the resource lane (
// docs/architecture.md): with team_presence on, the lane
// shares the developer's live sessions through the platform with the
// developer's stored login, and caches their teammates' for the hooks.

// errNoStoredLogin is a machine with no `openbox auth` login to share with.
var errNoStoredLogin = errors.New("not logged in: run `openbox auth` to share sessions with your team")

// storedLoginTokens hands out bearers from the developer's stored login,
// refreshing under the login lock and saving the rotated login, like `init`.
type storedLoginTokens struct {
	backendURL string
	refresh    func(ctx context.Context, backendURL, org, refreshToken string) (*devicelogin.Result, error)

	mu     sync.Mutex
	bearer string
	expiry time.Time
}

func (s *storedLoginTokens) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bearer != "" && time.Until(s.expiry) > 30*time.Second {
		return s.bearer, nil
	}
	org, _, err := devconfig.ResolveOrganizationWithSource()
	if err != nil {
		return "", err
	}
	lockCtx, cancel := context.WithTimeout(ctx, loginLockWait)
	defer cancel()
	release, err := devconfig.LockLogin(lockCtx)
	if err != nil {
		return "", err
	}
	defer release()
	stored, err := devconfig.ReadLoginRefreshToken()
	if err != nil {
		return "", err
	}
	if org == "" || stored == "" {
		return "", errNoStoredLogin
	}
	res, err := s.refresh(ctx, s.backendURL, org, stored)
	if res != nil && res.RefreshToken != "" && res.RefreshToken != stored {
		// The stored login is spent the moment it is used: save the rotated
		// one before anything else can fail.
		if envPath, perr := devconfig.OrgEnvFilePath(); perr == nil {
			_ = devconfig.WriteEnvFile(envPath, map[string]string{devconfig.EnvLoginRefreshToken: res.RefreshToken})
		}
	}
	if err != nil {
		return "", err
	}
	s.bearer, s.expiry = res.AccessToken, res.Expiry
	if s.expiry.IsZero() {
		s.expiry = time.Now().Add(time.Minute)
	}
	return s.bearer, nil
}

// teamSettings reads team_presence and its audience on every tick.
// Standalone mode shares nothing, and an unreadable audience turns sharing
// off rather than widening it.
func teamSettings() multiplayer.TeamSettings {
	groups, ok := devconfig.ResolveTeamPresenceGroups()
	return multiplayer.TeamSettings{
		Enabled: ok && devconfig.ResolveMultiplayer() && devconfig.ResolveTeamPresence() &&
			!standaloneForSharing() && devconfig.ResolveBackendURL() != "",
		Groups: groups,
	}
}

// startTeamPresence runs the team sync until ctx ends. The lane always runs
// it; with team_presence off a tick only clears what an earlier tick shared.
func (a *app) startTeamPresence(ctx context.Context, logger *slog.Logger) {
	home, err := devconfig.Home()
	if err != nil {
		logger.Warn("multiplayer: team: no OpenBox home", "err", err)
		return
	}
	backendURL := devconfig.ResolveBackendURL()
	tokens := &storedLoginTokens{backendURL: backendURL, refresh: a.newRefresh}
	ts := &multiplayer.TeamSync{
		Store:    multiplayer.Open(home),
		Client:   &multiplayer.HTTPTeamClient{Base: backendURL, Token: tokens.Token},
		Intent:   hookflow.SessionIntent,
		Settings: teamSettings,
		Log:      logger,
	}
	ts.Run(ctx, multiplayer.TeamSyncEvery)
}
