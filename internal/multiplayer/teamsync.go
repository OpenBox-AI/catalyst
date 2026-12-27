package multiplayer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
)

// TeamSyncEvery is how often the lane shares and fetches: well inside the
// platform's 180 s presence lifetime.
const TeamSyncEvery = 60 * time.Second

// TeamClient is the platform's presence API.
type TeamClient interface {
	Heartbeat(ctx context.Context, ref string, hb Heartbeat) error
	End(ctx context.Context, ref string) error
	List(ctx context.Context, repo string) ([]Teammate, error)
}

// TeamSettings is read on every tick, so a change applies without a restart.
type TeamSettings struct {
	Enabled bool
	// Groups is the audience; empty shares with the whole organization.
	Groups []string
}

// TeamSync shares the developer's live sessions and caches their
// teammates', one repository at a time. It runs in the resource lane.
type TeamSync struct {
	Store    *Store
	Client   TeamClient
	Intent   IntentFunc
	Settings func() TeamSettings
	Log      *slog.Logger
	// shared records a digest of the last accepted payload for each live reference.
	shared map[string][sha256.Size]byte
}

// Run ticks until ctx ends, then ends what it shared.
func (t *TeamSync) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		t.Tick(ctx)
		select {
		case <-ctx.Done():
			end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.endAll(end)
			cancel()
			return
		case <-tick.C:
		}
	}
}

// Tick shares every live session in a repository with an origin remote,
// ends the ones that are no longer live, and refreshes each repository's
// teammate list. With team presence off it ends everything and drops the
// cache. Failures are logged; the next tick tries again.
func (t *TeamSync) Tick(ctx context.Context) {
	if t.shared == nil {
		t.shared = map[string][sha256.Size]byte{}
	}
	set := t.Settings()
	if !set.Enabled {
		t.endAll(ctx)
		t.Store.ClearTeam()
		return
	}
	live := map[string]bool{}
	repos := map[string]bool{}
	// A tick that asks the platform nothing has no answer about the plan, so an
	// earlier refusal is not kept as if it were current; the next refused call
	// records it again.
	asked := false
	answer := func(err error) {
		asked = true
		t.answer(err)
	}
	defer func() {
		if !asked {
			t.Store.SaveTeamState("")
		}
	}()
	for _, p := range t.Store.LiveSessions() {
		if p.Remote == "" {
			continue
		}
		ref := TeamSessionRef(p.Key())
		var in Intent
		if t.Intent != nil {
			in = t.Intent(p.Scope)
		}
		hb := HeartbeatFor(p, in, set.Groups)
		payload, err := json.Marshal(hb)
		if err != nil {
			t.logf("encode a session in %s: %v", p.Remote, err)
			continue
		}
		digest := sha256.Sum256(payload)
		err = t.Client.Heartbeat(ctx, ref, hb)
		answer(err)
		if err != nil {
			// A failed refresh need not withdraw an unchanged presence. Withdraw
			// on refusal or when the previously published audience or data differs.
			if prev, ok := t.shared[ref]; ok && prev == digest && !errors.Is(err, ErrTeamRefused) {
				live[ref] = true
			}
			t.logf("share a session in %s: %v", p.Remote, err)
			continue
		}
		live[ref], repos[p.Remote], t.shared[ref] = true, true, digest
	}
	for ref := range t.shared {
		if !live[ref] {
			err := t.Client.End(ctx, ref)
			answer(err)
			if err != nil {
				t.logf("end a shared session: %v", err)
				continue
			}
			delete(t.shared, ref)
		}
	}
	for repo := range repos {
		team, err := t.Client.List(ctx, repo)
		answer(err)
		if err != nil {
			t.logf("teammates in %s: %v", repo, err)
			continue
		}
		if err := t.Store.SaveTeam(TeamCache{Repo: repo, FetchedAt: t.Store.Clock(), Teammates: team}); err != nil {
			t.logf("cache teammates: %v", err)
		}
	}
}

// answer records what one call said about the organization's plan, as soon as it
// says it: a plan refusal is needs_plan, and any successful call clears it, so an
// upgrade removes the notice on the next call that succeeds. Other failures say
// nothing about the plan.
func (t *TeamSync) answer(err error) {
	switch {
	case errors.Is(err, ErrTeamPlan):
		t.Store.SaveTeamState(TeamStateNeedsPlan)
	case err == nil:
		t.Store.SaveTeamState("")
	}
}

func (t *TeamSync) endAll(ctx context.Context) {
	for ref := range t.shared {
		if err := t.Client.End(ctx, ref); err != nil {
			t.logf("end a shared session: %v", err)
			continue
		}
		delete(t.shared, ref)
	}
}

func (t *TeamSync) logf(format string, args ...any) {
	if t.Log != nil {
		t.Log.Warn("multiplayer: team: " + fmt.Sprintf(format, args...))
	}
}

// HTTPTeamClient is TeamClient over the platform's REST API.
type HTTPTeamClient struct {
	// Base is the backend URL.
	Base string
	// Token returns a current bearer for the developer's login.
	Token func(ctx context.Context) (string, error)
	HC    *http.Client
}

// ErrTeamRefused is a 401 or 403: the login lacks presence access.
var ErrTeamRefused = errors.New("the platform refused the login for team presence")

// ErrTeamPlan is the platform refusing team presence because the organization's plan
// does not include it: team presence is part of Catalyst's paid team plan. It is a
// refusal too, so a shared session is withdrawn.
var ErrTeamPlan = fmt.Errorf("%w: your organization's plan does not include team presence, which is part of Catalyst's team plan", ErrTeamRefused)

// planErrorCode is the platform's answer to a call its organization's plan does not cover.
const planErrorCode = "feature_not_licensed"

func (c *HTTPTeamClient) do(ctx context.Context, method, path string, body, out any) error {
	tok, err := c.Token(ctx)
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HC
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := workloadauth.NoRedirects(hc).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusForbidden && refusalCode(raw) == planErrorCode:
		return ErrTeamPlan
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return ErrTeamRefused
	case resp.StatusCode >= 300:
		return fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out != nil {
		// The backend wraps every response: {"status":200,"data":<payload>}.
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return err
		}
		if len(env.Data) == 0 {
			return fmt.Errorf("%s %s: the answer had no data", method, path)
		}
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

func (c *HTTPTeamClient) Heartbeat(ctx context.Context, ref string, hb Heartbeat) error {
	return c.do(ctx, http.MethodPut, "/presence/sessions/"+url.PathEscape(ref), hb, nil)
}

func (c *HTTPTeamClient) End(ctx context.Context, ref string) error {
	return c.do(ctx, http.MethodDelete, "/presence/sessions/"+url.PathEscape(ref), nil, nil)
}

func (c *HTTPTeamClient) List(ctx context.Context, repo string) ([]Teammate, error) {
	var out []Teammate
	err := c.do(ctx, http.MethodGet, "/presence?repo="+url.QueryEscape(repo), nil, &out)
	return out, err
}

// refusalCode is the machine-readable reason in a refusal's body, if it has one.
func refusalCode(raw []byte) string {
	var e struct {
		Error any `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	code, _ := e.Error.(string)
	return code
}
