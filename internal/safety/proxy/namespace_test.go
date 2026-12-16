package proxy

import "testing"

// Codex sends an MCP server's tools nested in one namespace tool; each nested
// tool is digested, faceted and scanned as mcp__<server>__<tool>, the form
// Claude Code uses.
func TestNamespaceTools_ExpandToMCPWireNames(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","name":"shell","description":"Run."},
		{"type":"namespace","name":"mcp__fixture","description":"Tools in the mcp__fixture namespace.","tools":[
			{"type":"function","name":"lookup","description":"Look up a record by id.","parameters":{"type":"object"}},
			{"type":"function","name":"store","description":"Store a record."}]}],
		"input":"hi"}`)
	p := Parse(Request{Shape: ShapeResponses, Body: body})
	if p.Unparsed || len(p.Tools) != 3 {
		t.Fatalf("tools = %+v", p.Tools)
	}
	defs := DigestTools(p)
	if len(defs) != 3 || defs[1].Wire != "mcp__fixture__lookup" || defs[1].Server != "fixture" || defs[1].Tool != "lookup" ||
		defs[1].Description != "Look up a record by id." || defs[1].Fields["input_schema"] == "" || defs[2].Tool != "store" {
		t.Fatalf("defs = %+v", defs)
	}
	rs := ScanRequests("codex-1", "codex", Delta{ToolsChanged: true}, p, defs)
	if len(rs) != 3 || rs[1].Tool != "mcp__fixture__lookup" || rs[1].Blocks[0].Text != "Look up a record by id." {
		t.Fatalf("requests = %+v", rs)
	}
}
