package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
)

func runOrgReview(t *testing.T, review func() (*backend.OrgReview, error)) (code int, docs []map[string]any, stderr string) {
	t.Helper()
	a, out, errb := testApp(nil)
	var bearers []string
	a.newOrgReview = func(_ context.Context, _ string, bearer string) (*backend.OrgReview, error) {
		bearers = append(bearers, bearer)
		return review()
	}
	code = a.run([]string{"auth", "--review", "--json"})
	if code == exitOK && (len(bearers) != 1 || bearers[0] != testBearer) {
		t.Fatalf("bearers = %v", bearers)
	}
	return code, requireMachineLines(t, out.String()), errb.String()
}

func reviewGolden(t *testing.T, name string, docs []map[string]any) {
	t.Helper()
	ev := eventsNamed(docs, "organization_review")
	if len(ev) != 1 {
		t.Fatalf("organization_review events = %v", docs)
	}
	raw, err := json.MarshalIndent(ev[0], "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	todayGolden(t, "auth/"+name+".json.golden", string(raw)+"\n")
}

// After sign-in and before any agent is linked, the review reads what the organization requires with the
// stored login, and registers nothing.
func TestAuthReviewReadsTheOrganizationsRequirements(t *testing.T) {
	isolateHome(t)
	seedStoredLogin(t)
	code, docs, errb := runOrgReview(t, func() (*backend.OrgReview, error) {
		return &backend.OrgReview{Organization: testOrgAlias,
			RequiredRules: []backend.OrgRule{{ID: "r-1", Title: "Never push to main", Action: "block"}},
			Reviewer:      &backend.OrgReviewer{Name: "Dana Lee", Email: "dana@acme.dev"},
			Locks:         []backend.OrgLock{{Key: "safety.checks.threat_in_prompt", Value: "enforce"}}}, nil
	})
	if code != exitOK {
		t.Fatalf("exit = %d; %s", code, errb)
	}
	if res := terminalEvent(t, docs); res["ok"] != true {
		t.Fatalf("terminal = %v", res)
	}
	reviewGolden(t, "review", docs)
	if registeredOrStandalone(t, "claude-code") {
		t.Fatal("the review installed something")
	}
}

// A server without the endpoint yet: the review says it is not available, with empty lists, and succeeds.
func TestAuthReviewOnAServerWithoutIt(t *testing.T) {
	isolateHome(t)
	seedStoredLogin(t)
	code, docs, errb := runOrgReview(t, func() (*backend.OrgReview, error) {
		return nil, &backend.APIError{StatusCode: http.StatusNotFound}
	})
	if code != exitOK {
		t.Fatalf("exit = %d; %s", code, errb)
	}
	reviewGolden(t, "review-unavailable", docs)
}

func TestAuthReviewRefusals(t *testing.T) {
	isolateHome(t)
	seedStoredLogin(t)
	if code, _, errb := runOrgReview(t, func() (*backend.OrgReview, error) {
		return nil, &backend.APIError{StatusCode: http.StatusForbidden}
	}); code == exitOK || !strings.Contains(errb, "could not read") {
		t.Fatalf("a refusal passed: %d %s", code, errb)
	}
	a, _, _ := testApp(nil)
	if code := a.run([]string{"auth", "--review", "--login"}); code == exitOK {
		t.Fatal("--review --login was accepted")
	}
	clearStoredLogin(t)
	if code, _, errb := runOrgReview(t, func() (*backend.OrgReview, error) {
		t.Fatal("read without a login")
		return nil, nil
	}); code == exitOK || !strings.Contains(errb, "openbox auth") {
		t.Fatalf("no login: %d %s", code, errb)
	}
}
