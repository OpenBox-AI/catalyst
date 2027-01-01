package atr

import "testing"

// A pattern RE2 refuses must take the same lane whether or not its compile
// waits for first use: a rule that silently matched nothing would be off.
func TestLazyCompileKeepsEveryLane(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.Rules {
		eager, lazy := compileRuleOpts(r, 0, false, false), compileRuleOpts(r, 0, true, false)
		for i := range eager.conds {
			a, b := eager.conds[i].re, lazy.conds[i].re
			if a == nil || b == nil {
				if (a == nil) != (b == nil) {
					t.Errorf("%s condition %d: compiled only one way", r.ID, i)
				}
				continue
			}
			if a.Lane != b.Lane || (a.Lane == LaneRE2 && (b.regexp().String() != a.re.String() || b.err != nil)) {
				t.Errorf("%s condition %d: lane %v, lazily %v (%v)", r.ID, i, a.Lane, b.Lane, b.err)
			}
		}
	}
	over := "(?:a{1000}){2}b" // RE2 refuses more than 1000 repetitions
	a, b := compilePattern(over, compileOptions{}), compilePattern(over, compileOptions{lazyRE2: true})
	if a.Lane != b.Lane || b.Lane == LaneRE2 {
		t.Errorf("refused pattern: lane %v, lazily %v", a.Lane, b.Lane)
	}
}
