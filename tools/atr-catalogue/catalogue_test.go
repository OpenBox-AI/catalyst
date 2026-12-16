package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	atrcorpus "github.com/openbox-ai/openbox-shift-left/third_party/atr"
)

// The vendored corpus, relative to this package.
const (
	pinnedRules  = "../../third_party/atr/rules"
	pinnedTag    = "../../third_party/atr/TAG"
	pinnedSource = "../../third_party/atr/SOURCE"
)

func pinnedOptions() Options {
	return Options{RulesDir: pinnedRules, TagFile: pinnedTag, SourceFile: pinnedSource, LanesFile: "../../internal/safety/atr/lanes_v4.3.1.json"}
}

func decode(t *testing.T, b []byte) Catalogue {
	t.Helper()
	var c Catalogue
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatalf("decode catalogue: %v", err)
	}
	return c
}

// TestCatalogue_CountsAtPinnedTag: the pinned tag has 844 rules, 836 of them
// effective (neither draft nor deprecated) and 8 inert, the counts ATR's own
// stats.json publishes.
func TestCatalogue_CountsAtPinnedTag(t *testing.T) {
	b, err := Generate(pinnedOptions())
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	c := decode(t, b)
	if c.Tag != "v4.3.1" || c.Commit != "2930afc985d6faec0c16fdf09427d76ad3201472" {
		t.Errorf("tag/commit = %q/%q", c.Tag, c.Commit)
	}
	if atrcorpus.Tag != c.Tag || atrcorpus.Commit != c.Commit {
		t.Errorf("atrcorpus pins %s@%s but TAG/SOURCE say %s@%s", atrcorpus.Tag, atrcorpus.Commit, c.Tag, c.Commit)
	}
	embedded, err := atrcorpus.FS.ReadFile("rules.json")
	if err != nil || !bytes.Equal(embedded, b) {
		t.Errorf("the embedded rules.json is not the catalogue this corpus generates (err %v); regenerate it", err)
	}
	effective, inert := 0, 0
	for _, r := range c.Rules {
		if r.Effective {
			effective++
		} else {
			inert++
		}
		if r.Lane != laneRE2 && r.Lane != laneRegexp2 {
			t.Errorf("%s: lane %q", r.ID, r.Lane)
		}
		if len(r.PatternHash) != 64 {
			t.Errorf("%s: pattern_hash %q", r.ID, r.PatternHash)
		}
		if !strings.HasPrefix(r.File, "rules/") {
			t.Errorf("%s: file %q is not an embed path under rules/", r.ID, r.File)
		}
	}
	if len(c.Rules) != 844 || effective != 836 || inert != 8 {
		t.Errorf("rules/effective/inert = %d/%d/%d, want 844/836/8", len(c.Rules), effective, inert)
	}
}

// TestCatalogue_Deterministic: two runs produce identical bytes, so a re-run
// over an unchanged corpus is a no-op diff.
func TestCatalogue_Deterministic(t *testing.T) {
	a, err := Generate(pinnedOptions())
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	b, err := Generate(pinnedOptions())
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("two runs over the same corpus differ")
	}
	if !bytes.HasSuffix(a, []byte("}\n")) {
		t.Error("output does not end in a single trailing newline")
	}
	c := decode(t, a)
	for i := 1; i < len(c.Rules); i++ {
		if c.Rules[i-1].ID >= c.Rules[i].ID {
			t.Fatalf("rules not sorted by id at %d: %s, %s", i, c.Rules[i-1].ID, c.Rules[i].ID)
		}
	}
}

const ruleTemplate = `title: Test rule
id: %s
status: experimental
maturity: test
severity: high
references:
  owasp_llm: ["LLM01:2025"]
  owasp_agentic: []
  mitre_atlas: ["AML.T0051 - LLM Prompt Injection"]
tags:
  category: prompt-injection
  subcategory: probe
  scan_target: llm_io
agent_source:
  type: llm_io
detection:
  conditions:
    - field: content
      operator: regex
      value: '%s'
  condition: any
`

func writeRule(t *testing.T, dir, name, id, pattern string) {
	t.Helper()
	p := filepath.Join(dir, "rules", "prompt-injection", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(strings.Replace(ruleTemplate, "%s", id, 1), "%s", pattern, 1)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tmpCorpus(t *testing.T) (string, Options) {
	t.Helper()
	dir := t.TempDir()
	tag := filepath.Join(dir, "TAG")
	src := filepath.Join(dir, "SOURCE")
	if err := os.WriteFile(tag, []byte("v0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("url=x\ntag=v0.0.1\ncommit=0123456789abcdef0123456789abcdef01234567\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, Options{RulesDir: filepath.Join(dir, "rules"), TagFile: tag, SourceFile: src}
}

// TestCatalogue_RejectsDuplicateID: two files claiming one id is a corpus
// defect, never resolved by picking one.
func TestCatalogue_RejectsDuplicateID(t *testing.T) {
	dir, opts := tmpCorpus(t)
	writeRule(t, dir, "a.yaml", "ATR-2026-00001", "(?i)ignore previous")
	writeRule(t, dir, "b.yaml", "ATR-2026-00001", "(?i)disregard prior")
	_, err := Generate(opts)
	if err == nil || !strings.Contains(err.Error(), "duplicate id ATR-2026-00001") {
		t.Fatalf("Generate = %v, want a duplicate id error", err)
	}
}

// TestCatalogue_LanesFileOverridesProbe: without a lanes file the lane is the
// provisional Go regexp probe; with one, the measured lane, eligibility and
// engine gap replace it, and a lanes file that does not cover the corpus is
// refused.
func TestCatalogue_LanesFileOverridesProbe(t *testing.T) {
	dir, opts := tmpCorpus(t)
	writeRule(t, dir, "a.yaml", "ATR-2026-00001", "(?i)ignore previous")
	writeRule(t, dir, "b.yaml", "ATR-2026-00002", "(?i)ignore(?!d) previous")

	c := decode(t, must(t, opts))
	if c.Rules[0].Lane != laneRE2 || !c.Rules[0].SyncEligible || c.Rules[0].EngineGap {
		t.Errorf("probe: RE2-compatible rule = %+v", c.Rules[0])
	}
	if c.Rules[1].Lane != laneRegexp2 || c.Rules[1].SyncEligible {
		t.Errorf("probe: lookahead rule = %+v", c.Rules[1])
	}

	lanes := filepath.Join(dir, "lanes.json")
	write := func(s string) {
		if err := os.WriteFile(lanes, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"tag":"v0.0.1","rules":{
		"ATR-2026-00001":{"lane":"re2","options":"","engine_gap":false,"promotable":true,"sync_eligible":false},
		"ATR-2026-00002":{"lane":"regexp2","options":"IgnoreCase","engine_gap":true,"promotable":false,"sync_eligible":false}}}`)
	opts.LanesFile = lanes
	c = decode(t, must(t, opts))
	if c.Rules[0].Lane != laneRE2 || c.Rules[0].SyncEligible {
		t.Errorf("lanes: rule 1 = %+v, want sync_eligible false from the lanes file", c.Rules[0])
	}
	if c.Rules[1].Lane != laneRegexp2 || !c.Rules[1].EngineGap {
		t.Errorf("lanes: rule 2 = %+v, want engine_gap true from the lanes file", c.Rules[1])
	}

	write(`{"tag":"v0.0.1","rules":{"ATR-2026-00001":{"lane":"re2","engine_gap":false,"sync_eligible":true}}}`)
	if _, err := Generate(opts); err == nil || !strings.Contains(err.Error(), "ATR-2026-00002") {
		t.Errorf("a lanes file missing a rule: err = %v, want it named", err)
	}
	write(`{"tag":"v9.9.9","rules":{}}`)
	if _, err := Generate(opts); err == nil || !strings.Contains(err.Error(), "tag") {
		t.Errorf("a lanes file for another tag: err = %v, want a tag mismatch", err)
	}
}

func must(t *testing.T, opts Options) []byte {
	t.Helper()
	b, err := Generate(opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return b
}
