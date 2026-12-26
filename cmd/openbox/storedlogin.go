package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
)

// The stored login is shared by every platform: `auth --review` reads with it
// everywhere, and team presence and the team vault (darwin and linux) share with it.

// errNoStoredLogin is a machine with no `openbox auth` login to share with.
var errNoStoredLogin = errors.New("not logged in: run `openbox auth` to share sessions with your team")

// storedLoginTokens hands out bearers from the developer's stored login,
// refreshing under the login lock and saving the rotated login, like `init`.
type storedLoginTokens struct {
	backendURL string
	refresh    func(ctx context.Context, backendURL, org, refreshToken string) (*devicelogin.Result, error)

	mu         sync.Mutex
	bearer     string
	credential string
	expiry     time.Time
}

func (s *storedLoginTokens) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	deployment, stored, err := devconfig.LoginFor(s.backendURL, org)
	if err != nil {
		return "", err
	}
	if org == "" || stored == "" {
		return "", errNoStoredLogin
	}
	if s.bearer != "" && s.credential == stored && time.Until(s.expiry) > 30*time.Second {
		return s.bearer, nil
	}
	s.credential = stored
	s.bearer = ""
	res, err := s.refresh(ctx, s.backendURL, org, stored)
	if res != nil && res.RefreshToken != "" && res.RefreshToken != stored {
		// The stored login is spent the moment it is used: save the rotated
		// one before anything else can fail.
		if envPath, perr := devconfig.OrgEnvFilePath(); perr == nil {
			if e := deployment.SaveLogin(envPath, res.RefreshToken); e != nil {
				return "", e
			}
			s.credential = res.RefreshToken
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
