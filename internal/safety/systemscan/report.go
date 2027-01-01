package systemscan

import (
	"cmp"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// Finalize bounds the exact newline-terminated machine document. Detail
// rows may be omitted, but their counts and the partial outcome survive.
func Finalize(r *Result) ([]byte, error) {
	if !r.Scope.Limits.valid() {
		return nil, errors.New("invalid scan report limits")
	}
	if r.Findings == nil {
		r.Findings = []Finding{}
	}
	if r.Skips == nil {
		r.Skips = []Skip{}
	}
	if r.NotCovered == nil {
		r.NotCovered = []Uncovered{}
	}
	if r.IncompleteKinds == nil {
		r.IncompleteKinds = []ArtifactKind{}
	}
	if r.Providers == nil {
		r.Providers = []ProviderState{}
	}
	if err := r.ensureSeveritySummary(); err != nil {
		return nil, err
	}
	if err := r.prepareDetails(); err != nil {
		return nil, err
	}
	r.setOutcome()
	if err := validateResult(r); err != nil {
		return nil, err
	}

	// Measure a bounded prefix of the detail arrays before assembling the
	// complete object so repeated attribution lists cannot inflate a single
	// temporary document well beyond its transport allowance.
	remaining := r.Scope.Limits.ReportBytes
	for i, row := range r.Findings {
		b, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		if len(b)+1 > remaining {
			r.dropFindings(i)
			break
		}
		remaining -= len(b) + 1
	}
	for i, row := range r.Skips {
		b, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		if len(b)+1 > remaining {
			r.dropSkips(i)
			break
		}
		remaining -= len(b) + 1
	}
	for {
		r.setOutcome()
		line, err := machine.DocumentLine(r)
		if err != nil || len(line) <= r.Scope.Limits.ReportBytes {
			return line, err
		}
		switch {
		case len(r.Skips) > 0:
			r.dropSkips(len(r.Skips) - 1)
		case len(r.Findings) > 0:
			r.dropFindings(len(r.Findings) - 1)
		default:
			return nil, errors.New("scan summary exceeds report limit")
		}
	}
}

func (r *Result) dropFindings(keep int) {
	r.Summary.FindingsOmitted += len(r.Findings) - keep
	clear(r.Findings[keep:])
	r.Findings = r.Findings[:keep]
}

func (r *Result) dropSkips(keep int) {
	r.Summary.SkipsOmitted += len(r.Skips) - keep
	clear(r.Skips[keep:])
	r.Skips = r.Skips[:keep]
}

func limitString(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	n := limit - len("…")
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…", true
}

func (r *Result) prepareDetails() error {
	bound := func(s *string, n int) {
		var truncated bool
		*s, truncated = limitString(*s, n)
		if truncated {
			r.Summary.StringsTruncated++
		}
	}
	location := func(l *Location) bool {
		if l.Label == "" || filepath.IsAbs(l.Label) || strings.HasPrefix(l.Label, `\`) ||
			(len(l.Label) > 1 && l.Label[1] == ':') || strings.Contains(l.Label, "../") ||
			strings.ContainsFunc(l.Label, unicode.IsControl) || l.RootOrdinal < 0 || l.RootOrdinal > r.Scope.KnownRoots {
			return false
		}
		if l.Path != "" {
			path, hidden := localPath(l.Path)
			l.Path = path
			l.DetailsUnavailable = l.DetailsUnavailable || hidden
		}
		l.Selector = localText(l.Selector, maxLabelBytes)
		bound(&l.Label, maxLabelBytes)
		switch l.Scope {
		case "user", "managed", "project", "inventory", "provider", "system":
			return true
		}
		return false
	}
	bound(&r.Corpus.Version, maxCodeBytes)
	bound(&r.Corpus.SkillVersion, maxCodeBytes)
	for i := range r.Findings {
		f := &r.Findings[i]
		if f.Kind.evaluator() == "" || len(f.Locations) == 0 || f.RuleID == "" || f.Title == "" {
			return errors.New("invalid scan finding")
		}
		if f.Evidence != nil {
			e := f.Evidence
			if e.Mapping != "source" && e.Mapping != "extracted" && e.Mapping != "normalized" && e.Mapping != "unavailable" {
				return errors.New("invalid evidence mapping")
			}
			if (e.Mapping == "source" && (e.Line < 1 || e.EndLine < e.Line)) || (e.Mapping != "source" && (e.Line != 0 || e.EndLine != 0)) {
				return errors.New("invalid evidence lines")
			}
			redacted, _, changed := evidenceRedactor().RedactText(e.Excerpt)
			clean, truncated := limitString(displayText(redacted), maxExcerptBytes)
			e.Truncated = e.Truncated || truncated
			e.Redacted = e.Redacted || changed
			e.Excerpt = clean
		}
		// Findings on the same artifact share their attributions.
		for j := range f.Locations {
			loc := &f.Locations[j]
			validProvider := slices.Contains(provider.Supported(), string(loc.Provider))
			if f.Kind == ProjectSource {
				validProvider = loc.Provider == "" && loc.Scope == "project" && loc.RootOrdinal > 0
			}
			if !location(loc) || !validProvider {
				return errors.New("invalid scan finding location")
			}
		}
		slices.SortFunc(f.Locations, compareLocation)
		bound(&f.RuleID, maxCodeBytes)
		bound(&f.Title, maxDetailBytes)
		bound(&f.Category, maxCodeBytes)
		if _, ok := severityRank[f.Severity]; !ok {
			return errors.New("unknown scan finding severity")
		}
	}
	for i := range r.Skips {
		s := &r.Skips[i]
		if !location(&s.Location) || s.Reason == "" || (s.Provider != "" && !slices.Contains(provider.Supported(), string(s.Provider))) {
			return errors.New("invalid scan omission")
		}
		reason := string(s.Reason)
		bound(&reason, maxCodeBytes)
		s.Reason = SkipReason(reason)
		bound(&s.Detail, maxDetailBytes)
	}
	slices.SortStableFunc(r.Findings, func(a, b Finding) int {
		return cmp.Or(compareLocation(a.Locations[0], b.Locations[0]), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.RuleID, b.RuleID))
	})
	slices.SortStableFunc(r.Skips, func(a, b Skip) int {
		return cmp.Or(compareLocation(a.Location, b.Location), cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.Detail, b.Detail))
	})
	slices.SortFunc(r.NotCovered, func(a, b Uncovered) int {
		return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Surface, b.Surface))
	})
	r.dropFindings(min(len(r.Findings), r.Scope.Limits.FindingDetails))
	r.dropSkips(min(len(r.Skips), r.Scope.Limits.SkipDetails))
	return nil
}

func compareLocation(a, b Location) int {
	return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.RootOrdinal, b.RootOrdinal), cmp.Compare(a.Label, b.Label), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Selector, b.Selector))
}

func validateResult(r *Result) error {
	s := r.Summary
	if r.Corpus.Version == "" || r.Corpus.RuleCount <= 0 || r.ScannedAt.IsZero() ||
		r.Scope.KnownRoots < 0 || r.Scope.KnownRoots > r.Scope.Limits.Roots || r.Scope.RootsOmitted < 0 ||
		r.Scope.BytesRead < 0 || r.Scope.BytesRead > r.Scope.Limits.TotalBytes ||
		s.Discovered < 0 || s.Scanned < 0 || s.Scanned > s.Discovered || s.Truncated < 0 || s.Truncated > s.Discovered ||
		s.Unavailable < 0 || s.StringsTruncated < 0 || s.FindingsOmitted < 0 || s.SkipsOmitted < 0 ||
		s.Findings != len(r.Findings)+s.FindingsOmitted || s.Skipped != len(r.Skips)+s.SkipsOmitted || s.UnknownSeverities < 0 {
		return errors.New("invalid scan report summary")
	}
	if (s.SkillRiskScore == nil && s.SkillRiskLevel != "") ||
		(s.SkillRiskScore != nil && (*s.SkillRiskScore < 0 || *s.SkillRiskScore > 100 || skillRiskRank[s.SkillRiskLevel] == 0)) {
		return errors.New("invalid skill risk summary")
	}
	var previous provider.Name
	for _, p := range r.Providers {
		if !slices.Contains(provider.Supported(), string(p.Name)) || p.Name <= previous ||
			p.Discovered < 0 || p.Scanned < 0 || p.Scanned > p.Discovered || p.Skipped < 0 || p.Unavailable < 0 || p.Truncated < 0 {
			return errors.New("invalid scan provider summary")
		}
		previous = p.Name
	}
	for _, gap := range r.NotCovered {
		if !slices.ContainsFunc(r.Providers, func(p ProviderState) bool { return p.Name == gap.Provider }) ||
			gap.Surface == "" || len(gap.Surface) > maxCodeBytes {
			return errors.New("invalid scan coverage limit")
		}
	}
	previous = ""
	for _, advice := range r.CheckerAdvice {
		if !slices.ContainsFunc(r.Providers, func(p ProviderState) bool { return p.Name == advice.Provider }) || advice.Provider <= previous {
			return errors.New("invalid scan checker attribution")
		}
		switch advice.Status {
		case "review_recommended", "no_additional_concern":
			if advice.Reviewed < 1 || advice.Reviewed > 8 {
				return errors.New("invalid checker review count")
			}
		case "unavailable", "no_eligible_evidence":
			if advice.Reviewed != 0 {
				return errors.New("invalid checker review count")
			}
		default:
			return errors.New("invalid scan checker status")
		}
		previous = advice.Provider
	}
	return nil
}
