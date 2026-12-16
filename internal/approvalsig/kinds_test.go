package approvalsig_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

type rec struct {
	Rule     string `json:"rule"`
	Revision int    `json:"revision"`
}

func TestResealOnlyMakesTheChangeItsKindAllows(t *testing.T) {
	approvalsig.RegisterKind("test.kinds", func(o, n []byte) error { return approvalsig.SameExcept(o, n, "revision") }, nil)
	msg := func(kind string, r rec) []byte { m, _ := approvalsig.Message(kind, r); return m }
	if err := approvalsig.CheckReseal(msg("test.kinds", rec{"a", 1}), msg("test.kinds", rec{"a", 2})); err != nil {
		t.Fatalf("the allowed change: %v", err)
	}
	for name, n := range map[string][]byte{
		"another rule": msg("test.kinds", rec{"b", 1}),
		"another kind": msg("test.other", rec{"a", 1}),
	} {
		if err := approvalsig.CheckReseal(msg("test.kinds", rec{"a", 1}), n); !errors.Is(err, approvalsig.ErrResealRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := approvalsig.CheckReseal(msg("test.norule", rec{"a", 1}), msg("test.norule", rec{"a", 1})); !errors.Is(err, approvalsig.ErrResealRefused) {
		t.Errorf("a kind with no rule was resealed: %v", err)
	}
}

func TestDescribeReadsTheRecordNotTheCaller(t *testing.T) {
	m, _ := approvalsig.Message("test.plain", rec{"dangerous_commands/x", 3})
	text, err := approvalsig.Describe(m)
	if err != nil || !strings.Contains(text, "dangerous_commands/x") || !strings.Contains(text, "3") {
		t.Fatalf("Describe = %q, %v", text, err)
	}
	// A string field reads as its text, quoted once.
	if strings.Contains(text, `\"`) || !strings.Contains(text, `"dangerous_commands/x"`) {
		t.Fatalf("a string field was quoted twice or not at all: %q", text)
	}
	approvalsig.RegisterKind("test.described", nil, func(b []byte) (string, error) { return "described " + string(b), nil })
	m, _ = approvalsig.Message("test.described", rec{"r", 1})
	if text, _ := approvalsig.Describe(m); !strings.HasPrefix(text, "described ") {
		t.Fatalf("a kind's own describer was not used: %q", text)
	}
}
