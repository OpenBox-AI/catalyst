package constraints

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// RetrieverVersion names the candidate scoring below. It is recorded in
// every index and every eligibility record, so a change to the scoring is a
// new version and old evaluation evidence stops matching.
const RetrieverVersion = "lex-2"

const (
	nameWeight  = 0.6
	propsWeight = 0.4
)

// Candidate is an existing component a new one may duplicate.
type Candidate struct {
	Name  string   `json:"name"`
	Path  string   `json:"path"`
	Props []string `json:"props"`
	Score float64  `json:"score"`
}

// TopK returns at most k components ranked by
// 0.6·nameScore + 0.4·Jaccard(prop names), highest first, ties by
// name then path. Components sharing nothing (score 0) are never returned.
// Prop names compare case-insensitively. Scores are rounded to 6 decimals so
// a threshold comparison does not depend on float noise.
//
// nameScore is the larger of the name-token Jaccard and the share of the
// existing component's name tokens the new name contains (lex-2). A new
// component named after an existing one plus a modifier, "NewButton" for
// "Button", is the reuse case the check exists for, and its Jaccard (0.5) is
// diluted by the modifier while props inherited through
// React.ComponentProps are invisible to the indexer.
func TopK(idx Index, name string, props []string, k int) []Candidate {
	if k <= 0 {
		return nil
	}
	qName := toSet(nameTokens(name))
	qProps := toSet(lowerAll(props))
	var out []Candidate
	for _, c := range idx.Components {
		cName := toSet(nameTokens(c.Name))
		s := nameWeight*math.Max(jaccard(qName, cName), containment(qName, cName)) + propsWeight*jaccard(qProps, toSet(lowerAll(c.Props)))
		s = math.Round(s*1e6) / 1e6
		if s <= 0 {
			continue
		}
		out = append(out, Candidate{Name: c.Name, Path: c.Path, Props: c.Props, Score: s})
	}
	sort.SliceStable(out, func(i, j int) bool {
		switch {
		case out[i].Score != out[j].Score:
			return out[i].Score > out[j].Score
		case out[i].Name != out[j].Name:
			return out[i].Name < out[j].Name
		default:
			return out[i].Path < out[j].Path
		}
	})
	if len(out) > k {
		out = out[:k]
	}
	return out
}

// nameTokens splits an identifier into lower-case words at case changes,
// digit runs and separators: "XMLHttpLoader" -> xml, http, loader.
func nameTokens(s string) []string {
	var toks []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			toks = append(toks, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case unicode.IsDigit(r):
			if len(cur) > 0 && !unicode.IsDigit(cur[len(cur)-1]) {
				flush()
			}
			cur = append(cur, r)
		case unicode.IsUpper(r):
			// A new word starts at an upper-case letter after a lower-case
			// letter or digit, or at the last capital of an acronym ("XMLHttp").
			if len(cur) > 0 {
				prev := cur[len(cur)-1]
				nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
				if !unicode.IsUpper(prev) || nextLower {
					flush()
				}
			}
			cur = append(cur, r)
		case unicode.IsLetter(r):
			if len(cur) > 0 && unicode.IsDigit(cur[len(cur)-1]) {
				flush()
			}
			cur = append(cur, r)
		default:
			flush()
		}
	}
	flush()
	return toks
}

func lowerAll(ss []string) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func toSet(ss []string) map[string]bool {
	m := make(map[string]bool, len(ss))
	for _, s := range ss {
		m[s] = true
	}
	return m
}

// jaccard is |a∩b| / |a∪b|, and 0 when both are empty.
func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	return float64(inter) / float64(union)
}

// containment is the share of b's members that a also holds; 0 for empty b.
func containment(a, b map[string]bool) float64 {
	if len(b) == 0 {
		return 0
	}
	n := 0
	for k := range b {
		if a[k] {
			n++
		}
	}
	return float64(n) / float64(len(b))
}
