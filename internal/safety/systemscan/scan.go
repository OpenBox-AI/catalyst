package systemscan

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

const panguardMaxSkillBytes = 1 << 20 // PanGuard skill manifest reader limit.

// Only compiled, embedded rules are shared. Each scan owns its reader,
// evaluation budget, context, and findings.
type bundledEngine struct {
	engine    *atr.Engine
	ruleCount int
}

func loadEngine(load func() (*atr.Corpus, error)) func() (bundledEngine, error) {
	return sync.OnceValues(func() (bundledEngine, error) {
		corpus, err := load()
		if err != nil {
			return bundledEngine{}, err
		}
		return bundledEngine{engine: atr.New(corpus, atr.Options{}), ruleCount: effectiveRuleCount(corpus)}, nil
	})
}

var (
	generalEngine = loadEngine(atr.LoadGeneralScan)
	manualEngine  = loadEngine(atr.LoadManual)
)

// Run discovers and evaluates supported artifacts with their bundled engines.
// An interrupted or incomplete evaluation returns a partial report.
func Run(ctx context.Context, src Sources, limits Limits, progress func(string)) (Result, error) {
	if !limits.valid() || src.Descriptors == nil {
		return Result{}, errors.New("invalid scan configuration")
	}
	ctx, cancel := context.WithTimeout(ctx, limits.Elapsed)
	defer cancel()
	if progress != nil {
		progress("discover")
	}
	general, err := generalEngine()
	if err != nil {
		return Result{}, err
	}
	reader := newSafeReader(ctx, limits)
	d, err := discover(reader, src)
	if err != nil {
		return Result{}, err
	}
	d.result.Corpus.Version = general.engine.Tag()
	d.result.Corpus.StructuralRules = src.StructuralRules
	d.result.Corpus.RuleCount = general.ruleCount
	var skillEngine *atr.Engine
	if slices.ContainsFunc(d.artifacts, func(a artifact) bool { return a.kind == Skill }) {
		manual, err := manualEngine()
		if err != nil {
			return Result{}, err
		}
		skillEngine = manual.engine
		d.result.Corpus.SkillVersion = manual.engine.Tag()
		d.result.Corpus.SkillRuleCount = manual.ruleCount
	}
	if progress != nil {
		progress("evaluate")
	}
	budget := atr.NewBudget(limits.Regexp2)
	ctx = atr.WithBudget(ctx, budget)
	for _, a := range d.artifacts {
		if a.kind == Skill {
			d.evaluate(ctx, skillEngine, budget, reader, src.StructuralScan, a)
		} else {
			d.evaluate(ctx, general.engine, budget, reader, nil, a)
		}
	}
	if src.StructuralScanRequested {
		d.auditProjectStructure(ctx, reader, src.StructuralScan)
	}
	d.result.Scope.BytesRead = reader.bytes
	if ctx.Err() != nil && !slices.ContainsFunc(d.result.Skips, func(s Skip) bool { return s.Reason == TimeBudget }) {
		loc := Location{Scope: "system", Label: "System scan"}
		d.skip(nil, "", loc, TimeBudget, "")
		if len(d.result.Skips) == limits.SkipDetails && d.result.Skips[len(d.result.Skips)-1].Reason != TimeBudget {
			// Preserve the deadline reason even when earlier omissions have
			// used the detail allowance. The displaced detail is now omitted.
			d.result.Skips[len(d.result.Skips)-1] = Skip{Location: loc, Reason: TimeBudget}
		}
	}
	d.result.Scope.Regexp2Exhausted = budget.Exceeded()
	d.result.ScannedAt = time.Now().UTC()
	d.result.setOutcome()
	return d.result, nil
}

func effectiveRuleCount(corpus *atr.Corpus) int {
	count := 0
	for _, rule := range corpus.Rules {
		if rule.Effective() {
			count++
		}
	}
	return count
}

func (d *discovery) evaluate(ctx context.Context, engine scanEngine, budget *atr.Budget, reader *SafeReader, structural StructuralScanner, a artifact) {
	if ctx.Err() != nil {
		d.unavailable(a.kind, a.locations, TimeBudget)
		return
	}
	if budget.Exceeded() {
		d.unavailable(a.kind, a.locations, EvaluatorUnavailable)
		return
	}
	matches, truncated, reason := evaluateSystemArtifact(ctx, engine, a, d.result.Scope.Limits)
	if truncated {
		d.result.Summary.Truncated++
		d.result.incomplete(a.kind)
		d.eachProvider(a.locations, func(p *ProviderState) { p.Truncated++ })
	}
	if reason != "" {
		d.unavailable(a.kind, a.locations, reason)
		return
	}
	d.result.Summary.Scanned++
	d.eachProvider(a.locations, func(p *ProviderState) { p.Scanned++ })
	unavailable := ctx.Err() != nil
	firstFinding := len(d.result.Findings)
	evidenceFor := evidenceBuilder(a)
	// Skill base64 and direct tool definitions can yield the same rule more
	// than once. A real match takes precedence over its unavailable verdict.
	hits := make(map[string]atr.Match)
	var skillFindings map[string]Severity
	if a.kind == Skill {
		skillFindings = make(map[string]Severity)
	}
	for _, match := range matches {
		unavailable = unavailable || match.Unavailable
		old, present := hits[match.RuleID]
		if !present || (old.Unavailable && !match.Unavailable) {
			hits[match.RuleID] = match
		}
	}
	for _, id := range sortedKeys(hits) {
		m := hits[id]
		if m.Unavailable {
			continue
		}
		meta := engine.Rule(id)
		if meta == nil {
			unavailable = true
			continue
		}
		severity := Severity(meta.Severity)
		if skillFindings != nil {
			severity = downgradeSkillRule(a.content, severity)
			skillFindings[meta.ID] = severity
		}
		if !d.recordFinding(Finding{
			Kind: a.kind, Locations: a.locations, RuleID: meta.ID, Title: meta.Title,
			Category: meta.Category, Severity: severity, Truncated: truncated || m.Truncated,
			Evidence: evidenceFor(m),
		}) {
			unavailable = true
		}
	}
	if skillFindings != nil && ctx.Err() == nil {
		d.recordSkillAudit(ctx, engine, reader, structural, a, skillFindings, truncated)
	}
	if unavailable || ctx.Err() != nil {
		for i := firstFinding; i < len(d.result.Findings); i++ {
			d.result.Findings[i].Unavailable = true
		}
		d.unavailable(a.kind, a.locations, EvaluatorUnavailable)
	}
}

func (d *discovery) recordSkillAudit(ctx context.Context, engine scanEngine, reader *SafeReader, structural StructuralScanner, a artifact, matched map[string]Severity, truncated bool) {
	if len(a.content) > panguardMaxSkillBytes {
		d.eachProvider(a.locations, func(p *ProviderState) { p.Skipped++ })
		d.skip(nil, Skill, a.locations[0], Oversize, "Skill manifest exceeds the PanGuard heuristic scan limit.")
		return
	}
	findings, multiplier := auditSkill(a)
	for _, finding := range findings {
		d.recordSkillFinding(finding, matched, truncated)
	}
	d.auditSkillBundles(ctx, engine, reader, structural, a, matched)
	d.result.recordSkillRisk(panguardRisk(matched, multiplier))
}

func (d *discovery) recordSkillFinding(f Finding, matched map[string]Severity, truncated bool) {
	if severityRank[f.Severity] > severityRank[matched[f.RuleID]] {
		matched[f.RuleID] = f.Severity
	}
	f.Truncated = f.Truncated || truncated
	d.recordFinding(f)
}

func (d *discovery) recordFinding(f Finding) bool {
	if !d.result.recordSeverity(f.Severity) {
		return false
	}
	d.result.Summary.Findings++
	if len(d.result.Findings) == d.result.Scope.Limits.FindingDetails {
		d.result.Summary.FindingsOmitted++
	} else {
		d.result.Findings = append(d.result.Findings, f)
	}
	return true
}

func (r *Result) recordSkillRisk(score int, level string) {
	if r.Summary.SkillRiskScore == nil || score > *r.Summary.SkillRiskScore {
		r.Summary.SkillRiskScore = &score
	}
	if skillRiskRank[level] > skillRiskRank[r.Summary.SkillRiskLevel] {
		r.Summary.SkillRiskLevel = level
	}
}

func (d *discovery) eachProvider(locations []Location, fn func(*ProviderState)) {
	for i := range d.result.Providers {
		p := &d.result.Providers[i]
		if slices.ContainsFunc(locations, func(l Location) bool { return l.Provider == p.Name }) {
			fn(p)
		}
	}
}

func (d *discovery) unavailable(kind ArtifactKind, locations []Location, reason SkipReason) {
	d.result.Summary.Unavailable++
	d.eachProvider(locations, func(p *ProviderState) {
		p.Unavailable++
		p.Skipped++
	})
	d.skip(nil, kind, locations[0], reason, "")
}
