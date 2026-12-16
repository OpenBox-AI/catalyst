package readindex

import (
	"context"
	"errors"
	"io/fs"
	"testing"
)

// A missing store is reported as missing; the read-only open never creates
// one.
func TestOpenReadOnlyNeverCreatesAStore(t *testing.T) {
	home := t.TempDir()
	if _, err := OpenReadOnly(context.Background(), home); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("open a missing store: %v", err)
	}
	if _, err := OpenReadOnly(context.Background(), home); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the first open created a store: %v", err)
	}
}

func TestStdinForm(t *testing.T) {
	for raw, want := range map[string]string{
		`"{\"tool_name\":\"Edit\"}"`:              "string",
		`{"omitted":true,"bytes":12}`:             "omitted",
		`{"truncated":true,"bytes":9,"head":"x"}`: "truncated",
		``:   "",
		`12`: "",
	} {
		if got := stdinForm([]byte(raw)); got != want {
			t.Errorf("stdinForm(%s) = %q, want %q", raw, got, want)
		}
	}
}
