package readindex

import (
	"errors"
	"fmt"
	"testing"
)

func TestOnlyTraceIncompleteRejectsAnyOtherError(t *testing.T) {
	partial := fmt.Errorf("readindex: trace a: %w", errTraceIncomplete)
	other := errors.New("disk full")
	for _, c := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{partial, true},
		{errors.Join(partial, fmt.Errorf("readindex: trace b: %w", errTraceIncomplete)), true},
		{errors.Join(partial, other), false},
		{other, false},
	} {
		if got := OnlyTraceIncomplete(c.err); got != c.want {
			t.Errorf("OnlyTraceIncomplete(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}
