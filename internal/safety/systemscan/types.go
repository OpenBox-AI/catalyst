// Package systemscan implements the bounded, one-shot scan of supported agent artifacts.
package systemscan

import (
	"errors"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

type ArtifactKind string
type EvaluatorKind string
type Severity string

const (
	HookCommand       ArtifactKind = "hook-command"
	MCPLaunchCommand  ArtifactKind = "mcp-launch-command"
	Instruction       ArtifactKind = "instruction"
	Skill             ArtifactKind = "skill"
	MCPToolDefinition ArtifactKind = "mcp-tool-definition"
	ProjectSource     ArtifactKind = "project-source"

	ToolCall         EvaluatorKind = "tool-call"
	InventorySkill   EvaluatorKind = "inventory-skill"
	AIRequestInput   EvaluatorKind = "ai-request-input"
	ToolDefinition   EvaluatorKind = "tool-definition"
	StructuralSource EvaluatorKind = "structural-source"

	Critical Severity = "critical"
	High     Severity = "high"
	Medium   Severity = "medium"
	Low      Severity = "low"
	Info     Severity = "info"
)

var severityRank = map[Severity]int{Info: 1, Low: 2, Medium: 3, High: 4, Critical: 5}

func (kind ArtifactKind) evaluator() EvaluatorKind {
	switch kind {
	case HookCommand, MCPLaunchCommand:
		return ToolCall
	case Skill:
		return InventorySkill
	case Instruction:
		return AIRequestInput
	case MCPToolDefinition:
		return ToolDefinition
	case ProjectSource:
		return StructuralSource
	}
	return ""
}

// ArtifactDescriptor names an exact file or a directory of direct skill
// children. Path is emitted only as bounded local finding evidence. Label and Scope are adapter-owned constants.
// Parse marks a structured provider config eligible for final-file link handling.
type ArtifactDescriptor struct {
	Path, Scope, Label string
	Kind               ArtifactKind
	SkillRoot          bool
	// Folder makes Path a folder: every file in it and its folders with this extension is read.
	Folder string
	// Text marks a document that Parse also reads settings from: it is read like an instruction
	// file, with its size limit and without following a link.
	Text     bool
	Evidence bool
	// Shared marks another agent's own location, which this one reads as well: it
	// says nothing about whether this agent is installed, and is read only when it is.
	Shared   bool
	Parse    func([]byte) ([]Projection, error)
	OwnsHook func(string) bool
}

// Projection is private input to evaluation. Gap contains a fixed reason code
// supplied by the adapter. Root can attribute a projected local MCP config to
// an already-known project directory.
type Projection struct {
	Kind     ArtifactKind
	Text     string
	Gap      string
	Root     string
	Selector string
}

type SkipReason string

const (
	Absent                     SkipReason = "absent"
	UnsupportedSurface         SkipReason = "unsupported_surface"
	Permission                 SkipReason = "permission"
	Malformed                  SkipReason = "malformed"
	Oversize                   SkipReason = "oversize"
	InvalidText                SkipReason = "invalid_text"
	Symlink                    SkipReason = "symlink"
	SpecialFile                SkipReason = "special_file"
	Raced                      SkipReason = "vanished_or_raced"
	ArtifactBudget             SkipReason = "artifact_budget"
	RootBudget                 SkipReason = "root_budget"
	EntryBudget                SkipReason = "entry_budget"
	ByteBudget                 SkipReason = "byte_budget"
	TimeBudget                 SkipReason = "time_budget"
	EvaluatorUnavailable       SkipReason = "evaluator_unavailable"
	SkillDeepScanUnavailable   SkipReason = "skill_deep_scan_unavailable"
	ProjectDeepScanUnavailable SkipReason = "project_deep_scan_unavailable"
	DefinitionUnavailable      SkipReason = "stored_definition_unavailable"
	ReadFailed                 SkipReason = "read_failed"
)

type Location struct {
	Path               string        `json:"path,omitempty"`
	Selector           string        `json:"selector,omitempty"`
	DetailsUnavailable bool          `json:"details_unavailable,omitempty"`
	Provider           provider.Name `json:"provider"`
	Scope              string        `json:"scope"`
	Label              string        `json:"label"`
	RootOrdinal        int           `json:"root_ordinal,omitempty"`
}

type artifact struct {
	kind      ArtifactKind
	locations []Location
	content   string
	truncated bool
}

type ProviderState struct {
	Name            provider.Name `json:"name"`
	Installed       bool          `json:"installed"`
	Governed        bool          `json:"governed"`
	EvidenceUnknown bool          `json:"evidence_unknown"`
	ProviderCoverage
}

type ProviderCoverage struct {
	Discovered  int `json:"discovered"`
	Scanned     int `json:"scanned"`
	Skipped     int `json:"skipped"`
	Unavailable int `json:"unavailable"`
	// Truncated counts this provider's artifacts read only in part (a size limit), as
	// Summary.Truncated does for all of them.
	Truncated int `json:"truncated"`
}

type Skip struct {
	Location
	Reason SkipReason `json:"reason"`
	Detail string     `json:"detail,omitempty"`
}

// Uncovered is a surface the scan never reads, whatever is on this device. It
// says what a complete scan does not claim; it is not something that was missed.
type Uncovered struct {
	Provider provider.Name `json:"provider"`
	Surface  string        `json:"surface"`
}

// Evidence is a representative match, never a complete source file.
type Evidence struct {
	Excerpt   string `json:"excerpt,omitempty"`
	Mapping   string `json:"mapping"`
	Line      int    `json:"line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	Redacted  bool   `json:"redacted"`
	Truncated bool   `json:"truncated"`
}

type Finding struct {
	Evidence    *Evidence    `json:"evidence,omitempty"`
	Kind        ArtifactKind `json:"kind"`
	Locations   []Location   `json:"locations"`
	RuleID      string       `json:"rule_id"`
	Title       string       `json:"title"`
	Category    string       `json:"category"`
	Severity    Severity     `json:"severity"`
	Truncated   bool         `json:"truncated"`
	Unavailable bool         `json:"unavailable"`
}

type Summary struct {
	Discovered        int              `json:"discovered"`
	Scanned           int              `json:"scanned"`
	Skipped           int              `json:"skipped"`
	Truncated         int              `json:"truncated"`
	Unavailable       int              `json:"unavailable"`
	Findings          int              `json:"findings"`
	FindingsOmitted   int              `json:"findings_omitted"`
	SkipsOmitted      int              `json:"skips_omitted"`
	StringsTruncated  int              `json:"strings_truncated"`
	SeverityCounts    map[Severity]int `json:"severity_counts"`
	SkillRiskScore    *int             `json:"skill_risk_score,omitempty"`
	SkillRiskLevel    string           `json:"skill_risk_level,omitempty"`
	MaxSeverity       Severity         `json:"max_severity,omitempty"`
	UnknownSeverities int              `json:"unknown_severities,omitempty"`
}

type Scope struct {
	Limits           Limits `json:"limits"`
	Coverage         string `json:"coverage"`
	KnownRoots       int    `json:"known_roots"`
	RootsOmitted     int    `json:"roots_omitted"`
	BytesRead        int64  `json:"bytes_read"`
	Regexp2Exhausted bool   `json:"regexp2_exhausted"`
}

type Corpus struct {
	Version         string           `json:"version"`
	RuleCount       int              `json:"rule_count"`
	SkillVersion    string           `json:"skill_version,omitempty"`
	SkillRuleCount  int              `json:"skill_rule_count,omitempty"`
	StructuralRules *StructuralRules `json:"structural_rules,omitempty"`
}

type StructuralRules struct {
	SecurityAuditSHA256 string `json:"security_audit_sha256"`
	SecretsSHA256       string `json:"secrets_sha256"`
}

// CheckerAdvice reports an optional model review of existing findings.
type CheckerAdvice struct {
	Provider provider.Name `json:"provider"`
	Status   string        `json:"status"`
	Reviewed int           `json:"reviewed,omitempty"`
}

type Result struct {
	// Run orders this device's scans by when they started, so a reader can tell
	// the newer of two results that share a scanned_at, in Unix microseconds. Omitted by a CLI that does not number runs.
	Run       uint64          `json:"run,omitempty"`
	Outcome   string          `json:"outcome"`
	ScannedAt time.Time       `json:"scanned_at"`
	Corpus    Corpus          `json:"corpus"`
	Scope     Scope           `json:"scope"`
	Providers []ProviderState `json:"providers"`
	Summary   Summary         `json:"summary"`
	Findings  []Finding       `json:"findings"`
	Skips     []Skip          `json:"skips"`
	// NotCovered lists the fixed limits of the scan for each agent found.
	NotCovered []Uncovered `json:"not_covered"`
	// IncompleteKinds are the kinds of artifact that something was skipped,
	// shortened or left unevaluated in. An omission that can touch any kind lists them all.
	IncompleteKinds []ArtifactKind  `json:"incomplete_kinds"`
	CheckerAdvice   []CheckerAdvice `json:"checker_advice,omitempty"`
}

// incomplete records that something of a kind was left out; "" is every kind.
func (r *Result) incomplete(kind ArtifactKind) {
	kinds := []ArtifactKind{kind}
	if kind == "" {
		kinds = []ArtifactKind{HookCommand, Instruction, MCPLaunchCommand, MCPToolDefinition, ProjectSource, Skill}
	}
	for _, k := range kinds {
		if i, found := slices.BinarySearch(r.IncompleteKinds, k); !found {
			r.IncompleteKinds = slices.Insert(r.IncompleteKinds, i, k)
		}
	}
}

func (r *Result) setOutcome() {
	s := r.Summary
	if s.FindingsOmitted+s.UnknownSeverities+r.Scope.RootsOmitted > 0 || r.Scope.Regexp2Exhausted {
		r.incomplete("")
	}
	r.Outcome, r.Scope.Coverage = "complete", "none"
	if s.Scanned > 0 {
		r.Scope.Coverage = "complete"
	}
	if s.Skipped+s.Truncated+s.Unavailable+s.FindingsOmitted+s.SkipsOmitted+s.StringsTruncated+s.UnknownSeverities > 0 ||
		r.Scope.RootsOmitted > 0 || r.Scope.Regexp2Exhausted {
		r.Outcome, r.Scope.Coverage = "partial", "partial"
	}
}

func (r *Result) recordSeverity(severity Severity) bool {
	rank, ok := severityRank[severity]
	if !ok {
		r.Summary.UnknownSeverities++
		return false
	}
	if r.Summary.SeverityCounts == nil {
		r.Summary.SeverityCounts = map[Severity]int{}
	}
	r.Summary.SeverityCounts[severity]++
	if severityRank[r.Summary.MaxSeverity] < rank {
		r.Summary.MaxSeverity = severity
	}
	return true
}

func (r *Result) ensureSeveritySummary() error {
	if r.Summary.SeverityCounts == nil {
		r.Summary.SeverityCounts = map[Severity]int{}
	}
	count := 0
	maxSeverity := Severity("")
	for severity, n := range r.Summary.SeverityCounts {
		if _, ok := severityRank[severity]; !ok || n < 0 {
			return errors.New("invalid severity summary")
		}
		count += n
		if n > 0 && severityRank[severity] > severityRank[maxSeverity] {
			maxSeverity = severity
		}
	}
	if count == 0 && r.Summary.Findings > 0 {
		if r.Summary.FindingsOmitted > 0 {
			return errors.New("cannot reconstruct severity summary after finding details were omitted")
		}
		for _, finding := range r.Findings {
			if !r.recordSeverity(finding.Severity) {
				return errors.New("unknown scan finding severity")
			}
		}
		return nil
	}
	if count != r.Summary.Findings {
		return errors.New("severity summary does not match finding count")
	}
	if r.Summary.MaxSeverity != maxSeverity {
		return errors.New("maximum severity does not match severity counts")
	}
	return nil
}
