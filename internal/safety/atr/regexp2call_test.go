package atr

import (
	"errors"
	"testing"
	"time"
)

// A regexp2 timeout reported before the match ran for MatchTimeout comes
// from regexp2's lagging shared clock, not from the pattern: the call runs
// once more. A timeout after the whole MatchTimeout, or a second early one,
// stands.
func TestRegexp2CallRetriesOnlyAnEarlyTimeout(t *testing.T) {
	timeout := errors.New("match timeout")
	for _, tc := range []struct {
		name    string
		results []error
		slow    bool
		calls   int
		wantErr bool
	}{
		{"a match that does not time out runs once", []error{nil}, false, 1, false},
		{"an early timeout runs again and its match stands", []error{timeout, nil}, false, 2, false},
		{"a second early timeout stands", []error{timeout, timeout}, false, 2, true},
		{"a timeout after the whole MatchTimeout stands", []error{timeout, nil}, true, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			ok, err := regexp2Call(func() (bool, error) {
				err := tc.results[calls]
				calls++
				if tc.slow {
					time.Sleep(Regexp2MatchTimeout)
				}
				return err == nil, err
			})
			if calls != tc.calls || (err != nil) != tc.wantErr || ok == tc.wantErr {
				t.Fatalf("calls=%d ok=%t err=%v", calls, ok, err)
			}
		})
	}
}
