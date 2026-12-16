//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// A Team Vault the plan lacks sends a hosted organization to its billing page, in the
// document the Vault page reads and in the text; a self-hosted one gets no link, only
// its administrator.
func TestVaultStatusNamesWhereToGetTheTeamPlan(t *testing.T) {
	hostedURL := devconfig.PlanUpgradeURL(devconfig.DefaultBackendURL)
	for _, tc := range []struct {
		backend string
		url     string
		advice  string
	}{
		{devconfig.DefaultBackendURL, hostedURL, hostedURL},
		{"https://openbox.internal.example.com", "", "Ask your OpenBox administrator to enable the Team plan"},
	} {
		t.Setenv(devconfig.EnvBackendURL, tc.backend)
		st := vaultlane.StatusResp{Team: "needs_plan"}
		raw, err := json.Marshal(newVaultStatusDoc(st))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Team       string  `json:"team"`
			UpgradeURL *string `json:"upgrade_url"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if doc.Team != "needs_plan" || (tc.url == "") != (doc.UpgradeURL == nil) || (doc.UpgradeURL != nil && *doc.UpgradeURL != tc.url) {
			t.Errorf("%s: %s", tc.backend, raw)
		}
		var text bytes.Buffer
		printVaultStatus(&text, &st)
		if !strings.Contains(text.String(), tc.advice) || (tc.url == "" && strings.Contains(text.String(), hostedURL)) {
			t.Errorf("%s: %s", tc.backend, text.String())
		}
	}
	// A connected Team Vault carries no link.
	t.Setenv(devconfig.EnvBackendURL, devconfig.DefaultBackendURL)
	if doc := newVaultStatusDoc(vaultlane.StatusResp{Team: "connected"}); doc.UpgradeURL != "" {
		t.Errorf("connected, yet linked: %q", doc.UpgradeURL)
	}
}
