package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
)

// authReviewDoc is `openbox auth --review --json`'s organization_review event: what the organization
// asks of this developer, read after `openbox auth` and before `openbox init` links any agent. Available
// is false, with Reason, when the server cannot answer yet; the lists are then empty, never guessed.
type authReviewDoc struct {
	Organization  string               `json:"organization"`
	Available     bool                 `json:"available"`
	Reason        string               `json:"reason,omitempty"`
	RequiredRules []backend.OrgRule    `json:"required_rules"`
	Reviewer      *backend.OrgReviewer `json:"reviewer"`
	Locks         []backend.OrgLock    `json:"locks"`
}

// The reason a review is not available.
const reviewNotSupported = "not_supported_by_server"

// authReviewTimeout bounds the whole read: the refresh and the request.
const authReviewTimeout = 30 * time.Second

// runAuthReview reads the organization's review with the stored login. It registers nothing and
// changes no setting; the one write is the rotated login, which every use of the login saves.
func (a *app) runAuthReview() int {
	org, err := loginOrganization("openbox auth --review")
	if err != nil {
		return a.errorf("%v", err)
	}
	backendURL := devconfig.ResolveBackendURL()
	ctx, cancel := context.WithTimeout(context.Background(), authReviewTimeout)
	defer cancel()
	tokens := &storedLoginTokens{backendURL: backendURL, refresh: a.newRefresh}
	bearer, err := tokens.Token(ctx)
	if errors.Is(err, errNoStoredLogin) {
		return a.errorf("not logged in: run `openbox auth` first")
	}
	if err != nil {
		return a.errorf("could not use your login: %v", err)
	}
	doc := authReviewDoc{Organization: org, RequiredRules: []backend.OrgRule{}, Locks: []backend.OrgLock{}}
	review, err := a.newOrgReview(ctx, backendURL, bearer)
	switch {
	case backend.IsUnsupported(err):
		doc.Reason = reviewNotSupported
	case err != nil:
		return a.errorf("could not read your organization's review: %v", err)
	default:
		doc.Available = true
		if review.RequiredRules != nil {
			doc.RequiredRules = review.RequiredRules
		}
		if review.Locks != nil {
			doc.Locks = review.Locks
		}
		doc.Reviewer = review.Reviewer
	}
	a.event("organization_review", map[string]any{
		"organization": doc.Organization, "available": doc.Available, "reason": doc.Reason,
		"required_rules": doc.RequiredRules, "reviewer": doc.Reviewer, "locks": doc.Locks,
	})
	a.printAuthReview(doc)
	return exitOK
}

func (a *app) printAuthReview(doc authReviewDoc) {
	fmt.Fprintf(a.stdout, "\nOrganization %s\n", doc.Organization)
	if !doc.Available {
		a.row("review", "not available: this OpenBox server does not offer it yet")
		return
	}
	if len(doc.RequiredRules) == 0 {
		a.row("rules", "none required")
	}
	for _, r := range doc.RequiredRules {
		a.row("rule", "%s (%s)", r.Title, r.Action)
	}
	if doc.Reviewer == nil {
		a.row("reviewer", "none assigned")
	} else {
		a.row("reviewer", "%s", strings.TrimSpace(doc.Reviewer.Name+" "+angle(doc.Reviewer.Email)))
	}
	for _, l := range doc.Locks {
		a.row("locked", "%s = %v", l.Key, l.Value)
	}
}

func angle(email string) string {
	if email == "" {
		return ""
	}
	return "<" + email + ">"
}
