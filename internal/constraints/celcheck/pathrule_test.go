package celcheck

import (
	"slices"
	"testing"
)

func TestPlaceGlobs(t *testing.T) {
	for text, want := range map[string][]string{
		"Use design tokens for every colour in example-fe":          {"example-fe/**"},
		"Never edit anything in the example-backend folder":         {"example-backend/**"},
		"Keep tests green under src/api/":                           {"src/api/**"},
		"Docs live in the docs folder":                              {"docs/**"},
		"Use tokens in example-fe/src/**/*.tsx":                     {"example-fe/src/**/*.tsx"},
		"Don't change example-backend, example-core or infra/k8s":   {"example-backend/**", "example-core/**", "infra/k8s/**"},
		"Never add a new npm dependency without a reason in the PR": nil,
		"Charge in cents":                    nil,
		"Fetch from https://example.com/a-b": nil,
		"Do not write outside ../other-repo": nil,
	} {
		got, complete := PlaceGlobs(text)
		if !slices.Equal(got, want) || !complete {
			t.Errorf("%q = %q (complete %v), want %q", text, got, complete, want)
		}
	}
	if _, complete := PlaceGlobs("Do not change example-backend or the billing module"); complete {
		t.Error("a list with an item that is not a place is incomplete")
	}
}
