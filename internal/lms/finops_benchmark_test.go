package lms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type finopsBenchmarkCase struct {
	ID                     string        `json:"id"`
	Group                  string        `json:"group"`
	Eligible               bool          `json:"eligible"`
	Payload                FinopsPayload `json:"payload"`
	ExpectedType           string        `json:"expected_type"`
	ExpectedContinuationID string        `json:"expected_continuation_id"`
	ExpectedBoundary       string        `json:"expected_boundary"`
	Rationale              string        `json:"rationale"`
}

type finopsBenchmarkFixture struct {
	Version int                   `json:"version"`
	Purpose string                `json:"purpose"`
	Scoring map[string]string     `json:"scoring"`
	Cases   []finopsBenchmarkCase `json:"cases"`
}

type finopsBenchmarkOutcome struct {
	Case       finopsBenchmarkCase `json:"case"`
	Output     *FinopsResult       `json:"validated_output,omitempty"`
	Error      string              `json:"error,omitempty"`
	DurationMS int64               `json:"duration_ms"`
	Attempts   []InvocationEvent   `json:"attempts"`
}

type finopsBenchmarkRatio struct {
	Numerator   int     `json:"numerator"`
	Denominator int     `json:"denominator"`
	Ratio       float64 `json:"ratio"`
}

func (r *finopsBenchmarkRatio) finish() {
	if r.Denominator > 0 {
		r.Ratio = float64(r.Numerator) / float64(r.Denominator)
	}
}

type finopsBenchmarkTypeScore struct {
	Precision finopsBenchmarkRatio `json:"precision"`
	Coverage  finopsBenchmarkRatio `json:"coverage"`
}

type finopsBenchmarkScore struct {
	Cases                  int                                  `json:"cases"`
	Errors                 int                                  `json:"errors"`
	Abstentions            int                                  `json:"abstentions"`
	PrimaryPrecision       finopsBenchmarkRatio                 `json:"primary_precision"`
	EligibleCoverage       finopsBenchmarkRatio                 `json:"eligible_coverage"`
	BoundaryProxyPrecision finopsBenchmarkRatio                 `json:"boundary_proxy_precision"`
	LinkPrecision          finopsBenchmarkRatio                 `json:"link_precision"`
	FalseLinks             int                                  `json:"false_links"`
	CorrectContinuations   int                                  `json:"correct_continuations"`
	CorrectTaskChanges     int                                  `json:"correct_task_changes"`
	Types                  map[string]*finopsBenchmarkTypeScore `json:"per_type"`
	AttemptStarts          int                                  `json:"attempt_starts"`
	AttemptFinishes        int                                  `json:"attempt_finishes"`
	KnownUsageAttempts     int                                  `json:"known_usage_attempts"`
	UnknownUsageAttempts   int                                  `json:"unknown_usage_attempts"`
	KnownCostAttempts      int                                  `json:"known_cost_attempts"`
	UnknownCostAttempts    int                                  `json:"unknown_cost_attempts"`
	AttemptIdentityValid   bool                                 `json:"attempt_identity_valid"`
	Passed                 bool                                 `json:"passed"`
}

func scoreFinopsBenchmark(outcomes []finopsBenchmarkOutcome) finopsBenchmarkScore {
	s := finopsBenchmarkScore{Cases: len(outcomes), Types: map[string]*finopsBenchmarkTypeScore{}, AttemptIdentityValid: true}
	typeScore := func(name string) *finopsBenchmarkTypeScore {
		if s.Types[name] == nil {
			s.Types[name] = &finopsBenchmarkTypeScore{}
		}
		return s.Types[name]
	}
	for _, out := range outcomes {
		c := out.Case
		if c.Eligible {
			s.EligibleCoverage.Denominator++
			typeScore(c.ExpectedType).Coverage.Denominator++
		}
		starts := map[string]InvocationEvent{}
		finished := map[string]bool{}
		for _, event := range out.Attempts {
			if event.Phase == "start" {
				s.AttemptStarts++
				if _, exists := starts[event.AttemptID]; exists || event.AttemptID == "" || event.RequestID == "" || event.Attempt < 1 || event.Attempt > FinopsMaxAttempts {
					s.AttemptIdentityValid = false
				}
				starts[event.AttemptID] = event
			} else if event.Phase == "finish" {
				s.AttemptFinishes++
				start, exists := starts[event.AttemptID]
				if !exists || finished[event.AttemptID] || start.Identity != event.Identity || start.RequestID != event.RequestID || start.Attempt != event.Attempt {
					s.AttemptIdentityValid = false
				}
				finished[event.AttemptID] = true
				if event.UsageKnown {
					s.KnownUsageAttempts++
				} else {
					s.UnknownUsageAttempts++
				}
				if event.Invocation.Cost != nil {
					s.KnownCostAttempts++
				} else {
					s.UnknownCostAttempts++
				}
			} else {
				s.AttemptIdentityValid = false
			}
		}
		if len(starts) > FinopsMaxAttempts {
			s.AttemptIdentityValid = false
		}
		for id := range starts {
			if !finished[id] {
				s.UnknownUsageAttempts++
				s.UnknownCostAttempts++
				s.AttemptIdentityValid = false
			}
		}
		if out.Error != "" || out.Output == nil {
			s.Errors++
			continue
		}
		r := *out.Output
		if r.Type == "unknown" {
			s.Abstentions++
			continue
		}
		s.PrimaryPrecision.Denominator++
		typeScore(r.Type).Precision.Denominator++
		correctType := r.Type == c.ExpectedType
		if correctType {
			s.PrimaryPrecision.Numerator++
			typeScore(r.Type).Precision.Numerator++
		}
		if c.Eligible {
			s.EligibleCoverage.Numerator++
			typeScore(c.ExpectedType).Coverage.Numerator++
		}
		if r.ContinuationID != "" {
			s.LinkPrecision.Denominator++
			if r.ContinuationID == c.ExpectedContinuationID {
				s.LinkPrecision.Numerator++
			} else {
				s.FalseLinks++
			}
		}
		if c.ExpectedBoundary != "" {
			s.BoundaryProxyPrecision.Denominator++
			correctBoundary := r.ContinuationID == c.ExpectedContinuationID
			if c.ExpectedBoundary == "new" {
				correctBoundary = correctBoundary && strings.TrimSpace(r.Title) != "" && r.Title != c.Payload.CurrentTitle
			}
			if correctBoundary {
				s.BoundaryProxyPrecision.Numerator++
				if correctType && c.Group == "continuation" {
					s.CorrectContinuations++
				}
				if correctType && c.Group == "task_change" {
					s.CorrectTaskChanges++
				}
			}
		}
	}
	for _, r := range []*finopsBenchmarkRatio{&s.PrimaryPrecision, &s.EligibleCoverage, &s.BoundaryProxyPrecision, &s.LinkPrecision} {
		r.finish()
	}
	for _, ts := range s.Types {
		ts.Precision.finish()
		ts.Coverage.finish()
	}
	s.Passed = s.Cases == 80 && s.PrimaryPrecision.Denominator > 0 && s.PrimaryPrecision.Ratio >= 0.9 && s.EligibleCoverage.Ratio >= 0.7 && s.BoundaryProxyPrecision.Denominator > 0 && s.BoundaryProxyPrecision.Ratio >= 0.9 && s.LinkPrecision.Denominator > 0 && s.LinkPrecision.Ratio >= 0.9 && s.CorrectContinuations >= 6 && s.CorrectTaskChanges >= 6 && s.AttemptIdentityValid
	return s
}

func loadFinopsBenchmark(t *testing.T) (finopsBenchmarkFixture, []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "finops-heldout-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture finopsBenchmarkFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture, raw
}

func TestFinopsBenchmarkFixture(t *testing.T) {
	f, _ := loadFinopsBenchmark(t)
	groups, types := map[string]int{}, map[string]int{}
	ids := map[string]bool{}
	correctFirst := 0
	for _, c := range f.Cases {
		if ids[c.ID] {
			t.Fatal("duplicate case")
		}
		ids[c.ID] = true
		groups[c.Group]++
		if c.Group == "type" {
			types[c.ExpectedType]++
		}
		if _, err := Prepare(OpFinops, c.Payload); err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		for _, id := range c.Payload.EvidenceIDs {
			if uuid.Validate(id) != nil {
				t.Fatalf("model-visible evidence ID must be opaque: %s", c.ID)
			}
		}
		for _, candidate := range c.Payload.Candidates {
			if uuid.Validate(candidate.ID) != nil {
				t.Fatalf("model-visible candidate ID must be opaque: %s", c.ID)
			}
		}
		if c.Group == "continuation" && c.Payload.Candidates[0].ID == c.ExpectedContinuationID {
			correctFirst++
		}
	}
	if len(f.Cases) != 80 || groups["type"] != 56 || groups["ambiguous"] != 8 || groups["task_change"] != 8 || groups["continuation"] != 8 || correctFirst != 4 {
		t.Fatalf("distribution=%v first-candidate=%d", groups, correctFirst)
	}
	for _, typ := range []string{"feature", "bugfix", "docs", "style", "refactor", "test", "other"} {
		if types[typ] != 8 {
			t.Fatalf("%s=%d", typ, types[typ])
		}
	}
}

func TestFinopsBenchmarkScoring(t *testing.T) {
	f, _ := loadFinopsBenchmark(t)
	var outcomes []finopsBenchmarkOutcome
	for _, c := range f.Cases {
		outcomes = append(outcomes, finopsBenchmarkOutcome{Case: c, Output: &FinopsResult{Type: "unknown"}})
	}
	if scoreFinopsBenchmark(outcomes).Passed {
		t.Fatal("zero non-abstained denominator passed")
	}
	for i := range outcomes {
		c := outcomes[i].Case
		outcomes[i].Output = &FinopsResult{Type: c.ExpectedType, Title: "New task", ContinuationID: c.ExpectedContinuationID}
	}
	s := scoreFinopsBenchmark(outcomes)
	if !s.Passed || s.PrimaryPrecision.Numerator != 72 || s.EligibleCoverage.Denominator != 72 || s.LinkPrecision.Denominator != 8 || s.CorrectTaskChanges != 8 || s.CorrectContinuations != 8 {
		t.Fatalf("correct labels mis-scored: %+v", s)
	}
	for i := range outcomes {
		if outcomes[i].Case.Group == "task_change" {
			outcomes[i].Output.ContinuationID = outcomes[i].Case.Payload.Candidates[0].ID
		}
	}
	s = scoreFinopsBenchmark(outcomes)
	if s.Passed || s.FalseLinks != 8 || s.CorrectTaskChanges != 0 {
		t.Fatalf("false links passed: %+v", s)
	}
}

type finopsBenchmarkReport struct {
	Version            int                      `json:"version"`
	Started            time.Time                `json:"started"`
	Finished           time.Time                `json:"finished"`
	Selection          Selection                `json:"selection"`
	ProviderCLIVersion string                   `json:"provider_cli_version"`
	GoVersion          string                   `json:"go_version"`
	OS                 string                   `json:"os"`
	Arch               string                   `json:"arch"`
	CPUs               int                      `json:"cpus"`
	Timezone           string                   `json:"timezone"`
	Commit             string                   `json:"commit"`
	BinarySHA256       string                   `json:"binary_sha256"`
	FixtureSHA256      string                   `json:"fixture_sha256"`
	PromptSHA256       string                   `json:"prompt_sha256"`
	SchemaSHA256       string                   `json:"schema_sha256"`
	OperationVersion   int                      `json:"operation_version"`
	Scoring            map[string]string        `json:"scoring"`
	Outcomes           []finopsBenchmarkOutcome `json:"outcomes"`
	Score              finopsBenchmarkScore     `json:"score"`
}

func finopsBenchmarkHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// TestFinopsLiveSemanticBenchmark is opt-in because it sends the reviewed
// synthetic cases through configured providers. It never runs in ordinary CI.
// OPENBOX_FINOPS_LIVE_BENCHMARK=codex|claude-code|both
// OPENBOX_FINOPS_BENCHMARK_FIXTURE_SHA256=<independently reviewed frozen hash>
// OPENBOX_FINOPS_BENCHMARK_REPORT_DIR=<absolute evidence directory>
// go test ./internal/lms -run '^TestFinopsLiveSemanticBenchmark$' -count=1 -timeout=50m -v
func TestFinopsLiveSemanticBenchmark(t *testing.T) {
	provider := os.Getenv("OPENBOX_FINOPS_LIVE_BENCHMARK")
	if provider == "" {
		t.Skip("explicit live benchmark opt-in required")
	}
	providers := []string{provider}
	if provider == "both" {
		providers = []string{Codex, Claude}
	}
	for _, p := range providers {
		if p != Codex && p != Claude {
			t.Fatal("invalid benchmark provider")
		}
	}
	fixture, raw := loadFinopsBenchmark(t)
	fixtureHash := finopsBenchmarkHash(raw)
	if os.Getenv("OPENBOX_FINOPS_BENCHMARK_FIXTURE_SHA256") != fixtureHash {
		t.Fatal("reviewed fixture hash does not match")
	}
	dir := os.Getenv("OPENBOX_FINOPS_BENCHMARK_REPORT_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("absolute report directory required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range providers {
		t.Run(p, func(t *testing.T) { runFinopsLiveBenchmark(t, p, dir, fixtureHash, fixture) })
	}
}

func runFinopsLiveBenchmark(t *testing.T, provider, dir, fixtureHash string, fixture finopsBenchmarkFixture) {
	t.Helper()
	cfg, err := LoadInference()
	if err != nil {
		t.Fatal(err)
	}
	selection := cfg.ProviderPair(provider)
	if selection.Provider != provider || selection.Reason != "" {
		t.Fatalf("provider unavailable: %+v", selection)
	}
	versionCmd, err := binary(provider)
	if err != nil {
		t.Fatal(err)
	}
	versionCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	version, versionErr := exec.CommandContext(versionCtx, versionCmd, "--version").Output()
	cancel()
	if versionErr != nil {
		version = []byte("unavailable")
	}
	commit, _ := exec.Command("git", "rev-parse", "HEAD").Output()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	_, err = io.Copy(h, file)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	report := finopsBenchmarkReport{Version: 1, Started: time.Now().UTC(), Selection: selection, ProviderCLIVersion: strings.TrimSpace(string(version)), GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Timezone: time.Now().Location().String(), Commit: strings.TrimSpace(string(commit)), BinarySHA256: hex.EncodeToString(h.Sum(nil)), FixtureSHA256: fixtureHash, PromptSHA256: finopsBenchmarkHash(resource("finops_classify.txt")), SchemaSHA256: finopsBenchmarkHash(resource("finops_classify.json")), OperationVersion: FinopsVersion, Scoring: fixture.Scoring}
	runID := uuid.NewString()
	base := filepath.Join(dir, "semantic-"+provider+"-"+report.Started.Format("20060102T150405Z"))
	journal, err := os.OpenFile(base+"-attempts.jsonl", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	client := Client{Selection: selection}
	for _, c := range fixture.Cases {
		out := finopsBenchmarkOutcome{Case: c}
		identity := InvocationIdentity{Epoch: runID, JobID: uuid.NewString(), Revision: 1}
		ctx := WithInvocationObserver(t.Context(), identity, func(e InvocationEvent) error {
			data, err := json.Marshal(e)
			if err != nil {
				return err
			}
			if _, err = journal.Write(append(data, '\n')); err != nil {
				return err
			}
			if err = journal.Sync(); err != nil {
				return err
			}
			out.Attempts = append(out.Attempts, e)
			return nil
		})
		// Case labels stay in the report, never in the model payload or identity.
		session := Session{Provider: provider, AgentID: "finops-benchmark", SessionID: uuid.NewString(), CheckoutKey: CheckoutKey("synthetic-finops-benchmark"), PromptRevision: 1}
		start := time.Now()
		result, err := client.ClassifyFinops(ctx, session, c.Payload)
		out.DurationMS = time.Since(start).Milliseconds()
		if err != nil {
			out.Error = invocationCode(err)
		} else {
			out.Output = &result
		}
		report.Outcomes = append(report.Outcomes, out)
		report.Score = scoreFinopsBenchmark(report.Outcomes)
		report.Finished = time.Now().UTC()
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := writeFile0600(base+".json", append(data, '\n')); err != nil {
			t.Fatal(err)
		}
		t.Logf("case=%s completed=%d/80 ms=%d error=%s", c.ID, len(report.Outcomes), out.DurationMS, out.Error)
	}
	t.Logf("report=%s.json type=%d/%d coverage=%d/%d boundary_proxy=%d/%d links=%d/%d continuation=%d/8 change=%d/8 attempts=%d known_usage=%d unknown_usage=%d", base, report.Score.PrimaryPrecision.Numerator, report.Score.PrimaryPrecision.Denominator, report.Score.EligibleCoverage.Numerator, report.Score.EligibleCoverage.Denominator, report.Score.BoundaryProxyPrecision.Numerator, report.Score.BoundaryProxyPrecision.Denominator, report.Score.LinkPrecision.Numerator, report.Score.LinkPrecision.Denominator, report.Score.CorrectContinuations, report.Score.CorrectTaskChanges, report.Score.AttemptStarts, report.Score.KnownUsageAttempts, report.Score.UnknownUsageAttempts)
	if !report.Score.Passed {
		t.Error(fmt.Sprintf("semantic release gate failed; evidence retained at %s.json", base))
	}
}
