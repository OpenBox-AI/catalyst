package trace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSecret is what the test redactor removes.
const fakeSecret = "SECRETSECRETSECRET"

func withRedactor(t *testing.T, capture bool) {
	t.Helper()
	SetRedactor(func(s string) string { return strings.ReplaceAll(s, fakeSecret, "[R]") })
	SetContentCapture(func() bool { return capture })
	t.Cleanup(func() { SetRedactor(nil); SetContentCapture(nil) })
}

// Every string a record carries is redacted when it is written: detail
// values at any depth, encoded values and the error text.
func TestWriterRedactsEveryString(t *testing.T) {
	withRedactor(t, true)
	dir := t.TempDir()
	w := &Writer{Dir: dir}
	w.Emit(Record{Stage: StageLog, Err: "near " + fakeSecret, Detail: map[string]any{
		"s":      "a " + fakeSecret,
		"nested": map[string]any{"list": []any{fakeSecret}, "strs": []string{fakeSecret}},
		"raw":    json.RawMessage(`{"k":"` + fakeSecret + `"}`),
		"body":   Body("b " + fakeSecret),
		"event":  JSON(map[string]string{"v": fakeSecret}),
		"struct": struct{ V string }{fakeSecret},
		"n":      3,
	}})
	raw := readAll(t, dir)
	if strings.Contains(raw, fakeSecret) || strings.Count(raw, "[R]") != 8 || !strings.Contains(raw, `"n":3`) {
		t.Fatalf("trace line:\n%s", raw)
	}
}

// A body over the cap is redacted before it is cut: a secret across the
// cut is not left half in the head.
func TestBodyRedactsBeforeTheCut(t *testing.T) {
	withRedactor(t, true)
	s := strings.Repeat("a", MaxBodyBytes-5) + fakeSecret + strings.Repeat("b", 10)
	m, ok := Body(s).(truncatedMarker)
	if !ok || strings.Contains(m.Head, "SECRE") || m.Bytes != len(s) {
		t.Fatalf("marker = %+v", m)
	}
}

// With content capture off a body is kept by its size only.
func TestBodyKeepsOnlyTheSizeWithCaptureOff(t *testing.T) {
	withRedactor(t, false)
	if got := Body("rm -rf ~/notes"); got != (omittedMarker{Omitted: true, Bytes: 14}) {
		t.Fatalf("Body = %#v", got)
	}
}

// JSON follows the same switch: a small event with content capture off is
// kept by its size only, not verbatim.
func TestJSONKeepsOnlyTheSizeWithCaptureOff(t *testing.T) {
	withRedactor(t, false)
	ev := map[string]any{"tool_input": map[string]string{"command": "cat ~/notes/diary.txt"}}
	raw, _ := json.Marshal(ev)
	if got := JSON(ev); got != (omittedMarker{Omitted: true, Bytes: len(raw)}) {
		t.Fatalf("JSON = %#v", got)
	}
	withRedactor(t, true)
	if got, ok := JSON(ev).(json.RawMessage); !ok || string(got) != string(raw) {
		t.Fatalf("JSON with capture on = %#v", JSON(ev))
	}
}

func readAll(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("trace dir: %v %v", entries, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
