package decision

import (
	"math/rand/v2"
	"regexp/syntax"
	"sort"
	"testing"

	"github.com/zricethezav/gitleaks/v8/config"
	glregexp "github.com/zricethezav/gitleaks/v8/regexp"
)

// sampledAnchor is a second, independent reading of a rule's format anchor:
// it draws matches of the rule's secret at random from the regexp's own
// syntax, marking which characters came from a fixed literal and which from
// a class, and returns the shortest longest-literal-run over the draws. An
// optional part, a repeat that may be empty, or an alternation's weakest
// branch shows up in some draw, so a rule whose secret can be written with
// no fixed run gets a small number here whatever gitleaksFormat says.
func sampledAnchor(t *testing.T, r config.Rule, draws int) int {
	t.Helper()
	if r.Regex == nil {
		return 0
	}
	re, err := syntax.Parse(r.Regex.String(), syntax.Perl)
	if err != nil {
		t.Fatalf("%s: %v", r.RuleID, err)
	}
	var secrets []*syntax.Regexp
	var walk func(*syntax.Regexp)
	walk = func(n *syntax.Regexp) {
		if n.Op == syntax.OpCapture && (r.SecretGroup == 0 || n.Cap == r.SecretGroup) {
			secrets = append(secrets, n)
		}
		for _, s := range n.Sub {
			walk(s)
		}
	}
	walk(re)
	if len(secrets) == 0 {
		if r.SecretGroup > 0 {
			return 0
		}
		secrets = []*syntax.Regexp{re}
	}
	rng := rand.New(rand.NewPCG(1, uint64(len(r.RuleID))))
	weakest := -1
	for _, s := range secrets {
		for i := 0; i < draws; i++ {
			var fixed []bool
			drawFixed(rng, s, &fixed)
			run, best := 0, 0
			for _, f := range fixed {
				if f {
					run++
					best = max(best, run)
				} else {
					run = 0
				}
			}
			if weakest < 0 || best < weakest {
				weakest = best
			}
		}
	}
	return weakest
}

// drawFixed appends one random match of n, one entry per character: true
// for a character a literal fixed, false for one a class chose.
func drawFixed(rng *rand.Rand, n *syntax.Regexp, out *[]bool) {
	repeat := func(lo, hi int) {
		if hi < 0 {
			hi = lo + 3
		}
		for k := lo + rng.IntN(hi-lo+1); k > 0; k-- {
			drawFixed(rng, n.Sub[0], out)
		}
	}
	switch n.Op {
	case syntax.OpLiteral:
		for range n.Rune {
			*out = append(*out, true)
		}
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		*out = append(*out, false)
	case syntax.OpCapture:
		drawFixed(rng, n.Sub[0], out)
	case syntax.OpConcat:
		for _, s := range n.Sub {
			drawFixed(rng, s, out)
		}
	case syntax.OpAlternate:
		drawFixed(rng, n.Sub[rng.IntN(len(n.Sub))], out)
	case syntax.OpStar:
		repeat(0, -1)
	case syntax.OpPlus:
		repeat(1, -1)
	case syntax.OpQuest:
		repeat(0, 1)
	case syntax.OpRepeat:
		repeat(n.Min, n.Max)
	}
}

// TestGitleaksProvenRulesCarryAFormatAnchor walks the loaded gitleaks
// config: a rule graded proven, so able to block an outbound call and
// rewrite a file, must report secrets that carry a fixed run of characters
// in every match. A rule told apart only by a keyword before the value, its
// character set, its length or its entropy fails here if anything grades it
// proven, and a gitleaks upgrade that adds one is checked the same way.
func TestGitleaksProvenRulesCarryAFormatAnchor(t *testing.T) {
	d := gitleaksDetector()
	if d == nil {
		t.Fatal("gitleaks detector did not construct")
	}
	ids := make([]string, 0, len(d.Config.Rules))
	for id := range d.Config.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var proven, inferred int
	for _, id := range ids {
		r := d.Config.Rules[id]
		if CategoryGrade(id) != GradeProven {
			inferred++
			continue
		}
		proven++
		if got := sampledAnchor(t, r, 256); got < minFormatAnchor {
			t.Errorf("%s is graded proven, but a match of its secret can carry a fixed run of only %d characters "+
				"(entropy %.1f, %d keywords): a rule without a format anchor may not block", id, got, r.Entropy, len(r.Keywords))
		}
	}
	t.Logf("gitleaks rules: %d proven, %d inferred", proven, inferred)
	if proven == 0 || inferred == 0 {
		t.Fatalf("every rule graded alike (%d proven, %d inferred): the reading is broken", proven, inferred)
	}
	// The config's generic rule is the one the Figma report hit.
	generic := "generic-api" + "-key"
	if _, ok := d.Config.Rules[generic]; !ok {
		t.Fatalf("the gitleaks config no longer carries %s; re-pin this check on its generic rule", generic)
	}
	if g := CategoryGrade(generic); g != GradeInferred {
		t.Errorf("CategoryGrade(%s) = %s, want inferred", generic, g)
	}
}

// TestGitleaksFormatReadsTheSecret pins gitleaksFormat on synthetic rules
// shaped like gitleaks' own: a keyword, an assignment and a random value is
// generic whatever its entropy; the same value behind a provider prefix is
// a format; a capture group that may be empty proves nothing.
func TestGitleaksFormatReadsTheSecret(t *testing.T) {
	for _, c := range []struct {
		name, re string
		group    int
		want     bool
	}{
		{"keyword then value", `(?i)[\w.-]{0,50}?(?:tok` + `en|auth)(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|:)[\s'"]{0,5}([a-z0-9]{32})`, 0, false},
		{"keyword then uuid", `(?i)(?:vendor)[\s:=]+([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`, 0, false},
		{"prefix", `\b(vnd_[a-z0-9]{32})\b`, 0, true},
		{"prefix, no group", `\bvnd_[a-z0-9]{32}\b`, 0, true},
		{"one prefix in each branch", `\b((?:VNDA|VNDB)[A-Z0-9]{16})\b`, 0, true},
		{"a branch without a prefix", `\b((?:VNDA|[A-Z]{4})[A-Z0-9]{16})\b`, 0, false},
		{"optional prefix", `\b((?:vnd_)?[a-z0-9]{32})\b`, 0, false},
		{"named group without a prefix", `(vnd_)([a-z0-9]{32})`, 2, false},
		{"named group with a prefix", `(?i)(?:vendor).{0,5}(vnd_[a-z0-9]{32})`, 1, true},
		{"one-character separator", `([0-9]{6}:[a-z]{20})`, 0, false},
	} {
		r := config.Rule{RuleID: "synthetic", Regex: glregexp.MustCompile(c.re), SecretGroup: c.group, Entropy: 3.5}
		if got := gitleaksFormat(r); got != c.want {
			t.Errorf("%s: gitleaksFormat = %v, want %v", c.name, got, c.want)
		}
		if got := sampledAnchor(t, r, 256) >= minFormatAnchor; got != c.want {
			t.Errorf("%s: the sampled reading says %v, want %v", c.name, got, c.want)
		}
	}
}

// TestCategoryHasOneEvidence: a category two detectors report (an OpenBox
// pattern and a gitleaks rule of the same id, two patterns of one
// category, a pattern and a pass) must be declared alike, or the merge
// would silently drop the format's grade.
func TestCategoryHasOneEvidence(t *testing.T) {
	seen := map[string]bool{}
	check := func(category string, format bool, by string) {
		if prev, ok := seen[category]; ok && prev != format {
			t.Errorf("%s: %s declares format=%v, another detector of the category declares %v", category, by, format, prev)
		}
		seen[category] = format
	}
	for _, p := range namedPatterns {
		check(p.category, p.format, "an OpenBox pattern")
	}
	for _, p := range passDetectors {
		check(p.category, p.format, "an OpenBox pass")
	}
	if d := gitleaksDetector(); d != nil {
		for id, r := range d.Config.Rules {
			if _, shared := seen[id]; shared {
				check(id, gitleaksFormat(r), "the gitleaks rule")
			}
		}
	}
}
