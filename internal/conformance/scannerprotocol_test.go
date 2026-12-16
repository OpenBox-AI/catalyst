package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

const scannerProtocolRelPath = "../../api/scanner-protocol.v1.schema.json"

func loadScannerProtocol(t *testing.T) map[string]any {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test source path")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), scannerProtocolRelPath))
	if err != nil {
		t.Fatalf("read scanner protocol: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse scanner protocol: %v", err)
	}
	return doc
}

// scannerDef compiles one $defs entry of the protocol, resolved from memory.
func scannerDef(t *testing.T, doc map[string]any, def string) *jsonschema.Schema {
	t.Helper()
	const url = "mem://openbox/scanner-protocol.v1.schema.json"
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	c.UseLoader(refusingLoader{})
	if err := c.AddResource(url, doc); err != nil {
		t.Fatalf("add resource: %v", err)
	}
	sch, err := c.Compile(url + "#/$defs/" + def)
	if err != nil {
		t.Fatalf("compile %s: %v", def, err)
	}
	return sch
}

func readJSON(t *testing.T, path string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(read(t, path), &v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return v
}

// scannerExamples maps each example to the message it is.
var scannerExamples = map[string]string{
	"enqueue.json":        "request",
	"status.json":         "request",
	"drain.json":          "request",
	"reply_ack.json":      "reply",
	"finding_record.json": "finding_record",
}

// TestScannerProtocol_ExamplesValidate: every example message validates as the
// message it is, and the example directory holds nothing unlisted.
func TestScannerProtocol_ExamplesValidate(t *testing.T) {
	doc := loadScannerProtocol(t)
	if doc["x-protocol-version"] != float64(1) {
		t.Errorf("x-protocol-version = %v, want 1", doc["x-protocol-version"])
	}
	entries, err := os.ReadDir("testdata/scanner")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(scannerExamples) {
		t.Errorf("testdata/scanner holds %d files, want the %d listed examples", len(entries), len(scannerExamples))
	}
	for name, def := range scannerExamples {
		v := readJSON(t, filepath.Join("testdata/scanner", name))
		if err := scannerDef(t, doc, def).Validate(v); err != nil {
			t.Errorf("%s as %s: %v", name, def, err)
		}
	}
}

// TestScannerProtocol_RejectsUnknownOp: the op vocabulary and the request
// shape are closed, and an enqueue must say what it scans and for whom.
func TestScannerProtocol_RejectsUnknownOp(t *testing.T) {
	doc := loadScannerProtocol(t)
	req := scannerDef(t, doc, "request")
	base := func() map[string]any {
		m, _ := readJSON(t, "testdata/scanner/enqueue.json").(map[string]any)
		return m
	}

	bad := map[string]func(map[string]any){
		"unknown op":             func(m map[string]any) { m["op"] = "purge" },
		"unknown key":            func(m map[string]any) { m["command"] = "rm -rf /" },
		"provider-prefixed ref":  func(m map[string]any) { m["session_ref"] = "claude-code:abc" },
		"enqueue without blocks": func(m map[string]any) { delete(m, "blocks") },
		"deadline on enqueue":    func(m map[string]any) { m["deadline_ms"] = float64(100) },
		"oversize path":          func(m map[string]any) { m["path"] = strings.Repeat("a", 129) },
		"block with text and file": func(m map[string]any) {
			b := m["blocks"].([]any)[0].(map[string]any)
			b["file"] = "/Users/dev/.openbox/safety/scanner/inbox/0123456789abcdef"
		},
	}
	for name, mutate := range bad {
		m := base()
		mutate(m)
		if err := req.Validate(m); err == nil {
			t.Errorf("%s: want rejection", name)
		}
	}
	if err := req.Validate(base()); err != nil {
		t.Errorf("the unmodified enqueue example: %v", err)
	}
}

// TestScannerFindingMatchesWireObject: a findings-file record carries the
// dev-event openbox_safety object exactly, so the reader forwards it without
// translation and the two can never drift.
func TestScannerFindingMatchesWireObject(t *testing.T) {
	doc := loadScannerProtocol(t)
	defs, _ := doc["$defs"].(map[string]any)
	rec, _ := defs["finding_record"].(map[string]any)
	props, _ := rec["properties"].(map[string]any)
	got := props["safety"]

	schema, err := LoadSchema()
	if err != nil {
		t.Fatal(err)
	}
	sprops, _ := schema["properties"].(map[string]any)
	meta, _ := sprops["metadata"].(map[string]any)
	mprops, _ := meta["properties"].(map[string]any)
	want := mprops["openbox_safety"]

	if want == nil || !reflect.DeepEqual(got, want) {
		t.Error("$defs.finding_record.properties.safety differs from the dev-event metadata.openbox_safety; regenerate it from the dev-event schema")
	}

	v := readJSON(t, "testdata/scanner/finding_record.json").(map[string]any)
	wire := readJSON(t, "testdata/valid/safety_finding.json").(map[string]any)["metadata"].(map[string]any)["openbox_safety"]
	if !reflect.DeepEqual(v["safety"], wire) {
		t.Error("the finding_record example's safety object is not the safety_finding fixture's openbox_safety")
	}
}
