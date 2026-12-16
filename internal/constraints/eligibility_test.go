package constraints

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

var testSelection = lms.BuiltinPair(lms.Codex)

// humanEnforce is the test-only fixture: a human-adjudicated enforce
// record for m3plus on 27.0. It is not a measurement.
func humanEnforce(t *testing.T) EligibilityRecord {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "eligibility", "component-reuse-m3plus-27.0-human-enforce.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r EligibilityRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	r.Provider, r.Model, r.Effort = testSelection.Provider, testSelection.Model, testSelection.Effort
	return r
}

func one(r EligibilityRecord) []namedRecord { return []namedRecord{{"fixture.json", r}} }

func setMetric(r *EligibilityRecord, name string, v float64) {
	m := map[string]metricValue{}
	for k, x := range r.Metrics {
		m[k] = x
	}
	m[name] = metricValue{Value: &v, CILow: &v, CIHigh: &v}
	r.Metrics = m
}

func TestEligibilityEmbeddedRecords(t *testing.T) {
	files, err := fs.Glob(eligibilityData, "eligibility/data/*.json")
	if err != nil {
		t.Fatal(err)
	}
	records := embedded()
	if len(files) == 0 || len(records) != len(files) {
		t.Fatalf("%d of %d embedded eligibility records parsed", len(records), len(files))
	}
	// The committed evidence never enforces: its labels are an agent's draft.
	for _, r := range records {
		if e := ForSelection(r.rec.RuleFamily, testSelection, CurrentVersions()); e.Enforces() {
			t.Errorf("%s enforces: %+v", r.file, e)
		}
	}
}

func TestEligibility_VersionMismatchAdvises(t *testing.T) {
	rec := humanEnforce(t)
	if e := lookupIn(one(rec), RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Verdict != VerdictEnforce {
		t.Fatalf("matching human-adjudicated record: %+v", e)
	}
	for name, v := range map[string]Versions{
		"retriever": {JudgePromptVersion, JudgeParserVersion, "lex-1"},
		"prompt":    {"reuse-0", JudgeParserVersion, RetrieverVersion},
		"parser":    {JudgePromptVersion, "strict-0", RetrieverVersion},
	} {
		if e := lookupIn(one(rec), RuleFamilyComponentReuse, testSelection, v); e.Verdict != VerdictAdvise || e.Reason != EligVersionMismatch {
			t.Errorf("%s mismatch: %+v", name, e)
		}
	}
	if e := lookupIn(one(rec), RuleFamilyComponentReuse, lms.Selection{Provider: testSelection.Provider, Model: testSelection.Model, Effort: "high"}, CurrentVersions()); e.Verdict != VerdictAdvise {
		t.Errorf("another effort: %+v", e)
	}
}

func TestEligibility_UnmeasuredTierAdvises(t *testing.T) {
	rec := humanEnforce(t)
	for _, tier := range []string{"m1", "m2", ""} {
		if e := lookupIn(one(rec), RuleFamilyComponentReuse, lms.Selection{Provider: testSelection.Provider, Model: tier, Effort: testSelection.Effort}, CurrentVersions()); e.Verdict != VerdictAdvise || e.Evidence != "" {
			t.Errorf("tier %q: %+v", tier, e)
		}
	}
	if e := lookupIn(nil, RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Verdict != VerdictAdvise || e.Reason != EligNoRecord {
		t.Errorf("no evidence: %+v", e)
	}
}

func TestEligibility_AllUnsureFails(t *testing.T) {
	rec := humanEnforce(t)
	setMetric(&rec, "unsure_rate", 0.6)
	if e := lookupIn(one(rec), RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Verdict != VerdictDeterministicOnly || e.Reason != EligAllUnsure {
		t.Fatalf("an all-UNSURE judge: %+v", e)
	}
}

func TestEligibility_ZeroRecallFails(t *testing.T) {
	rec := humanEnforce(t)
	setMetric(&rec, "retrieval_recall_at_5", 0)
	if e := lookupIn(one(rec), RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Verdict != VerdictDeterministicOnly || e.Reason != EligZeroRecall {
		t.Fatalf("a zero-recall retriever: %+v", e)
	}
}

// Provenance only lowers a verdict: agent-draft caps at advise, and an
// agent-draft deterministic-only record still skips the judge.
func TestEligibilityProvenanceCapsVerdict(t *testing.T) {
	rec := humanEnforce(t)
	rec.LabelProvenance = "agent-draft"
	if e := lookupIn(one(rec), RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Verdict != VerdictAdvise || e.Reason != EligAgentDraft {
		t.Errorf("agent-draft enforce: %+v", e)
	}
	rec.Verdict = VerdictDeterministicOnly
	if e := lookupIn(one(rec), RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Verdict != VerdictDeterministicOnly {
		t.Errorf("agent-draft deterministic-only: %+v", e)
	}
	rec = humanEnforce(t)
	setMetric(&rec, "fpr", 0.2)
	if e := lookupIn(one(rec), RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Verdict != VerdictAdvise || e.Reason != EligThresholdsUnmet {
		t.Errorf("enforce over its own FPR threshold: %+v", e)
	}
	if got := ForSelection(RuleFamilyComponentReuse, lms.Selection{Provider: lms.Codex, Model: "gpt-6-luna", Effort: "low"}, CurrentVersions()); got.Verdict == VerdictEnforce {
		t.Fatal("historical Apple evidence authorized a hosted model")
	}
}
