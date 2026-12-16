package muse

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const managedBundle = "../../../deployments/managed/muse/"

// The managed hooks file an org deploys and the handlers the elevated install
// merges into the managed lane are one contract: drift between them would
// leave a fleet governed differently from a machine OpenBox installed.
func TestManagedHooksFileMatchesWhatInstallWrites(t *testing.T) {
	raw, err := os.ReadFile(managedBundle + "hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	managed := strings.ReplaceAll(string(raw), "OPENBOX_BIN", testEngine)
	if strings.Contains(managed, "OPENBOX_BIN") {
		t.Fatal("placeholder survived")
	}
	if _, err := ValidateSettings([]byte(managed)); err != nil {
		t.Fatalf("the managed hooks file does not validate: %v", err)
	}
	doc, err := parseSettings([]byte(managed))
	if err != nil {
		t.Fatal(err)
	}
	if a := auditDoc(doc, ""); len(a.Problems()) != 0 || len(a.Owned) != ExpectedHandlers() {
		t.Errorf("the managed file is not a complete install: %d handlers, problems %v", len(a.Owned), a.Problems())
	}
	if !ManagedHooksInstalled([]byte(managed), "") {
		t.Error("the managed template does not read as OpenBox's managed install")
	}

	merged, err := MergeManagedHooks(nil, testEngine, "")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := parseSettings(merged)
	if err != nil {
		t.Fatal(err)
	}
	type key struct {
		event, command, successor string
		timeout                   int
	}
	shape := func(d settingsDoc) map[key]bool {
		out := map[key]bool{}
		for _, h := range d.Handlers {
			k := key{event: h.Event, command: h.Command, timeout: h.Timeout}
			if h.OnFailure != nil {
				k.successor = h.OnFailure.Command
			}
			out[k] = true
		}
		return out
	}
	got, want := shape(doc), shape(installed)
	for k := range want {
		if !got[k] {
			t.Errorf("init writes %+v, which the managed file lacks", k)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the managed file has %d handlers, init writes %d", len(got), len(want))
	}
}

func TestManagedPolicyIsJSONThatNamesItsOwnIntent(t *testing.T) {
	raw, err := os.ReadFile(managedBundle + "policy.json")
	if err != nil {
		t.Fatal(err)
	}
	// The shape muse 1.4.1's `config validate --plane policy` accepts: its
	// sections at the top level beside schema_version (a "settings" wrapper
	// belongs to the defaults plane and is refused here as unknown_member).
	var doc struct {
		SchemaVersion int `json:"schema_version"`
		Execution     struct {
			AllowUserApprovalOverride *bool `json:"allow_user_approval_override"`
		} `json:"execution"`
		Extensions struct {
			Hooks struct {
				AllowedSources []string `json:"allowed_sources"`
			} `json:"hooks"`
		} `json:"extensions"`
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("policy.json does not decode: %v", err)
	}
	if doc.SchemaVersion != 1 {
		t.Errorf("policy.json schema_version = %d, want 1", doc.SchemaVersion)
	}
	if doc.Settings != nil {
		t.Error("policy.json wraps its sections in settings, which the policy plane refuses")
	}
	if v := doc.Execution.AllowUserApprovalOverride; v == nil || *v {
		t.Error("policy.json must pin execution.allow_user_approval_override to false")
	}
	if strings.Contains(string(raw), "allowed_sources") {
		t.Errorf("policy.json sets extensions.hooks.allowed_sources = %v; OpenBox never shuts off the developer's own hooks",
			doc.Extensions.Hooks.AllowedSources)
	}
	if readme, err := os.ReadFile(managedBundle + "README-mdm.md"); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(readme), "muse config validate --plane policy --file policy.json") {
		t.Error("README-mdm.md does not tell the operator to validate the policy before deploying")
	}
	for _, credential := range []string{"KEY", "TOKEN", "SECRET"} {
		if strings.Contains(strings.ToUpper(string(raw)), credential) {
			t.Errorf("policy.json mentions %s; no credential belongs in a managed file", credential)
		}
	}
	if _, err := ValidateSettings(raw); err != nil {
		t.Errorf("policy.json is not a JSON object: %v", err)
	}
}
