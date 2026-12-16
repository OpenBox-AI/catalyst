package teamvault

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vault"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// Source is the Team Vault as the resource lane uses it (vaultlane.TeamSource): it lists the
// accounts under vault.TeamPrefix names, and asks for and fetches grants signed by this
// machine. It reads the enrolment on every call, so enrolling needs no lane restart.
type Source struct {
	Client *Client
	Home   string
	Sign   Signer
	Now    func() time.Time
}

var _ vaultlane.TeamSource = (*Source)(nil)

func (s *Source) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Source) enrolment() (*Enrolment, error) {
	e, err := LoadEnrolment(s.Home)
	if err != nil {
		return nil, err
	}
	if e.BackendURL != "" && !sameBase(e.BackendURL, s.Client.Base) {
		return nil, fmt.Errorf("this machine is enrolled with %s, not %s: run `openbox vault team enroll` again", e.BackendURL, s.Client.Base)
	}
	return e, nil
}

func sameBase(a, b string) bool { return strings.TrimRight(a, "/") == strings.TrimRight(b, "/") }

// Accounts lists the team accounts. A machine that is not enrolled lists none: it could not
// ask for them.
func (s *Source) Accounts(ctx context.Context) ([]model.VaultAccount, error) {
	if _, err := s.enrolment(); err != nil {
		if errors.Is(err, ErrNotEnrolled) {
			return nil, nil
		}
		return nil, err
	}
	list, err := s.Client.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.VaultAccount, 0, len(list))
	ambiguous := AmbiguousNames(list)
	for _, a := range list {
		v, ok := LaneAccount(a)
		if !ok || ambiguous[v.Name] {
			continue
		}
		out = append(out, v)
	}
	return out, nil
}

// AmbiguousNames lists aliases shared by different active platform accounts.
// Callers must not pick an account by its position in the platform response.
func AmbiguousNames(list []Account) map[string]bool {
	ids := map[string]string{}
	ambiguous := map[string]bool{}
	for _, a := range list {
		name := LaneName(a.Name)
		if name == "" || a.ID == "" || (a.Status != "" && a.Status != "active") {
			continue
		}
		if id, ok := ids[name]; ok && id != a.ID {
			ambiguous[name] = true
		}
		ids[name] = a.ID
	}
	return ambiguous
}

var nameUnsafe = regexp.MustCompile(`[^a-z0-9._-]+`)

// LaneName is the lane's name for a team account: vault.TeamPrefix and the account's name in
// the characters account names allow.
func LaneName(name string) string {
	n := strings.Trim(nameUnsafe.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-"), "-._")
	if max := 48 - len(vault.TeamPrefix); len(n) > max {
		n = strings.TrimRight(n[:max], "-._")
	}
	if n == "" {
		return ""
	}
	return vault.TeamPrefix + n
}

// LaneAccount is a. ok is false for an account the lane cannot lend.
func LaneAccount(a Account) (model.VaultAccount, bool) {
	name := LaneName(a.Name)
	if name == "" || a.ID == "" || (a.Status != "" && a.Status != "active") {
		return model.VaultAccount{}, false
	}
	v := model.VaultAccount{Name: name, Note: a.Description, Team: &model.VaultTeam{ID: a.ID, Sensitive: a.Sensitive}}
	if a.MaxTTLSeconds > 0 {
		v.MaxMinutes = min(max(a.MaxTTLSeconds/60, 5), 12*60)
	}
	str := func(k string) string { s, _ := a.Config[k].(string); return s }
	switch a.Kind {
	case "api_key":
		v.Kind, v.APIURL, v.KeyEnv, v.BaseEnv = model.VaultAPIKey, str("api_url"), str("env_name"), str("base_env")
		v.Header, v.Prefix = str("header"), str("prefix")
		v.Scopes = []string{"full", "read"}
	case "github":
		v.Kind = model.VaultGitHub
		if rs, ok := a.Config["repositories"].([]any); ok {
			for _, r := range rs {
				if s, ok := r.(string); ok {
					v.Repos = append(v.Repos, s)
				}
			}
		}
		if ps, ok := a.Config["permissions"].(map[string]any); ok {
			v.Permissions = map[string]string{}
			for k, l := range ps {
				if s, ok := l.(string); ok {
					v.Permissions[k] = s
				}
			}
		}
	case "aws":
		v.Kind, v.Region = model.VaultAWS, str("region")
		if arn := str("role_arn"); arn != "" {
			v.Scopes = []string{arn}
		}
	default:
		return model.VaultAccount{}, false
	}
	return v, vault.CheckTeamAccount(&v) == nil
}

var sessionRefUnsafe = regexp.MustCompile(`[^\w.:-]+`)

// Request asks for a grant of acct for an approved ask, signed by this machine.
func (s *Source) Request(ctx context.Context, acct model.VaultAccount, ask model.VaultAsk) (string, bool, error) {
	e, err := s.enrolment()
	if err != nil {
		return "", false, err
	}
	if acct.Team == nil {
		return "", false, fmt.Errorf("%s is not a team account", acct.Name)
	}
	scope, err := grantScope(acct, ask)
	if err != nil {
		return "", false, err
	}
	ref := sessionRefUnsafe.ReplaceAllString(ask.Session, "-")
	if len(ref) > 64 {
		ref = ref[:64]
	}
	purpose := strings.Join(strings.Fields(ask.Purpose), " ")
	if ask.Agent != "" {
		purpose = ask.Agent + ": " + purpose
	}
	if r := []rune(purpose); len(r) > 500 {
		purpose = string(r[:499]) + "…"
	}
	rec, err := SignGrant(s.Sign, e.DeviceID, GrantRequest{AccountID: acct.Team.ID, TTLSeconds: max(ask.Minutes*60, 300),
		SessionRef: ref, Purpose: purpose, Scope: scope}, s.now())
	if err != nil {
		return "", false, err
	}
	g, err := s.Client.Request(ctx, rec)
	if err != nil {
		return "", false, err
	}
	switch g.Status {
	case "approved":
		return g.ID, true, nil
	case "pending_approval":
		return g.ID, false, nil
	}
	return g.ID, false, fmt.Errorf("the Team Vault made the grant %s", g.Status)
}

// grantScope is what a GitHub grant asks for, in the platform's terms: the account's full
// repository names and the permissions.
func grantScope(acct model.VaultAccount, ask model.VaultAsk) (map[string]any, error) {
	if acct.Kind != model.VaultGitHub {
		return nil, nil
	}
	perms, err := vault.ParsePermissions(ask.Scope)
	if err != nil {
		return nil, err
	}
	for p, l := range perms {
		if l == "admin" {
			return nil, fmt.Errorf("the Team Vault lends %s at most write, not admin", p)
		}
	}
	repos, err := vault.TeamRepositories(&acct, ask.Repos)
	if err != nil {
		return nil, err
	}

	permAny := map[string]any{}
	for k, v := range perms {
		permAny[k] = v
	}
	return map[string]any{"permissions": permAny, "repositories": repos}, nil
}

// Fetch collects an approved grant's credential.
func (s *Source) Fetch(ctx context.Context, acct model.VaultAccount, grantID string) (vault.Material, time.Time, error) {
	e, err := s.enrolment()
	if err != nil {
		return nil, time.Time{}, err
	}
	g, err := s.Client.Grant(ctx, grantID)
	if err != nil {
		return nil, time.Time{}, err
	}
	if acct.Team == nil || acct.Team.ID == "" || g.AccountID != acct.Team.ID || g.ID != grantID {
		return nil, time.Time{}, errors.New("the grant does not identify the approved team account and grant")
	}
	switch g.Status {
	case "pending_approval":
		return nil, time.Time{}, vaultlane.ErrTeamPending
	case "approved":
	case "denied":
		why := "an organization approver denied it"
		if g.DecisionNote != "" {
			why += ": " + g.DecisionNote
		}
		return nil, time.Time{}, errors.New(why)
	default:
		return nil, time.Time{}, fmt.Errorf("the grant is %s", g.Status)
	}
	rec, err := SignFetch(s.Sign, e.DeviceID, grantID, s.now())
	if err != nil {
		return nil, time.Time{}, err
	}
	is, err := s.Client.Fetch(ctx, grantID, rec)
	if err != nil {
		return nil, time.Time{}, err
	}
	var expires time.Time
	if is.Credential.ExpiresAt != nil {
		expires = *is.Credential.ExpiresAt
	}
	vals := is.Credential.Values
	m := vault.Material{}
	switch acct.Kind {
	case model.VaultAPIKey:
		m["key"] = vals["value"]
	default:
		for k, v := range vals {
			m[k] = v
		}
	}
	clear(vals)
	return m, expires, nil
}
