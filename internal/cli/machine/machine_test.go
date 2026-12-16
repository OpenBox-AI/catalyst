package machine

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func decodeLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var docs []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var doc map[string]any
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			t.Fatalf("line %q is not one JSON document: %v", line, err)
		}
		docs = append(docs, doc)
	}
	return docs
}

func TestEventWritesOneLineWithTheEnvelope(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Event("step", map[string]any{"name": "hooks"}); err != nil {
		t.Fatalf("Event: %v", err)
	}
	if !strings.HasSuffix(buf.String(), "\n") || strings.Count(buf.String(), "\n") != 1 {
		t.Fatalf("output %q is not exactly one line", buf.String())
	}
	doc := decodeLines(t, buf.String())[0]
	if doc["schema_version"] != float64(SchemaVersion) || doc["event"] != "step" || doc["name"] != "hooks" {
		t.Errorf("event = %v", doc)
	}
}

func TestResultCarriesOK(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Result(false, map[string]any{"detail": "x"}); err != nil {
		t.Fatalf("Result: %v", err)
	}
	doc := decodeLines(t, buf.String())[0]
	if doc["event"] != "result" || doc["ok"] != false || doc["detail"] != "x" || doc["schema_version"] != float64(1) {
		t.Errorf("result = %v", doc)
	}
}

func TestErrorCarriesCodeAndMessage(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Error("config.locked", "another writer holds the lock", nil); err != nil {
		t.Fatalf("Error: %v", err)
	}
	doc := decodeLines(t, buf.String())[0]
	if doc["event"] != "error" || doc["code"] != "config.locked" || doc["message"] != "another writer holds the lock" {
		t.Errorf("error = %v", doc)
	}
}

func TestReservedKeysAreRefused(t *testing.T) {
	for _, key := range []string{"schema_version", "event", "ok", "code", "message"} {
		var buf bytes.Buffer
		w := NewWriter(&buf)
		if err := w.Event("step", map[string]any{key: "x"}); err == nil {
			t.Errorf("field %q was accepted; it would overwrite the envelope", key)
		}
		if buf.Len() != 0 {
			t.Errorf("field %q: wrote %q despite the error", key, buf.String())
		}
	}
}

func TestConcurrentWritesStayWholeLines(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := w.Event("tick", map[string]any{"i": i, "pad": strings.Repeat("x", 512)}); err != nil {
				t.Errorf("Event: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if got := len(decodeLines(t, buf.String())); got != 100 {
		t.Errorf("got %d lines, want 100", got)
	}
}

func TestEnabledDetectsJSONFlag(t *testing.T) {
	cases := map[string]struct {
		args []string
		want bool
	}{
		"absent":  {[]string{"status"}, false},
		"present": {[]string{"status", "--json"}, true},
		"single":  {[]string{"-json"}, true},
		"value":   {[]string{"--jsonx"}, false},
	}
	for name, c := range cases {
		if got := Enabled(c.args); got != c.want {
			t.Errorf("%s: Enabled(%v) = %v, want %v", name, c.args, got, c.want)
		}
	}
}

func TestDocumentAddsSchemaVersionOnOneLine(t *testing.T) {
	var buf bytes.Buffer
	v := struct {
		Name  string   `json:"name"`
		Items []string `json:"items"`
	}{"today", []string{"a", "b"}}
	if err := Document(&buf, v); err != nil {
		t.Fatalf("Document: %v", err)
	}
	out := buf.String()
	if !strings.HasPrefix(out, `{"schema_version":1,"name":"today"`) {
		t.Errorf("schema_version must lead the document so a reader sees it first: %q", out)
	}
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Errorf("document %q is not exactly one line", out)
	}
	doc := decodeLines(t, out)[0]
	if doc["schema_version"] != float64(1) || len(doc["items"].([]any)) != 2 {
		t.Errorf("doc = %v", doc)
	}
}

func TestDocumentOfAnEmptyObject(t *testing.T) {
	var buf bytes.Buffer
	if err := Document(&buf, struct{}{}); err != nil {
		t.Fatalf("Document: %v", err)
	}
	if buf.String() != "{\"schema_version\":1}\n" {
		t.Errorf("got %q", buf.String())
	}
}

func TestDocumentRefusesNonObjectsAndReservedKeys(t *testing.T) {
	for name, v := range map[string]any{
		"array":    []int{1},
		"string":   "x",
		"reserved": map[string]any{"schema_version": 2},
	} {
		var buf bytes.Buffer
		if err := Document(&buf, v); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if buf.Len() != 0 {
			t.Errorf("%s: wrote %q despite the error", name, buf.String())
		}
	}
}
