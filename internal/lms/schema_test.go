package lms

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Every shared golden frame validates against the protocol schema, so the
// schema in api/ stays the wire authority both the Go client and the Swift
// helper are held to, not a description that can drift from them.
func TestProtocolGolden_FramesValidateAgainstTheSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "lms-protocol.v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	const url = "https://openbox.ai/schemas/lms-protocol.v1.json"
	if err := c.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	reqSchema, err := c.Compile(url + "#/$defs/request")
	if err != nil {
		t.Fatal(err)
	}
	respSchema, err := c.Compile(url + "#/$defs/response")
	if err != nil {
		t.Fatal(err)
	}
	lines := readGoldens(t)
	checked := 0
	for _, g := range lines {
		for what, frame := range map[string]json.RawMessage{"request": g.Request, "response": g.Response} {
			v, err := jsonschema.UnmarshalJSON(bytes.NewReader(frame))
			if err != nil {
				t.Fatalf("%s %s: %v", g.Name, what, err)
			}
			sch := respSchema
			if what == "request" {
				sch = reqSchema
			}
			err = sch.Validate(v)
			// The one golden request the helper refuses for lacking an
			// identity must fail the schema too; every other frame passes.
			wantInvalid := what == "request" && g.Name == "error_missing_session_id"
			if (err != nil) != wantInvalid {
				t.Errorf("%s %s: schema validation = %v, want invalid=%v", g.Name, what, err, wantInvalid)
			}
			checked++
		}
	}
	if checked < 2*12 {
		t.Fatalf("validated %d frames, want every request and response of at least 12 goldens", checked)
	}
}

func TestFinopsFramesValidateAgainstProtocolSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "lms-protocol.v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	const url = "https://openbox.ai/schemas/lms-protocol.v1.json"
	if err := c.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(finopsPayload())
	req := Request{V: ProtocolVersion, ID: "finops-request", Session: testSession("finops-session"), Op: OpFinops, BudgetMS: 15000, Payload: payload}
	frame, _ := json.Marshal(req)
	for name, data := range map[string][]byte{"request": frame, "finopsResult": []byte(finopsAnswer)} {
		sch, err := c.Compile(url + "#/$defs/" + name)
		if err != nil {
			t.Fatal(err)
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := sch.Validate(value); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
