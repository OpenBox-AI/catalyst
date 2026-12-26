package main

import (
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
	"os"
	"path/filepath"
	"testing"
)

func TestServiceEnrollment(t *testing.T) {
	doc := weakening.Doc{}
	exerciseEnrollment(t, serviceGenerations{exchange: func(r approvalRequest) (approvalReply, error) {
		return answerGenerations(r, func() (weakening.Doc, error) { return doc, nil }, func(d weakening.Doc) error { doc = d; return nil }), nil
	}})
}

func exerciseEnrollment(t *testing.T, store weakening.Store) {
	home := isolateHomeUnbound(t)
	clearAgentEnv(t)
	t.Cleanup(approvalsigtest.Use())
	t.Cleanup(weakening.SetStore(store))
	old := devconfig.RequireEnrollment
	devconfig.RequireEnrollment = true
	t.Cleanup(func() { devconfig.RequireEnrollment = old })
	path := filepath.Join(home, "dev.json")
	d := devconfig.Deployment{Organization: "alpha", Endpoints: devconfig.Endpoints{Core: "https://core.example/path", Backend: "https://api.example"}}
	sign := func(i weakening.Item) string {
		t.Helper()
		seals, err := weakening.NewPlan([]weakening.Item{i}).Execute("")
		if err != nil {
			t.Fatal(err)
		}
		return seals[i.Scope][i.Key]
	}
	if _, err := weakening.NewPlan([]weakening.Item{d.Item(path)}).Execute(""); err == nil {
		t.Fatal("unsigned enrollment accepted")
	}
	approvalsigtest.Confirmed(t, false)
	save := func() {
		t.Helper()
		if err := devconfig.WriteConfig(path, devconfig.Update{Organization: d.Organization, BaseURL: d.Core, BackendURL: d.Backend, Seals: map[string]string{devconfig.DeploymentKey: d.Seal}}); err != nil {
			t.Fatal(err)
		}
	}
	d.Seal = sign(d.Item(path))
	save()
	login, _ := devconfig.OrgEnvFilePath()
	if err := d.SaveLogin(login, "synthetic"); err != nil {
		t.Fatal(err)
	}
	if _, v, e := devconfig.LoginFor(d.Backend, d.Organization); e != nil || v != "synthetic" {
		t.Fatal("verified login rejected", e)
	}
	if _, _, e := devconfig.LoginFor("https://other.example", d.Organization); e == nil {
		t.Fatal("foreign receiver accepted")
	}
	if err := devconfig.WriteEnvFile(login, map[string]string{devconfig.EnvLoginRefreshToken: "replacement"}); err != nil {
		t.Fatal(err)
	}
	if _, _, e := devconfig.LoginFor(d.Backend, d.Organization); e == nil {
		t.Fatal("changed refresh token accepted")
	}
	if err := d.SaveLogin(login, "synthetic"); err != nil {
		t.Fatal(err)
	}
	tool := "codex"
	p, _ := devconfig.DevConfigPathFor(tool)
	secrets, _ := devconfig.EnvFilePathFor(tool)
	if err := devconfig.WriteConfig(p, devconfig.Update{AgentID: "00000000-0000-4000-8000-000000000001", BaseURL: d.Core, BackendURL: d.Backend}); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(secrets, map[string]string{devconfig.EnvAPIKeyDirect: "synthetic", devconfig.EnvWorkloadPrivateKey: "key"}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		_, err := devconfig.ResolveCredentialsFor(tool)
		if (err == nil) != want {
			t.Fatalf("wanted accepted=%t, got %v", want, err)
		}
	}
	check(false)
	i, err := d.WorkloadItem(tool)
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(p, devconfig.Update{Seals: map[string]string{i.Key: sign(i)}}); err != nil {
		t.Fatal(err)
	}
	check(true)
	copyFixture := func(src, dst string) {
		t.Helper()
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	alternate := t.TempDir()
	for _, src := range []string{path, login, p, secrets} {
		rel, err := filepath.Rel(home, src)
		if err != nil {
			t.Fatal(err)
		}
		copyFixture(src, filepath.Join(alternate, rel))
	}
	t.Setenv(devconfig.EnvHome, alternate)
	check(false)
	if _, _, err := devconfig.LoginFor(d.Backend, d.Organization); err == nil {
		t.Fatal("copied login accepted in another home")
	}
	t.Setenv(devconfig.EnvHome, home)
	check(true)
	otherConfig, _ := devconfig.DevConfigPathFor("muse")
	otherSecrets, _ := devconfig.EnvFilePathFor("muse")
	copyFixture(p, otherConfig)
	copyFixture(secrets, otherSecrets)
	if _, err := devconfig.ResolveCredentialsFor("muse"); err == nil {
		t.Fatal("copied tool enrollment accepted")
	}
	t.Setenv(devconfig.EnvConfigPath, filepath.Join(home, "other.json"))
	t.Setenv(devconfig.EnvBaseURL, "https://other.example")
	check(true)
	if err := devconfig.WriteEnvFile(secrets, map[string]string{devconfig.EnvAPIKeyDirect: "changed"}); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := devconfig.WriteEnvFile(secrets, map[string]string{devconfig.EnvAPIKeyDirect: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	check(true)
	original := d
	d.Seal = ""
	save()
	check(false)
	d = original
	d.Organization = "beta"
	save()
	check(false)
	d.Seal = sign(d.Item(path))
	save()
	if _, _, e := devconfig.LoginFor(d.Backend, d.Organization); e == nil {
		t.Fatal("accepted previous login")
	}
	d = original
	save()
	check(false)
	if _, err := devconfig.CurrentDeployment(); err == nil {
		t.Fatal("replayed enrollment accepted")
	}
}
