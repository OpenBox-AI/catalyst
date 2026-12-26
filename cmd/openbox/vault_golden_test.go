//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// The documents the desktop's Vault page reads, pinned as goldens the desktop fixtures are synced
// from (desktop/scripts/sync-fixtures.sh). Every value is synthetic, and none is a secret: the
// status document never carries one.

func vaultGoldenStatus() vaultStatusDoc {
	at := func(hhmm string) time.Time {
		t, err := time.Parse(time.RFC3339, "2026-12-07T"+hhmm+":00Z")
		if err != nil {
			panic(err)
		}
		return t
	}
	ended := at("09:40")
	used := at("10:12")
	tokenEnd := at("10:40")
	return vaultStatusDoc{SchemaVersion: vaultSchemaVersion, StatusResp: vaultlane.StatusResp{
		Accounts: []*model.VaultAccount{
			{Name: "github-openbox", Kind: model.VaultGitHub, Note: "the OpenBox org's CI app", AppID: "123456", InstallationID: "7890123",
				Repos: []string{"example-co/example-workspace"}, Permissions: map[string]string{"contents": "write", "pull_requests": "write"}},
			{Name: "openai", Kind: model.VaultAPIKey, APIURL: "https://api.openai.com/v1", KeyEnv: "OPENAI_API_KEY", BaseEnv: "OPENAI_BASE_URL",
				Scopes: []string{"full", "read"}, MaxMinutes: 120},
			{Name: "aws-staging", Kind: model.VaultAWS, Region: "us-east-1", Scopes: []string{"arn:aws:iam::111122223333:role/deploy-staging"}},
			{Name: "staging-admin", Kind: model.VaultPassword, Username: "ci-bot", URL: "https://staging.example.com/login"},
		},
		Grants: []*model.VaultGrant{
			{ID: "g0a1b2c3d4e5f", VaultAsk: model.VaultAsk{Account: "openai", Kind: model.VaultAPIKey, Scope: "full", Minutes: 30,
				Purpose: "run the eval suite against gpt-5", Session: "claude:4242", Agent: "claude", Repo: "example-workspace"},
				Created: at("10:05"), Expires: at("10:35"), Uses: 14, LastUsed: &used},
			{ID: "g6f7e8d9c0b1a", VaultAsk: model.VaultAsk{Account: "aws-staging", Kind: model.VaultAWS, Scope: "arn:aws:iam::111122223333:role/deploy-staging",
				Minutes: 15, Purpose: "deploy the preview stack", Session: "codex:5151", Agent: "codex", Repo: "openbox-infra"},
				Created: at("09:20"), Expires: at("09:35"), Ended: &ended, EndReason: "expired", Uses: 1,
				Note: "an STS session cannot be cut short: it works until it expires"},
			{ID: "g1c2d3e4f5a6b", VaultAsk: model.VaultAsk{Account: "github-openbox", Kind: model.VaultGitHub, Scope: "contents:read", Repos: []string{"example-co/example-workspace"},
				Minutes: 15, RequestedMinutes: 5, Purpose: "read the release notes", Session: "claude:4242", Agent: "claude", Repo: "example-workspace"},
				Created: at("09:40"), Expires: at("09:55"), Ended: &ended, EndReason: "revoked", Uses: 2,
				CredentialExpires: &tokenEnd, Revocation: model.RevocationFailed},
		},
		Approvals: []*model.Approval{
			{ID: "3c4d5e6f7a8b", What: "Claude Code wants github-openbox: contents:write on example-co/example-workspace for 30 min. Why: push the release branch",
				Created: at("10:20"), Expires: at("10:25"), Path: "/vault/request", From: "Terminal.app", State: "pending",
				Vault: &model.VaultAsk{Account: "github-openbox", Kind: model.VaultGitHub, Scope: "contents:write", Repos: []string{"example-co/example-workspace"},
					Minutes: 30, Purpose: "push the release branch", Session: "claude:4242", Agent: "claude", Repo: "example-workspace"}},
		},
		ProxyBase: "http://127.0.0.1:53817",
		ViaApp:    true,
	}}
}

func TestVaultStatusGolden(t *testing.T) {
	var out bytes.Buffer
	a := &app{stdout: &out, stderr: &bytes.Buffer{}}
	if code := a.vaultJSONOrText(true, vaultGoldenStatus(), nil); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	todayGolden(t, "vault/status.json.golden", out.String())
}

// What the app's mutating verbs print: one document each. Save and remove run the real verbs
// against a lane; answer and revoke carry a random id and a live grant, so theirs are built.
func TestVaultResultGoldens(t *testing.T) {
	startVaultLane(t)
	st := vaultGoldenStatus()
	in, _ := json.Marshal(vaultSaved{Account: st.Accounts[1], Material: map[string]string{"key": "sk-synthetic-not-a-key"}})
	code, out, errOut := runVaultCLI(t, string(in), "account", "save", "--json")
	if code != exitOK || strings.Contains(out, "sk-synthetic") {
		t.Fatalf("save: %d %s %s", code, out, errOut)
	}
	todayGolden(t, "vault/saved.json.golden", out)
	code, out, errOut = runVaultCLI(t, "", "account", "remove", "openai", "--json")
	if code != exitOK {
		t.Fatalf("remove: %d %s %s", code, out, errOut)
	}
	todayGolden(t, "vault/removed.json.golden", out)

	for name, doc := range map[string]any{
		"vault/answer.json.golden":  map[string]any{"schema_version": vaultSchemaVersion, "approval": st.Approvals[0], "grant": nil},
		"vault/revoked.json.golden": map[string]any{"schema_version": vaultSchemaVersion, "revoked": 1},
	} {
		var b bytes.Buffer
		a := &app{stdout: &b, stderr: &bytes.Buffer{}}
		if code := a.vaultJSONOrText(true, doc, nil); code != exitOK {
			t.Fatalf("%s: exit %d", name, code)
		}
		todayGolden(t, name, b.String())
	}
}

// The API templates, exactly as `openbox vault templates --json` prints them.
func TestVaultTemplatesGolden(t *testing.T) {
	var out bytes.Buffer
	if err := vaultTemplates(&out, true); err != nil {
		t.Fatal(err)
	}
	todayGolden(t, "vault/templates.json.golden", out.String())
}
