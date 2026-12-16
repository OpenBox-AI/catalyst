package main

import (
	"context"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
)

func publishTestTarget() publishTarget {
	return publishTarget{ticket: "DEMO-1073", repo: "github.com/example-co/example-fe", branch: "feat/DEMO-1073-x",
		audience: "groups", groups: []string{"g-1"}, text: "keep the v2 payments shape"}
}

func TestPublishContext_ShowsTheExactTextAndSendsOnlyOnYes(t *testing.T) {
	a, out, _ := testApp(nil)
	a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"n"}}, nil }
	logins := 0
	d := publishDeps{
		login: func(context.Context) (string, error) { logins++; return "user-jwt", nil },
		post:  func(context.Context, string, string, any) error { t.Fatal("declined, nothing may be sent"); return nil },
	}
	if code := a.publishContext(context.Background(), publishTestTarget(), false, d); code != exitOK || logins != 0 {
		t.Fatalf("decline: code=%d logins=%d", code, logins)
	}
	if !strings.Contains(out.String(), "| keep the v2 payments shape") || !strings.Contains(out.String(), "group(s) g-1") ||
		!strings.Contains(out.String(), "Nothing was sent") {
		t.Fatalf("preview = %s", out)
	}

	a, out, _ = testApp(nil)
	a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"y"}}, nil }
	var gotPath string
	var gotBody map[string]any
	d.post = func(_ context.Context, jwt, path string, body any) error {
		if jwt != "user-jwt" {
			t.Errorf("token = %q", jwt)
		}
		gotPath, gotBody = path, body.(map[string]any)
		return nil
	}
	if code := a.publishContext(context.Background(), publishTestTarget(), false, d); code != exitOK {
		t.Fatalf("publish code = %d", code)
	}
	if gotPath != "/constraints/ledger" || gotBody["ticket_key"] != "DEMO-1073" || gotBody["audience_type"] != "groups" ||
		gotBody["repo"] != "github.com/example-co/example-fe" || !strings.Contains(out.String(), "not stored") {
		t.Fatalf("post %s %v; out %s", gotPath, gotBody, out)
	}
}

func TestPublishContext_ProposeAndRefusal(t *testing.T) {
	a, _, errb := testApp(nil)
	a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"y"}}, nil }
	var gotPath string
	d := publishDeps{
		login: func(context.Context) (string, error) { return "user-jwt", nil },
		post:  func(_ context.Context, _, path string, _ any) error { gotPath = path; return nil },
	}
	if code := a.publishContext(context.Background(), publishTestTarget(), true, d); code != exitOK || gotPath != "/constraints/proposals" {
		t.Fatalf("propose: code=%d path=%s", code, gotPath)
	}
	a, _, errb = testApp(nil)
	a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"y"}}, nil }
	d.post = func(context.Context, string, string, any) error { return &backend.APIError{StatusCode: 403} }
	if code := a.publishContext(context.Background(), publishTestTarget(), false, d); code == exitOK ||
		!strings.Contains(errb.String(), "openbox session propose") {
		t.Fatalf("refusal: code=%d stderr=%s", code, errb)
	}

	// A refused proposal shows OpenBox's own reason, never the publisher
	// permission a proposal does not need.
	const scope = "This login is only valid for enrolling a developer agent with the openbox CLI."
	a, _, errb = testApp(nil)
	a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"y"}}, nil }
	d.post = func(context.Context, string, string, any) error {
		return &backend.APIError{StatusCode: 403, Body: `{"statusCode":403,"message":"` + scope + `","error":"Forbidden"}`}
	}
	if code := a.publishContext(context.Background(), publishTestTarget(), true, d); code == exitOK ||
		!strings.Contains(errb.String(), "refused the proposal: "+scope) || strings.Contains(errb.String(), "publisher") {
		t.Fatalf("proposal refusal: code=%d stderr=%s", code, errb)
	}
}
