//go:build darwin || linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/multiplayer"
)

func TestConfigSetsTeamPresenceAndItsAudience(t *testing.T) {
	isolateHome(t)
	t.Setenv(devconfig.EnvTeamPresence, "")
	a, out, errb := testApp(nil)
	a.stdin = strings.NewReader(`{"changes":{"team_presence":true,"team_presence_audience":"group:0b9a7c1e-1111-4222-8333-444455556666"}}`)
	if code := a.run([]string{"config", "set", "--json"}); code != exitOK {
		t.Fatalf("config set: %d %s %s", code, out, errb)
	}
	if !devconfig.ResolveTeamPresence() {
		t.Fatal("team presence not on")
	}
	if g, ok := devconfig.ResolveTeamPresenceGroups(); !ok || len(g) != 1 {
		t.Fatalf("audience: %v %v", g, ok)
	}
	vs := teamPresenceValues()
	if vs[0].Value != true || vs[0].Source != "user" || !strings.HasPrefix(vs[1].Value.(string), "group:") {
		t.Fatalf("config get: %+v", vs)
	}
	a, out, errb = testApp(nil)
	a.stdin = strings.NewReader(`{"changes":{"team_presence_audience":"everyone"}}`)
	if code := a.run([]string{"config", "set", "--json"}); code == exitOK {
		t.Fatalf("a bad audience was accepted: %s", out)
	}
	if aud, _, _ := devconfig.TeamPresenceAudience(); !strings.HasPrefix(aud, "group:") {
		t.Fatalf("a refused change still wrote: %q (%s)", aud, errb)
	}
}

func TestStoredLoginTokensRefreshOnceAndSaveTheRotatedLogin(t *testing.T) {
	isolateHome(t)
	t.Setenv(devconfig.EnvOrganization, "acme")
	envPath, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(envPath, map[string]string{devconfig.EnvLoginRefreshToken: "r1"}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := &storedLoginTokens{backendURL: devconfig.DefaultBackendURL, refresh: func(_ context.Context, _, org, rt string) (*devicelogin.Result, error) {
		calls++
		if org != "acme" || rt != "r1" {
			t.Fatalf("refresh with %q %q", org, rt)
		}
		return &devicelogin.Result{AccessToken: "a1", RefreshToken: "r2", Expiry: time.Now().Add(5 * time.Minute)}, nil
	}}
	for i := 0; i < 2; i++ {
		tok, err := s.Token(context.Background())
		if err != nil || tok != "a1" {
			t.Fatalf("token %q %v", tok, err)
		}
	}
	if calls != 1 {
		t.Fatalf("refreshed %d times for a current bearer", calls)
	}
	if rt, _ := devconfig.ReadLoginRefreshToken(); rt != "r2" {
		t.Fatalf("rotated login not saved: %q", rt)
	}
}

func TestSessionPeersShowsWhatTeamPresenceShares(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "sess-a")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte("[remote \"origin\"]\n\turl = git@github.com:example-co/example-fe.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ := multiplayerStore()
	if _, err := s.Touch(goalScopeOf(t, "sess-a")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvTeamPresence, "1")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "peers"}); code != exitOK {
		t.Fatalf("%d %s", code, errb)
	}
	if !strings.Contains(out.String(), `shared with your team (org): github.com/example-co/example-fe on main`) ||
		!strings.Contains(out.String(), `goal "rework the OpenBox login page"`) {
		t.Fatalf("out:\n%s", out)
	}
	// A plan without team presence is reported, in text and to the app.
	s.SaveTeamState(multiplayer.TeamStateNeedsPlan)
	a, out, _ = testApp(nil)
	_ = a.run([]string{"session", "peers"})
	if !strings.Contains(out.String(), "part of Catalyst's team plan") {
		t.Fatalf("plan not reported:\n%s", out)
	}
	// On the hosted platform the app gets the billing page; a self-hosted organization
	// gets no link, only the administrator.
	t.Setenv(devconfig.EnvBackendURL, devconfig.DefaultBackendURL)
	hostedURL := devconfig.PlanUpgradeURL(devconfig.DefaultBackendURL)
	a, out, _ = testApp(nil)
	_ = a.run([]string{"session", "peers", "--json"})
	if !strings.Contains(out.String(), `"team":"needs_plan"`) || !strings.Contains(out.String(), `"upgrade_url":"`+hostedURL+`"`) {
		t.Fatalf("hosted json:\n%s", out)
	}
	a, out, _ = testApp(nil)
	_ = a.run([]string{"session", "peers"})
	if !strings.Contains(out.String(), hostedURL) {
		t.Fatalf("hosted text:\n%s", out)
	}
	t.Setenv(devconfig.EnvBackendURL, "https://openbox.internal.example.com")
	a, out, _ = testApp(nil)
	_ = a.run([]string{"session", "peers", "--json"})
	if !strings.Contains(out.String(), `"team":"needs_plan"`) || strings.Contains(out.String(), "upgrade_url") {
		t.Fatalf("self-hosted json:\n%s", out)
	}
	a, out, _ = testApp(nil)
	_ = a.run([]string{"session", "peers"})
	if !strings.Contains(out.String(), "Ask your OpenBox administrator to enable the Team plan") || strings.Contains(out.String(), hostedURL) {
		t.Fatalf("self-hosted text:\n%s", out)
	}
	t.Setenv(devconfig.EnvTeamPresence, "0")
	a, out, _ = testApp(nil)
	_ = a.run([]string{"session", "peers"})
	if strings.Contains(out.String(), "shared with your team") || strings.Contains(out.String(), "team plan") {
		t.Fatalf("off, yet shown as shared:\n%s", out)
	}
}
