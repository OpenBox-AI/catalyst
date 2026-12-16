package decision

import (
	"regexp/syntax"
	"sort"
	"strings"
	"sync"

	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/report"
)

// What it does NOT replace, deliberately:
//   - The generic `secret_assignment` value-group pattern, because gitleaks
//     reports

var gitleaksDetector = sync.OnceValue(func() *detect.Detector {
	d, err := detect.NewDetectorDefaultConfig()
	if err != nil {
		return nil
	}
	d.Redact = 0
	d.MaxDecodeDepth = 0
	d.MaxArchiveDepth = 0
	return d
})

const minGitleaksSecretLen = 8

// redactGitleaks categories are gitleaks rule IDS, content-free by
// construction; they name the rule, never the matched text.
func redactGitleaks(d *detect.Detector, text string, catSet map[string]struct{}) string {
	if d == nil || text == "" {
		return text
	}
	out := text
	all := findings(d, text)
	sort.SliceStable(all, func(i, j int) bool {
		return len(secretText(all[i])) > len(secretText(all[j]))
	})
	for _, f := range all {
		secret := secretText(f)
		if len(secret) < minGitleaksSecretLen {
			continue
		}
		if strings.Contains(secret, redactedPrefix) {
			continue
		}
		if !strings.Contains(out, secret) {
			continue
		}
		catSet[f.RuleID] = struct{}{}
		out = strings.ReplaceAll(out, secret, placeholder(f.RuleID))
	}
	return out
}

func secretText(f report.Finding) string {
	if f.Secret != "" {
		return f.Secret
	}
	return f.Match
}

func findings(d *detect.Detector, text string) (out []report.Finding) {
	defer func() {
		if r := recover(); r != nil {
			out = nil
		}
	}()
	return d.DetectString(text)
}

// minFormatAnchor is the fewest fixed characters a secret must carry for
// its rule to recognise a credential by its format: a provider prefix
// (ghp_, xoxb-, AKIA), a JWT's "ey", a fixed separator inside the value.
const minFormatAnchor = 2

// gitleaksFormat is a gitleaks rule's evidence, read from the rule's own
// regexp: true when every secret it reports contains a run of at least
// minFormatAnchor fixed characters, false when the secret is told apart
// only by a keyword before it, its character set, its length or its
// entropy (the generic rule, and the rules that take a provider's name
// followed by any 32 hex characters). Because it is read from the rule, a
// gitleaks upgrade that adds a generic rule is graded inferred without a
// change here.
func gitleaksFormat(r config.Rule) bool {
	if r.Regex == nil {
		return false
	}
	re, err := syntax.Parse(r.Regex.String(), syntax.Perl)
	if err != nil {
		return false
	}
	return secretAnchor(re, r.SecretGroup) >= minFormatAnchor
}

// secretAnchor is the longest fixed run every secret of re contains. The
// secret is what gitleaks reports: the rule's secret group when it names
// one, else the first capture group that matched, else the whole match.
// Without a named group any capture group may be the one reported, so the
// weakest of them is taken.
func secretAnchor(re *syntax.Regexp, group int) int {
	var caps []*syntax.Regexp
	var walk func(*syntax.Regexp)
	walk = func(n *syntax.Regexp) {
		if n.Op == syntax.OpCapture {
			caps = append(caps, n)
		}
		for _, s := range n.Sub {
			walk(s)
		}
	}
	walk(re)
	if group > 0 {
		for _, c := range caps {
			if c.Cap == group {
				return literalRuns(c).best
			}
		}
		return 0
	}
	if len(caps) == 0 {
		return literalRuns(re).best
	}
	weakest := -1
	for _, c := range caps {
		if b := literalRuns(c).best; weakest < 0 || b < weakest {
			weakest = b
		}
	}
	return weakest
}

// runs is what a regexp node guarantees of fixed characters in any match:
// the run it starts with, the run it ends with, the longest run anywhere,
// and whether the whole node is one fixed string (so runs join across it).
type runs struct {
	pre, suf, best int
	fixed          bool
}

// then is a followed by b.
func (a runs) then(b runs) runs {
	out := runs{pre: a.pre, suf: b.suf, best: max(a.best, b.best, a.suf+b.pre), fixed: a.fixed && b.fixed}
	if a.fixed {
		out.pre = a.pre + b.pre
	}
	if b.fixed {
		out.suf = a.suf + b.suf
	}
	return out
}

// literalRuns counts only what every match must contain: an optional or
// starred part guarantees nothing, an alternation only what its weakest
// branch does, and a character class is never fixed.
func literalRuns(re *syntax.Regexp) runs {
	switch re.Op {
	case syntax.OpLiteral:
		n := len(re.Rune)
		return runs{pre: n, suf: n, best: n, fixed: true}
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return runs{fixed: true}
	case syntax.OpCapture:
		return literalRuns(re.Sub[0])
	case syntax.OpConcat:
		acc := runs{fixed: true}
		for _, s := range re.Sub {
			acc = acc.then(literalRuns(s))
		}
		return acc
	case syntax.OpAlternate:
		var acc runs
		for i, s := range re.Sub {
			r := literalRuns(s)
			if i == 0 {
				acc = r
				continue
			}
			acc.pre, acc.suf, acc.best = min(acc.pre, r.pre), min(acc.suf, r.suf), min(acc.best, r.best)
		}
		acc.fixed = false
		return acc
	case syntax.OpPlus:
		r := literalRuns(re.Sub[0])
		r.fixed = false
		return r
	case syntax.OpRepeat:
		if re.Min >= 1 {
			r := literalRuns(re.Sub[0])
			r.fixed = false
			return r
		}
	}
	return runs{}
}
