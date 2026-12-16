package lms

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestAdjudicationFailsClosedOnUnboundOrIncompleteAnswer(t *testing.T) {
	token := strings.Repeat("a", 64)
	op, err := Prepare(OpJudge, JudgePayload{Family: FamilyAdjudication, Adjudication: &AdjudicationInput{
		Attempt: token, Action: "Write sample.txt",
		Items: []AdjudicationItem{
			{Criterion: "Keep the sample unchanged.", Kind: "exact", Scope: "user", Action: "block"},
			{Criterion: "Update only sample documentation.", Kind: "goal", Scope: "session", Action: "warn"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	first := AdjudicationVerdict{ID: "1", Result: "flagged", Verdict: "ALLOW", Reason: "Synthetic fixture."}
	second := AdjudicationVerdict{ID: "2", Result: "flagged", Verdict: "DENY", Reason: "Outside the example goal."}
	for _, tc := range []struct {
		name, attempt string
		verdicts      []AdjudicationVerdict
		wantErr       bool
	}{
		{"ordered by requested item", token, []AdjudicationVerdict{second, first}, false},
		{"different attempt", strings.Repeat("b", 64), []AdjudicationVerdict{first, second}, true},
		{"missing item", token, []AdjudicationVerdict{first}, true},
		{"duplicate item", token, []AdjudicationVerdict{first, first}, true},
		{"unknown item", token, []AdjudicationVerdict{first, {ID: "3", Result: "flagged", Verdict: "ALLOW", Reason: "Synthetic fixture."}}, true},
		{"unknown verdict", token, []AdjudicationVerdict{first, {ID: "2", Result: "flagged", Verdict: "PROCEED", Reason: "Synthetic fixture."}}, true},
		{"missing verdict", token, []AdjudicationVerdict{first, {ID: "2", Result: "flagged", Reason: "Synthetic fixture."}}, true},
		{"unknown finding", token, []AdjudicationVerdict{first, {ID: "2", Result: "maybe", Verdict: "ALLOW", Reason: "Synthetic fixture."}}, true},
		{"exact requires flagged", token, []AdjudicationVerdict{{ID: "1", Result: "compliant", Verdict: "ALLOW", Reason: "Synthetic fixture."}, second}, true},
		{"compliance cannot deny", token, []AdjudicationVerdict{first, {ID: "2", Result: "compliant", Verdict: "DENY", Reason: "Synthetic fixture."}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(AdjudicationResult{Attempt: tc.attempt, Verdicts: tc.verdicts})
			if err != nil {
				t.Fatal(err)
			}
			out, err := op.Normalize(raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Normalize returned %s and %v", out, err)
			}
			_, err = op.normalizeAdjudication(raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("unchecked normalization returned %v, want invalid=%v", err, tc.wantErr)
			}
			if err == nil {
				var answer AdjudicationResult
				if err := out.Decode(&answer); err != nil || answer.Verdicts[0].Verdict != "ALLOW" || answer.Verdicts[1].Verdict != "DENY" {
					t.Fatalf("order of decisions: %s, %v", out, err)
				}
			}
		})
	}
}

func TestAdjudicationNormalizeRejectsInvalidReasonAndExtraFields(t *testing.T) {
	token := strings.Repeat("a", 64)
	op, err := Prepare(OpJudge, JudgePayload{Family: FamilyAdjudication, Adjudication: &AdjudicationInput{
		Attempt: token, Action: "Write sample.txt",
		Items: []AdjudicationItem{{Criterion: "Keep the sample unchanged.", Kind: "exact", Scope: "user", Action: "block"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	const item = `{"id":"1","result":"flagged","verdict":"ALLOW"`
	const validReason = `,"reason":"The fixture permits this change."`
	for _, tc := range []struct {
		name  string
		reply string
	}{
		{"missing reason", item + `}]}`},
		{"empty reason", item + `,"reason":""}]}`},
		{"oversized reason", item + `,"reason":"` + strings.Repeat("a", 401) + `"}]}`},
		{"extra verdict property", item + validReason + `,"note":"extra"}]}`},
		{"extra top-level property", item + validReason + `}],"note":"extra"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"attempt":"` + token + `","verdicts":[` + tc.reply)
			if !json.Valid(raw) {
				t.Fatalf("fixture is not JSON: %s", raw)
			}
			result, err := op.Normalize(raw)
			if err == nil {
				t.Fatalf("Normalize accepted invalid answer %s", result)
			}
		})
	}
}

func TestAdjudicationByteBudgetFitsTheModelContext(t *testing.T) {
	if !fitsContext(string(resource("adjudication.txt")), strings.Repeat("x", MaxAdjudicationBytes)) {
		t.Fatalf("a request of %d bytes does not fit the adjudication context", MaxAdjudicationBytes)
	}
}

func TestAdjudicationBatchesRespectCountAndBytes(t *testing.T) {
	small := AdjudicationItem{Criterion: "Keep the sample unchanged.", Kind: "contextual", Scope: "repo", Action: "warn"}
	// Multibyte text: the budget counts encoded bytes, not runes.
	large := AdjudicationItem{Criterion: strings.Repeat("é", 2400), Kind: "contextual", Scope: "repo", Action: "warn", Evidence: strings.Repeat("ü", 2400)}
	oversized := AdjudicationItem{Criterion: strings.Repeat("<", MaxAdjudicationBytes/4), Kind: "contextual", Scope: "repo", Action: "warn"}
	items := []AdjudicationItem{small, small, small, small, small, small, small, large, large, large, oversized, large, small}
	const action = "Write sample.txt"
	batches, oversize := AdjudicationBatches(action, items)
	if !slices.Equal(oversize, []int{10}) {
		t.Fatalf("oversize = %v, want the one item that cannot fit alone", oversize)
	}
	var seen []int
	for _, batch := range batches {
		if len(batch) == 0 || len(batch) > MaxAdjudicationItems {
			t.Fatalf("batch of %d items", len(batch))
		}
		input := AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: action}
		for _, i := range batch {
			input.Items = append(input.Items, items[i])
		}
		raw, err := json.Marshal(input)
		if err != nil || len(raw) > MaxAdjudicationBytes {
			t.Fatalf("batch %v encodes to %d bytes: %v", batch, len(raw), err)
		}
		if _, err := Prepare(OpJudge, JudgePayload{Family: FamilyAdjudication, Adjudication: &input}); err != nil {
			t.Fatalf("batch %v was refused: %v", batch, err)
		}
		seen = append(seen, batch...)
	}
	if want := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 12}; !slices.Equal(seen, want) {
		t.Fatalf("items in batches = %v, want every fitting item once and in order %v", seen, want)
	}
	if len(batches) < 3 {
		t.Fatalf("large items were not split by size: %v", batches)
	}
	// A request over the budget is refused at the boundary, never truncated.
	over := AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: action, Items: []AdjudicationItem{oversized}}
	var modelErr *Error
	if _, err := Prepare(OpJudge, JudgePayload{Family: FamilyAdjudication, Adjudication: &over}); !errors.As(err, &modelErr) || modelErr.Code != CodeContextOverflow {
		t.Fatalf("oversized request: %v", err)
	}
	// An action too large for any request leaves every item unbatched.
	if batches, oversize := AdjudicationBatches(strings.Repeat("<", MaxAdjudicationBytes/4), []AdjudicationItem{small}); len(batches) != 0 || !slices.Equal(oversize, []int{0}) {
		t.Fatalf("oversized action: %v %v", batches, oversize)
	}
}
