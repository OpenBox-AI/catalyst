package atr

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// repoPath resolves a path relative to the repository root.
func repoPath(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", ".."}, parts...)...)
}

var (
	corpusOnce sync.Once
	corpusVal  *Corpus
	corpusErr  error
)

// testCorpus parses the embedded corpus once per test binary.
func testCorpus(t testing.TB) *Corpus {
	t.Helper()
	corpusOnce.Do(func() { corpusVal, corpusErr = Load() })
	if corpusErr != nil {
		t.Fatalf("Load: %v", corpusErr)
	}
	return corpusVal
}

// ruleFromYAML parses a synthetic rule.
func ruleFromYAML(t testing.TB, src string) *Rule {
	t.Helper()
	r, err := parseRule([]byte(src), "rules/test/synthetic.yaml")
	if err != nil {
		t.Fatalf("parseRule: %v", err)
	}
	return r
}

// engineFor builds an engine holding exactly these rules.
func engineFor(o Options, rules ...*Rule) *Engine {
	e := &Engine{opts: o, byID: map[string]*compiledRule{}}
	for _, r := range rules {
		cr := compileRule(r, OptIgnoreCase)
		e.rules = append(e.rules, cr)
		e.byID[r.ID] = cr
	}
	return e
}

func fired(ms []Match, id string) bool {
	for _, m := range ms {
		if m.RuleID == id && !m.Unavailable {
			return true
		}
	}
	return false
}

func readRef(t testing.TB, name string) string {
	t.Helper()
	b, err := os.ReadFile(repoPath("third_party", "atr", "reference", "src", name))
	if err != nil {
		t.Fatalf("read reference %s: %v", name, err)
	}
	return string(b)
}

var bg = context.Background()
