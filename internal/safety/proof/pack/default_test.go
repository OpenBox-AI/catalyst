package pack

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func TestEmbeddedRuleContract(t *testing.T) {
	rp, err := LoadRulePack("")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("testdata/rule-ids.json")
	if err != nil {
		t.Fatal(err)
	}
	var mapping map[string]string
	if err := json.Unmarshal(b, &mapping); err != nil {
		t.Fatal(err)
	}
	inverse := make(map[string]string)
	for oldID, id := range mapping {
		if inverse[id] != "" {
			t.Fatal("duplicate rule", id)
		}
		inverse[id] = oldID
	}
	if len(inverse) != 288 || len(rp.RuleFiles) != 7 || rp.LocalPatterns == nil || rp.Suppressions == nil || rp.SensitiveTools == nil || len(rp.JudgeConfigs) != 0 {
		t.Fatal("unexpected built-in inventory")
	}
	for _, rf := range rp.RuleFiles {
		for _, rule := range rf.Rules {
			id := rule.ID
			old := inverse[id]
			if old == "" {
				t.Fatal("unexpected rule", id)
			}
			delete(inverse, id)
			if !strings.HasPrefix(id, "proof.") || rp.ValidatedPattern(rule.Pattern) == nil {
				t.Fatal("invalid rule", id)
			}
			if strings.HasPrefix(id, "proof.secret/") && !RecordOnly(id) {
				t.Error("secret rule escalates", id)
			}
			if strings.HasPrefix(id, "proof.enterprise/") {
				switch old {
				case "ENT-PASSPORT-US", "ENT-DL-CA", "ENT-MEDICAL-RECORD", "ENT-DOB-PATTERN", "ENT-NHS-NUMBER":
					if RecordOnly(id) {
						t.Error("nonoverlapping enterprise rule suppressed", id)
					}
				default:
					if !RecordOnly(id) {
						t.Error("overlapping enterprise rule escalates", id)
					}
				}
			}
			r := store.Record{V: store.RecordVersion, TS: time.Unix(1, 0), SessionRef: "pack", Provider: "other", RequestID: "0000000000000000", DedupeKey: store.DedupeKey("pack", id, ""), Safety: map[string]any{
				"finding_id": store.FindingID("pack", "hook", id, "", ""), "rule_id": id, "corpus_version": "builtin", "category": "proof", "severity": strings.ToLower(rule.Severity), "checkpoint": "tool_call", "mode": "monitor", "outcome": "watched", "truncated": false, "source": "hook",
			}}
			if err := r.Validate(); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		}
	}
	if len(inverse) != 0 {
		t.Fatal("missing rules", inverse)
	}
}
func BenchmarkLoadEmbeddedRulePack(b *testing.B) {
	for b.Loop() {
		if _, err := loadEmbeddedRulePack(); err != nil {
			b.Fatal(err)
		}
	}
}
