package proxy

import (
	"os"
	"path/filepath"
	"testing"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parseFixture(t testing.TB, shape, name string) Parsed {
	t.Helper()
	body := fixture(t, name)
	return Parse(Request{Provider: "claude-code", Shape: shape, Body: body, Window: func() string { return string(body) }})
}

func partsOf(m Message, kind string) []Part {
	var out []Part
	for _, p := range m.Parts {
		if p.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}
