package constraints

import (
	"embed"
	"encoding/json"
	"io/fs"
	"path"
	"sort"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The records in eligibility/data determine whether the judged check may
// enforce (deny) or advise for a rule family, provider, model and effort.
//
// Safety rule: the effective verdict is min(record verdict, cap), ordered
// deterministic-only < advise < enforce. The cap is advise unless the
// record's labels are human-adjudicated (label_provenance ==
// "human-adjudicated"), and enforce when they are, so provenance only ever
// lowers a verdict: an agent-draft record never enforces, and an agent-draft
// deterministic-only record still skips the judge. A record applies only
// when the rule family, prompt, parser and retriever versions, provider,
// model and effort all match. An unmeasured selection or a version mismatch
// yields advise. A record whose judge answered UNSURE
// on more than half the cases, or whose retriever recalled nothing, is
// deterministic-only whatever its verdict says; an enforce verdict whose
// metrics miss the record's own enforce thresholds is advise.

//go:embed eligibility/data/*.json
var eligibilityData embed.FS

// Eligibility verdicts.
const (
	VerdictEnforce           = "enforce"
	VerdictAdvise            = "advise"
	VerdictDeterministicOnly = "deterministic-only"
)

// RuleFamilyComponentReuse is the judged reuse check's rule family.
const RuleFamilyComponentReuse = "component-reuse"

// The judge's prompt and parser versions, which the helper's Judge.swift
// also carries; an eligibility record measured under other versions does
// not apply.
const (
	JudgePromptVersion = "reuse-1"
	JudgeParserVersion = "strict-1"
)

// LabelHumanAdjudicated is the only label provenance that lets a record
// enforce.
const LabelHumanAdjudicated = "human-adjudicated"

// Eligibility reason codes.
const (
	EligNoRecord = "no_record"

	EligVersionMismatch = "version_mismatch"
	EligAgentDraft      = "labels_not_human_adjudicated"
	EligAllUnsure       = "all_unsure"
	EligZeroRecall      = "zero_recall"
	EligThresholdsUnmet = "thresholds_not_met"
	EligBadVerdict      = "unknown_verdict"
	EligRecordVerdict   = "record_verdict"
)

// Versions are the judge pipeline's versions a record must match.
type Versions struct {
	Prompt    string
	Parser    string
	Retriever string
}

// CurrentVersions are this build's versions.
func CurrentVersions() Versions {
	return Versions{Prompt: JudgePromptVersion, Parser: JudgeParserVersion, Retriever: RetrieverVersion}
}

// Eligibility is what Lookup decided: the verdict, the evidence file it
// read (empty when none applied) and why.
type Eligibility struct {
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence,omitempty"`
	Reason   string `json:"reason"`
}

// Enforces reports whether a judged finding may deny.
func (e Eligibility) Enforces() bool { return e.Verdict == VerdictEnforce }

// EligibilityRecord is one evidence file, the fields Lookup reads.
type EligibilityRecord struct {
	Provider         string                 `json:"provider"`
	Model            string                 `json:"model"`
	Effort           string                 `json:"effort"`
	SchemaVersion    int                    `json:"schema_version"`
	RuleFamily       string                 `json:"rule_family"`
	PromptVersion    string                 `json:"prompt_version"`
	ParserVersion    string                 `json:"parser_version"`
	RetrieverVersion string                 `json:"retriever_version"`
	ModelTier        string                 `json:"model_tier"`
	OSVersion        string                 `json:"os_version"`
	NCases           int                    `json:"n_cases"`
	Metrics          map[string]metricValue `json:"metrics"`
	Thresholds       eligibilityThresholds  `json:"thresholds"`
	Verdict          string                 `json:"verdict"`
	LabelProvenance  string                 `json:"label_provenance"`
}

type metricValue struct {
	Value  *float64 `json:"value"`
	CILow  *float64 `json:"ci_low"`
	CIHigh *float64 `json:"ci_high"`
}

type eligibilityThresholds struct {
	Enforce struct {
		FPRCIHighMax        *float64 `json:"fpr_ci_high_max"`
		UsefulCompletionMin *float64 `json:"useful_completion_min"`
		RecallAt5Min        *float64 `json:"recall_at_5_min"`
	} `json:"enforce"`
}

// namedRecord is a record and the file it came from.
type namedRecord struct {
	file string
	rec  EligibilityRecord
}

var (
	embeddedOnce    sync.Once
	embeddedRecords []namedRecord
)

// embedded parses the bundled records once. A file that does not parse is
// skipped (and logged): it cannot be evidence.
func embedded() []namedRecord {
	embeddedOnce.Do(func() {
		names, _ := fs.Glob(eligibilityData, "eligibility/data/*.json")
		sort.Strings(names)
		for _, n := range names {
			raw, err := eligibilityData.ReadFile(n)
			if err != nil {
				continue
			}
			var r EligibilityRecord
			if err := json.Unmarshal(raw, &r); err != nil {
				logf("eligibility record %s does not parse, ignored: %v", path.Base(n), err)
				continue
			}
			embeddedRecords = append(embeddedRecords, namedRecord{path.Base(n), r})
		}
	})
	return embeddedRecords
}

// ForSelection uses only evidence measured with this complete inference selection.
func ForSelection(family string, selection lms.Selection, versions Versions) Eligibility {
	return lookupIn(embedded(), family, selection, versions)
}
func lookupIn(recs []namedRecord, family string, selection lms.Selection, v Versions) Eligibility {
	result := Eligibility{Verdict: VerdictAdvise, Reason: EligNoRecord}
	if selection.Provider == "" || selection.Model == "" || selection.Effort == "" {
		return result
	}
	for _, match := range recs {
		rec := match.rec
		if rec.RuleFamily != family || rec.Provider != selection.Provider || rec.Model != selection.Model || rec.Effort != selection.Effort {
			continue
		}
		if rec.PromptVersion != v.Prompt || rec.ParserVersion != v.Parser || rec.RetrieverVersion != v.Retriever {
			result.Evidence = match.file
			result.Reason = EligVersionMismatch
			continue
		}
		e := recordVerdict(rec, match.file)
		if rec.LabelProvenance != LabelHumanAdjudicated && verdictRank(e.Verdict) > verdictRank(VerdictAdvise) {
			return Eligibility{Verdict: VerdictAdvise, Evidence: match.file, Reason: EligAgentDraft}
		}
		return e
	}
	return result
}

// verdictRank orders verdicts deterministic-only < advise < enforce; an
// unknown verdict ranks as advise.
func verdictRank(v string) int {
	switch v {
	case VerdictDeterministicOnly:
		return 0
	case VerdictEnforce:
		return 2
	}
	return 1
}

// recordVerdict is what a matching record supports before the provenance
// cap: deterministic-only when its judge was mostly UNSURE or its
// retriever recalled nothing, advise when an enforce verdict misses the
// record's own thresholds, else the record's verdict.
func recordVerdict(rec EligibilityRecord, file string) Eligibility {
	if u := rec.metric("unsure_rate"); u != nil && *u > 0.5 {
		return Eligibility{Verdict: VerdictDeterministicOnly, Evidence: file, Reason: EligAllUnsure}
	}
	if r := rec.metric("retrieval_recall_at_5"); r == nil || *r == 0 {
		return Eligibility{Verdict: VerdictDeterministicOnly, Evidence: file, Reason: EligZeroRecall}
	}
	switch rec.Verdict {
	case VerdictEnforce:
		if !rec.meetsEnforce() {
			return Eligibility{Verdict: VerdictAdvise, Evidence: file, Reason: EligThresholdsUnmet}
		}
		return Eligibility{Verdict: VerdictEnforce, Evidence: file, Reason: EligRecordVerdict}
	case VerdictAdvise, VerdictDeterministicOnly:
		return Eligibility{Verdict: rec.Verdict, Evidence: file, Reason: EligRecordVerdict}
	}
	return Eligibility{Verdict: VerdictAdvise, Evidence: file, Reason: EligBadVerdict}
}

func (r EligibilityRecord) metric(name string) *float64 {
	m, ok := r.Metrics[name]
	if !ok {
		return nil
	}
	return m.Value
}

// meetsEnforce re-checks an enforce verdict against the record's own
// thresholds: the FPR upper bound, useful completion and recall@5. A
// missing number fails.
func (r EligibilityRecord) meetsEnforce() bool {
	t := r.Thresholds.Enforce
	fpr, ok := r.Metrics["fpr"]
	if !ok || fpr.CIHigh == nil || t.FPRCIHighMax == nil || *fpr.CIHigh > *t.FPRCIHighMax {
		return false
	}
	useful := r.metric("useful_completion_rate")
	if useful == nil || t.UsefulCompletionMin == nil || *useful < *t.UsefulCompletionMin {
		return false
	}
	recall := r.metric("retrieval_recall_at_5")
	return recall != nil && t.RecallAt5Min != nil && *recall >= *t.RecallAt5Min
}
