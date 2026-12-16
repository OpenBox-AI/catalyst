package devicelogin

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// tokenClaims is the part of an access token the CLI reads for its own
// messages and checks. Nothing here is trusted for authorization.
type tokenClaims struct {
	sub   string
	email string
	azp   string
	exp   time.Time
}

// clockSkew is how far a token's exp may lag this machine's clock before it is
// refused as already expired.
const clockSkew = 30 * time.Second

// errClaimShape is the sentence for a token the identity provider issued in a
// shape the backend rejects: a realm configuration problem, not the person's.
var errClaimShape = errors.New("the identity provider issued an organization claim the backend will not accept; ask an OpenBox admin to re-run the realm bootstrap")

// checkClaims is a shape check on an access token, NOT authentication: the
// signature is not verified (the backend does that), so it proves nothing about
// who issued the token. It exists so a wrong alias or a misconfigured client is
// reported here, with its cause, instead of as the backend's bare 401.
//
// The organization rules mirror the backend's own validation exactly: the
// scope holds exactly one organization:<alias> selector (no bare organization,
// no organization:*), and the organization claim is a JSON object with exactly
// one key, that alias, whose value carries a non-empty string id.
func checkClaims(token, organization, clientID string, now time.Time) (*tokenClaims, error) {
	mc := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, mc); err != nil {
		return nil, fmt.Errorf("the identity provider returned an access token that is not a JWT: %w", err)
	}
	azp, _ := mc["azp"].(string)
	if azp != clientID {
		return nil, fmt.Errorf("the login was issued to client %q, not %q; the identity provider is misconfigured", azp, clientID)
	}
	notMember := fmt.Errorf("this account is not a member of organization %q, or the alias is wrong; check `openbox auth`", organization)

	scope, _ := mc["scope"].(string)
	var selectors []string
	for _, s := range strings.Fields(scope) {
		if s == "organization" || s == "organization:*" {
			return nil, errClaimShape
		}
		if strings.HasPrefix(s, "organization:") {
			selectors = append(selectors, strings.ToLower(strings.TrimPrefix(s, "organization:")))
		}
	}
	switch {
	case len(selectors) > 1:
		return nil, errClaimShape
	case len(selectors) == 0 || selectors[0] != organization:
		return nil, notMember
	}

	raw, present := mc["organization"]
	if !present || raw == nil {
		return nil, notMember
	}
	orgs, ok := raw.(map[string]any)
	if !ok {
		return nil, errClaimShape
	}
	entry, member := orgs[organization]
	switch {
	case !member && len(orgs) <= 1:
		return nil, notMember
	case len(orgs) != 1:
		return nil, errClaimShape
	}
	fields, ok := entry.(map[string]any)
	if !ok {
		return nil, errClaimShape
	}
	if id, _ := fields["id"].(string); id == "" {
		return nil, errClaimShape
	}

	c := &tokenClaims{azp: azp}
	c.sub, _ = mc["sub"].(string)
	c.email, _ = mc["email"].(string)
	if c.email == "" {
		c.email, _ = mc["preferred_username"].(string)
	}
	if exp, err := mc.GetExpirationTime(); err == nil && exp != nil {
		c.exp = exp.Time
	}
	if !c.exp.IsZero() && c.exp.Before(now.Add(-clockSkew)) {
		return nil, errors.New("the identity provider issued an access token that has already expired; check this machine's clock")
	}
	return c, nil
}
