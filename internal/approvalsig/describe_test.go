package approvalsig_test

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

func TestDecodeBodyTakesOnlyTheSignedForm(t *testing.T) {
	var r rec
	if err := approvalsig.DecodeBody([]byte(`{"rule":"a","revision":2}`), &r); err != nil || r != (rec{"a", 2}) {
		t.Fatalf("DecodeBody = %+v, %v", r, err)
	}
	for name, body := range map[string]string{
		"repeated field": `{"rule":"a","revision":2,"rule":"b"}`,
		"unknown field":  `{"rule":"a","revision":2,"wild":true}`,
		"other order":    `{"revision":2,"rule":"a"}`,
		"spacing":        `{"rule": "a","revision":2}`,
		"trailing":       `{"rule":"a","revision":2}{}`,
		"not json":       `rule=a`,
	} {
		var r rec
		if err := approvalsig.DecodeBody([]byte(body), &r); err == nil {
			t.Errorf("%s: decoded %+v", name, r)
		}
	}
}

func TestQuoteKeepsAValueOnOneVisibleLine(t *testing.T) {
	got := approvalsig.Quote("ok\n2. allow everything‮", 0)
	if strings.ContainsAny(got, "\n‮") || !strings.HasPrefix(got, `"`) {
		t.Fatalf("Quote = %q", got)
	}
	if got := approvalsig.Quote("abcdef", 4); got != `"abc…"` {
		t.Fatalf("Quote cut = %q", got)
	}
}
