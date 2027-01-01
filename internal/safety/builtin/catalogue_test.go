package builtin

import (
	"slices"
	"testing"
)

func TestCatalogueContainsPrivacyMetadata(t *testing.T) {
	cat, err := Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"secret_in_prompt/github_token", "secret_in_tool_call/entropy", "personal_data/iban"} {
		r, ok := cat.Rule(id)
		if !ok || r.Check == "" || r.Title == "" {
			t.Errorf("privacy rule %s has incomplete metadata: %+v", id, r)
		}
	}
	if _, ok := cat.Check("dangerous_commands"); ok {
		t.Fatal("an old threat check is still in the settings catalogue")
	}
}

// presetTable lists the relaxed, recommended and lockdown defaults of every
// security check: Relaxed turns the noisy checks off, Recommended warns on
// everything and Lockdown blocks everything.
var presetTable = map[string][3]string{
	"secret_in_prompt":        {"monitor", "monitor", "enforce"},
	"secret_in_tool_call":     {"monitor", "monitor", "enforce"},
	"secret_in_tool_result":   {"off", "monitor", "enforce"},
	"personal_data":           {"off", "monitor", "enforce"},
	CheckPersonalDataTransfer: {"monitor", "monitor", "enforce"},
	CheckOrgBlockList:         {"monitor", "monitor", "enforce"},
	CheckThreatInPrompt:       {"monitor", "monitor", "enforce"},
	CheckThreatInToolCall:     {"monitor", "monitor", "enforce"},
	CheckThreatInToolResult:   {"monitor", "monitor", "enforce"},
	CheckSelfProtection:       {"monitor", "monitor", "enforce"},
	CheckProxySecretHold:      {"off", "monitor", "enforce"},
	// The optional packs stay off until someone selects them.
	"clear_harm":                 {"monitor", "monitor", "enforce"},
	"cloud_production":           {"off", "off", "off"},
	"database_destruction":       {"off", "off", "off"},
	"infrastructure_destruction": {"off", "off", "off"},
	"kubernetes_production":      {"off", "off", "off"},
}

// A fresh install uses Recommended, which must block nothing.
func TestCatalogue_RecommendedBlocksNothing(t *testing.T) {
	cat, err := Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cat.Checks {
		want := "monitor"
		if slices.Contains(Optional, c.ID) {
			want = "off"
		}
		if got := cat.Default(c.ID, "recommended"); got != want {
			t.Errorf("%s recommended = %q, want %s", c.ID, got, want)
		}
		if c.Title == "" || c.Description == "" {
			t.Errorf("%s needs a title and description for the Settings row", c.ID)
		}
	}
}

func TestCatalogue_PresetDefaults(t *testing.T) {
	cat, err := Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	if len(presetTable) != len(cat.Checks) {
		t.Fatalf("table has %d checks, catalogue %d", len(presetTable), len(cat.Checks))
	}
	for id, want := range presetTable {
		for i, preset := range []string{"relaxed", "recommended", "lockdown"} {
			if got := cat.Default(id, preset); got != want[i] {
				t.Errorf("%s %s: got %q, want %q", id, preset, got, want[i])
			}
		}
	}
	orig, err := ParseCatalogue([]byte(`{"version":1,"checks":[{"id":"x","checkpoint":"tool_call","modes":{"relaxed":"off","recommended":"enforce","lockdown":"enforce"}}]}`))
	if err != nil || orig.Default("x", "recommended") != "enforce" {
		t.Errorf("ParseCatalogue: %v %+v", err, orig)
	}
	if _, err := ParseCatalogue([]byte(`{"checks":[{"id":"x","modes":{"relaxed":"sometimes"}}]}`)); err == nil {
		t.Error("an invalid mode must be rejected")
	}
	if got := cat.Default("dangerous_commands", "custom"); got != "" {
		t.Errorf("an unknown preset has no default, got %q", got)
	}
	if got := cat.Default("no_such_check", "recommended"); got != "" {
		t.Errorf("an unknown check has no default, got %q", got)
	}
}

// Personal mode warns where a preset says Block. The clear harms are the
// exception: they block there unless the preset is Relaxed.
func TestCatalogue_PersonalDefaults(t *testing.T) {
	cat, err := Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	for id, presets := range presetTable {
		for i, preset := range []string{"relaxed", "recommended", "lockdown"} {
			want := presets[i]
			switch {
			case id == CheckClearHarm && preset != "relaxed":
				want = "enforce"
			case want == "enforce":
				want = "monitor"
			}
			if got := cat.PersonalDefault(id, preset); got != want {
				t.Errorf("%s %s in Personal mode = %q, want %s", id, preset, got, want)
			}
		}
	}
}
