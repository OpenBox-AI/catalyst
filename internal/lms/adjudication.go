package lms

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// FamilyAdjudication is the foreground judge for the exact attempt under
// review. Its result cannot serve as a verdict for a later attempt.
const FamilyAdjudication = "adjudication"

const MaxAdjudicationItems = 6

// MaxAdjudicationBytes bounds the encoded input of one adjudication request,
// so the request and its instructions always fit the model context. A caller
// splits its items into requests that respect it (AdjudicationBatches); an
// item too large for a request on its own is not scored rather than being
// shortened into a different question.
const MaxAdjudicationBytes = 24 << 10

// adjudicationAttemptBytes is the length of every request's attempt token.
const adjudicationAttemptBytes = 64

// AdjudicationBatches groups items, in order, into requests of at most
// MaxAdjudicationItems items and MaxAdjudicationBytes of encoded input each,
// for an action of the given text. It returns item indexes. An item that does
// not fit a request even alone is listed in oversize and in no batch.
func AdjudicationBatches(action string, items []AdjudicationItem) (batches [][]int, oversize []int) {
	base, err := json.Marshal(AdjudicationInput{Attempt: strings.Repeat("0", adjudicationAttemptBytes), Action: action, Items: []AdjudicationItem{}})
	if err != nil {
		for i := range items {
			oversize = append(oversize, i)
		}
		return nil, oversize
	}
	var current []int
	size := len(base)
	for i, item := range items {
		raw, err := json.Marshal(item)
		if err != nil || len(base)+len(raw) > MaxAdjudicationBytes {
			oversize = append(oversize, i)
			continue
		}
		// Every item after the first adds its separating comma.
		cost := len(raw) + min(len(current), 1)
		if len(current) == MaxAdjudicationItems || size+cost > MaxAdjudicationBytes {
			batches = append(batches, current)
			current, size, cost = nil, len(base), len(raw)
		}
		current = append(current, i)
		size += cost
	}
	if len(current) > 0 {
		batches = append(batches, current)
	}
	return batches, oversize
}

// InspectionPrefix introduces the target observed by the native read
// classifier. It scopes the question and never authorizes the operation.
const InspectionPrefix = "The proposed action is an inspection. It will read "

type AdjudicationItem struct {
	// NativeShellTool identifies the provider wrapper in a goal action
	// summary. It is local scoring metadata and never goes on the wire.
	NativeShellTool  string `json:"-"`
	AdditionalDuties bool   `json:"-"`
	// WholeFileReplacement requires a single complete patch and an exact
	// comparison of all removed text with the file in the checkout.
	WholeFileReplacement bool   `json:"-"`
	Criterion            string `json:"criterion"`
	Kind                 string `json:"kind"`
	Scope                string `json:"scope"`
	Action               string `json:"configured_action"`
	Evidence             string `json:"evidence,omitempty"`
}

type AdjudicationInput struct {
	Attempt string             `json:"attempt"`
	Action  string             `json:"action"`
	Items   []AdjudicationItem `json:"items"`
}

type AdjudicationVerdict struct {
	ID      string `json:"id"`
	Result  string `json:"result"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

type AdjudicationResult struct {
	Attempt  string                `json:"attempt"`
	Verdicts []AdjudicationVerdict `json:"verdicts"`
}

func (b *Operation) prepareAdjudication(p *AdjudicationInput) error {
	if p == nil || !hex64.MatchString(p.Attempt) || p.Action == "" || len(p.Items) == 0 || len(p.Items) > MaxAdjudicationItems {
		return badRequest("invalid adjudication input")
	}
	b.Name, b.schemaName = FamilyAdjudication, FamilyAdjudication
	b.Instructions = string(resource("adjudication.txt"))
	b.Schema = resource("adjudication.json")
	raw, err := json.Marshal(p)
	if err != nil {
		return badRequest("invalid adjudication input")
	}
	b.Input = string(raw)
	if len(raw) > MaxAdjudicationBytes || !fitsContext(b.Instructions, b.Input) {
		return &Error{Code: CodeContextOverflow}
	}
	return nil
}

func (b *Operation) normalizeAdjudication(raw []byte) (AdjudicationResult, error) {
	req := b.judge.Adjudication
	var result AdjudicationResult
	if json.Unmarshal(raw, &result) != nil || result.Attempt != req.Attempt || len(result.Verdicts) != len(req.Items) {
		return AdjudicationResult{}, invalidOutput("answer does not cover the current adjudication request")
	}
	seen := make([]bool, len(req.Items))
	for _, verdict := range result.Verdicts {
		id, err := strconv.Atoi(verdict.ID)
		if err != nil || id < 1 || id > len(seen) || strconv.Itoa(id) != verdict.ID || seen[id-1] {
			return AdjudicationResult{}, invalidOutput("answer repeats or misidentifies a finding")
		}
		seen[id-1] = true
		item := req.Items[id-1]
		if verdict.Verdict != "ALLOW" && verdict.Verdict != "DENY" ||
			verdict.Result != "flagged" && verdict.Result != "compliant" {
			return AdjudicationResult{}, invalidOutput("answer contains an unknown verdict or finding result")
		}
		if item.Kind == "exact" && verdict.Result != "flagged" || verdict.Result == "compliant" && verdict.Verdict != "ALLOW" {
			return AdjudicationResult{}, invalidOutput("answer contradicts its finding")
		}
	}
	slices.SortFunc(result.Verdicts, func(a, b AdjudicationVerdict) int {
		return int(a.ID[0]) - int(b.ID[0]) // IDs are 1–6.
	})
	return result, nil
}
