package timeline

import (
	"errors"
	"fmt"
	"testing"
)

// A long session of small activity rows must project: the per-row charge is a
// conservative estimate, and the row cap is what bounds a session.
func TestLongSessionOfSmallRowsProjects(t *testing.T) {
	const rows = 100000
	b, err := NewBuilder(testScope, Options{BodyLimit: 512, ListOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		r := toolRecord("claude-code", fmt.Sprint(i), fmt.Sprint(i), "result_received")
		if err := b.Add(fmt.Sprint(i), r); err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
	}
}

// The row cap still holds.
func TestSessionPastTheRowCapIsRefused(t *testing.T) {
	b, err := NewBuilder(testScope, Options{BodyLimit: 512, ListOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxProjectionRows + 1 {
		r := toolRecord("claude-code", fmt.Sprint(i), fmt.Sprint(i), "result_received")
		if err = b.Add(fmt.Sprint(i), r); err != nil {
			break
		}
	}
	var te *Error
	if !errors.As(err, &te) || te.Code != "query_budget_exceeded" {
		t.Fatalf("want query_budget_exceeded past %d rows, got %v", maxProjectionRows, err)
	}
}
