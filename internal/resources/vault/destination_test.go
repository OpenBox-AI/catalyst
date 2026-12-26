package vault

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

func TestVaultDestinations(t *testing.T) {
	for _, raw := range []string{"http://localhost.example", "http://127.0.0.1.example", "http://localhost@other.example", "http://127.0.0.1", "http://[::1]",
		"https://", "https://user@api.example", "https://example:",
		"https://example:0", "https://example:65536", "https://example:bad",
		"https://bad..host", "https://[bad]", "https://::1", "https://example/a/../b",
		"https://example/%2e%2e", "https://example?query", "https://example#fragment", "//example", "https://example/%zz"} {
		for _, kind := range []string{model.VaultAPIKey, model.VaultGitHub, model.VaultAWS} {
			a := model.VaultAccount{Name: "demo", Kind: kind, APIURL: raw, AppID: "1", InstallationID: "2", Scopes: []string{"arn:aws:iam::1:role/demo"}}
			if kind == model.VaultAPIKey {
				a.Scopes = nil
			}
			if CheckAccount(&a) == nil {
				t.Errorf("accepted %s %s", kind, raw)
			}
			a.Name = "team.demo"
			a.Team = &model.VaultTeam{ID: "team"}
			if CheckTeamAccount(&a) == nil {
				t.Errorf("team accepted %s %s", kind, raw)
			}
		}
	}
	for _, raw := range []string{"https://api.example/v1", "https://[::1]:8443/internal", "https://127.0.0.1:443", "https://example:65535/"} {
		if err := CheckAccount(&model.VaultAccount{Name: "demo", Kind: model.VaultAPIKey, APIURL: raw}); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestVaultCredentialRequestsDoNotRedirect(t *testing.T) {
	var hits, approved atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer other.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing credential")
		}
		approved.Add(1)
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	opts := Opts{Client: origin.Client()}
	ctx := context.Background()
	gh := model.VaultAccount{Kind: model.VaultGitHub, APIURL: origin.URL, AppID: "1", InstallationID: "2"}
	_, key := testKey(t)
	if _, err := Mint(ctx, gh, Material{"private_key": key}, model.VaultAsk{Scope: "contents:read"}, opts); err == nil {
		t.Fatal("redirected GitHub mint")
	}
	if err := Revoke(ctx, gh, &Credential{Token: "synthetic"}, opts); err == nil {
		t.Fatal("redirected revocation")
	}
	aws := model.VaultAccount{Kind: model.VaultAWS, APIURL: origin.URL}
	if _, err := Mint(ctx, aws, Material{"access_key_id": "test", "secret_access_key": "test", "session_token": "test"}, model.VaultAsk{}, opts); err == nil {
		t.Fatal("redirected AWS mint")
	}
	u, err := url.Parse(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(NewProxy(func(string) (Route, string, bool) {
		return Route{Upstream: u, Key: "synthetic", Transport: origin.Client().Transport}, "", true
	}))
	defer proxy.Close()
	req, err := http.NewRequest(http.MethodGet, proxy.URL+"/v1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", NewProxyToken())
	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "" {
		t.Fatal("proxy passed through a redirect target")
	}
	if hits.Load() != 0 || approved.Load() != 4 {
		t.Fatalf("origin=%d alternate=%d", approved.Load(), hits.Load())
	}
	gh.APIURL = "http://localhost.example"
	if _, err := MintTeam(gh, Material{"token": "test"}, time.Now(), opts); err == nil {
		t.Fatal("team credential accepted an invalid endpoint")
	}
}

func TestDefaultVaultEndpoints(t *testing.T) {
	for _, tc := range []struct{ kind, raw string }{
		{model.VaultGitHub, "https://api.github.com"},
		{model.VaultAWS, "https://sts.us-east-1.amazonaws.com/"},
	} {
		u, err := APIEndpoint(model.VaultAccount{Kind: tc.kind})
		if err != nil || u.String() != tc.raw {
			t.Fatalf("%s default: %v %v", tc.kind, u, err)
		}
	}
	for _, region := range []string{"us-east-1.example", "other/path", "user@host"} {
		if _, err := APIEndpoint(model.VaultAccount{Kind: model.VaultAWS, Region: region}); err == nil {
			t.Errorf("invalid AWS region %q accepted", region)
		}
	}
}

func TestInvalidVaultDestinationsReceiveNoCredentials(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	ctx := context.Background()
	_, key := testKey(t)
	gh := model.VaultAccount{Kind: model.VaultGitHub, APIURL: srv.URL, AppID: "1", InstallationID: "2"}
	opts := Opts{Client: srv.Client(), ProxyBase: "http://127.0.0.1:99"}
	if _, err := Mint(ctx, gh, Material{"private_key": key}, model.VaultAsk{Scope: "contents:read"}, opts); err == nil {
		t.Fatal("invalid GitHub address")
	}
	if err := Revoke(ctx, gh, &Credential{Token: "synthetic"}, opts); err == nil {
		t.Fatal("invalid revocation address")
	}
	if _, err := Mint(ctx, model.VaultAccount{Kind: model.VaultAWS, APIURL: srv.URL}, Material{"access_key_id": "test", "secret_access_key": "test"}, model.VaultAsk{}, opts); err == nil {
		t.Fatal("invalid STS address")
	}
	if _, err := Mint(ctx, model.VaultAccount{Kind: model.VaultAPIKey, APIURL: srv.URL}, Material{"key": "test"}, model.VaultAsk{}, opts); err == nil {
		t.Fatal("invalid proxy address")
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid endpoint received %d requests", hits.Load())
	}
}
