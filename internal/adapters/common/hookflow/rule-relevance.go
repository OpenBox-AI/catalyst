package hookflow

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The judge answers one question at a time and can run out of time. So the
// goal is asked first, and then the rules that share the most words with the
// action. This is an order only: a rule with no shared word is asked last and
// never left out, because it can still be the one that the action breaks.

// effectWords are the words that rules use for each critical effect. They
// lead a command such as npm publish to a rule about deploying or merging.
var effectWords = map[string]string{
	publishes.label:        "push publish merge deploy release production",
	cannotBeUndone.label:   "delete remove discard drop overwrite",
	sendsPrivateData.label: "secret credential private send upload",
	lowersProtection.label: "protection security firewall permission disable",
}

// The usual constants of the BM25 formula: how fast repeats of a word stop
// counting, and how much a long rule is held back.
const (
	relevanceRepeat = 1.2
	relevanceLength = 0.75
)

// questionOrder returns the indexes of items in the order to ask them: the
// goal, then the rules by their BM25 score against the action's words, then
// the order they came in. effect is the action's critical effect, if known.
func questionOrder(action string, effect *alwaysAskItem, items []adjudicationItem) []int {
	query := map[string]bool{}
	if effect != nil {
		action += " " + effectWords[effect.label]
	}
	for _, word := range relevanceWords(action) {
		query[word] = true
	}
	counts, lengths, holders, total := make([]map[string]int, len(items)), make([]int, len(items)), map[string]int{}, 0
	for i, item := range items {
		words := relevanceWords(item.input.Criterion + " " + strings.Join(item.rule.Scope, " "))
		counts[i], lengths[i] = map[string]int{}, len(words)
		total += len(words)
		for _, word := range words {
			if counts[i][word]++; counts[i][word] == 1 {
				holders[word]++
			}
		}
	}
	average := math.Max(float64(total)/math.Max(float64(len(items)), 1), 1)
	order, scores := make([]int, len(items)), make([]float64, len(items))
	for i := range items {
		order[i] = i
		if items[i].rule.Source == "goal" {
			scores[i] = math.Inf(1)
			continue
		}
		weights := make([]float64, 0, len(counts[i]))
		for word, n := range counts[i] {
			if !query[word] {
				continue
			}
			rare := math.Log(1 + (float64(len(items)-holders[word])+0.5)/(float64(holders[word])+0.5))
			often := float64(n) * (relevanceRepeat + 1) / (float64(n) + relevanceRepeat*(1-relevanceLength+relevanceLength*float64(lengths[i])/average))
			weights = append(weights, rare*often)
		}
		// A map has no order, and the sum of floats depends on it.
		slices.Sort(weights)
		for _, w := range weights {
			scores[i] += w
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	return order
}

// relevanceCommon are words that say nothing about what a rule or an action
// is about, and the fixed words of a proposed file change.
var relevanceCommon = func() map[string]bool {
	out := map[string]bool{}
	for word := range strings.FieldsSeq(`a all always an and any anything are as ask at be before by can coverage do doe don for from full go goe
		have if in into is it its just me must my need never no not of on one only or our please proposed should so t text than that
		the them then there these they this to unless use user want we when while with without you your bash sh`) {
		out[word] = true
	}
	return out
}()

// relevanceWords splits text into plain lower-case words. A name such as
// orderTotal or order_total counts as its parts.
func relevanceWords(text string) []string {
	var words []string
	var word []rune
	flush := func() {
		if w := strings.ToLower(string(word)); len(w) > 1 && !relevanceCommon[w] {
			words = append(words, relevanceStem(w))
		}
		word = word[:0]
	}
	for _, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) {
			flush()
			continue
		}
		if len(word) > 0 && unicode.IsUpper(r) && !unicode.IsUpper(word[len(word)-1]) {
			flush()
		}
		word = append(word, r)
	}
	flush()
	return words
}

// relevanceStem removes the common English endings, so that deleting, deleted
// and deletes count as delete.
func relevanceStem(word string) string {
	if len(word) < 4 {
		return word
	}
	if rest, ok := strings.CutSuffix(word, "ies"); ok && len(rest) > 1 {
		return rest + "y"
	}
	for _, ending := range []string{"ing", "ed"} {
		if rest, ok := strings.CutSuffix(word, ending); ok && len(rest) > 2 {
			if n := len(rest); rest[n-1] == rest[n-2] && rest[n-1] < utf8.RuneSelf && !strings.ContainsAny(rest[n-1:], "ls") {
				rest = rest[:n-1]
			}
			return strings.TrimSuffix(rest, "e")
		}
	}
	if !strings.HasSuffix(word, "ss") {
		word = strings.TrimSuffix(word, "s")
	}
	return strings.TrimSuffix(word, "e")
}
