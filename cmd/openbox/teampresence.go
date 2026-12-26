//go:build darwin || linux

package main

import (
	"context"
	"log/slog"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/multiplayer"
)

// Team presence in the resource lane (
// docs/architecture.md): with team_presence on, the lane
// shares the developer's live sessions through the platform with the
// developer's stored login, and caches their teammates' for the hooks.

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
