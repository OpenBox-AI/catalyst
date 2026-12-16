package proxy

import (
	"strings"
	"testing"
)

func TestMessages_ParsesSystemToolsMessages(t *testing.T) {
	p := parseFixture(t, ShapeMessages, "messages-50turn.json")
	if p.Unparsed || p.Shape != ShapeMessages {
		t.Fatalf("shape %q unparsed %v", p.Shape, p.Unparsed)
	}
	if p.System == nil || p.System.Kind != KindSystemText || !strings.Contains(p.System.Text, "You are Claude Code") ||
		!strings.Contains(p.System.Text, "repository's conventions") {
		t.Fatalf("system = %+v", p.System)
	}
	if len(p.Tools) != 3 || p.Tools[1].Wire != "mcp__fixture__lookup" {
		t.Fatalf("tools = %+v", p.Tools)
	}
	if len(p.Messages) != 99 {
		t.Fatalf("messages = %d, want 99", len(p.Messages))
	}
	first := p.Messages[0]
	if first.Role != "user" || len(first.Parts) != 1 || first.Parts[0].Kind != KindUserText || !strings.HasPrefix(first.Parts[0].Text, "Turn 1: ") {
		t.Fatalf("first message = %+v", first.Parts)
	}
	if a := p.Messages[1]; a.Role != "assistant" || a.Parts[0].Kind != KindAssistantText {
		t.Fatalf("second message = %+v", a)
	}
	use := partsOf(p.Messages[7], KindToolUse)
	if len(use) != 1 || use[0].ToolUseID != "toolu_004" || use[0].ToolName != "mcp__fixture__lookup" {
		t.Fatalf("tool_use = %+v", use)
	}
	seen := map[string]bool{}
	for _, m := range p.Messages {
		if len(m.Digest) != 64 || seen[m.Digest] {
			t.Fatalf("digest %q missing or repeated", m.Digest)
		}
		seen[m.Digest] = true
	}
	if p.SystemDigest == "" || p.ToolsDigest == "" {
		t.Fatal("system and tools digests must be set")
	}
}

func TestMessages_StripsCacheControlBeforeHashing(t *testing.T) {
	t1 := parseFixture(t, ShapeMessages, "cache-moved-t1.json")
	t2 := parseFixture(t, ShapeMessages, "cache-moved-t2.json")
	if len(t2.Messages) != len(t1.Messages)+2 {
		t.Fatalf("t1 %d messages, t2 %d", len(t1.Messages), len(t2.Messages))
	}
	for i := range t1.Messages {
		if t1.Messages[i].Digest != t2.Messages[i].Digest {
			t.Fatalf("message %d digest changed when only cache_control moved", i)
		}
	}
	if t1.ToolsDigest != t2.ToolsDigest || t1.SystemDigest != t2.SystemDigest {
		t.Fatal("system or tools digest changed")
	}
	raw := []byte(`{"a":1,"cache_control":{"type":"ephemeral","x":"}{\","},"b":[{"cache_control":{"t":1}},{"c":"cache_control"}],"d":{"cache_control" : {}}}`)
	want := `{"a":1,"b":[{},{"c":"cache_control"}],"d":{}}`
	if got := string(StripCacheControl(raw)); got != want {
		t.Fatalf("StripCacheControl = %s, want %s", got, want)
	}
}

func TestMessages_ToolResultCarriesToolName(t *testing.T) {
	p := parseFixture(t, ShapeMessages, "messages-50turn.json")
	res := partsOf(p.Messages[8], KindToolResult)
	if len(res) != 1 {
		t.Fatalf("tool results in message 8 = %+v", p.Messages[8].Parts)
	}
	if res[0].ToolUseID != "toolu_004" || res[0].ToolName != "mcp__fixture__lookup" || !strings.HasPrefix(res[0].Text, "Turn 5: ") {
		t.Fatalf("tool_result = %+v", res[0])
	}
	if txt := partsOf(p.Messages[8], KindUserText); len(txt) != 1 {
		t.Fatalf("user text beside the result = %+v", txt)
	}
}

func TestMessages_MediaHashedNotScanned(t *testing.T) {
	a := []byte(`{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AKIAZ7QX3M5T2K9PLW4R"}},{"type":"text","text":"what is this"}]}]}`)
	b := []byte(`{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"OTHERDATA"}},{"type":"text","text":"what is this"}]}]}`)
	pa := Parse(Request{Shape: ShapeMessages, Body: a})
	pb := Parse(Request{Shape: ShapeMessages, Body: b})
	media := partsOf(pa.Messages[0], KindMedia)
	if len(media) != 1 || media[0].Text != "" {
		t.Fatalf("media part = %+v", media)
	}
	if pa.Messages[0].Digest == pb.Messages[0].Digest {
		t.Fatal("the media bytes must be part of the message digest")
	}
	for _, part := range pa.Messages[0].Parts {
		if strings.Contains(part.Text, "AKIA") {
			t.Fatal("media data reached a scanned part")
		}
	}
}

func TestResponses_ParsesInstructionsToolsInput(t *testing.T) {
	p := parseFixture(t, ShapeResponses, "responses-basic.json")
	if p.Unparsed || p.System == nil || p.System.Text != "You are Codex, a coding agent." {
		t.Fatalf("parsed = %+v", p)
	}
	if len(p.Tools) != 4 || p.Tools[2].Wire != "apply_patch" || p.Tools[3].Wire != "web_search" {
		t.Fatalf("tools = %+v", p.Tools)
	}
	if len(p.Messages) != 9 {
		t.Fatalf("messages = %d", len(p.Messages))
	}
	if dev := p.Messages[0]; dev.Role != "developer" || dev.Parts[0].Kind != KindSystemText {
		t.Fatalf("developer message = %+v", dev)
	}
	if u := p.Messages[1]; u.Role != "user" || u.Parts[0].Kind != KindUserText || u.Parts[0].Text != "List the files." {
		t.Fatalf("user message = %+v", u)
	}
	if r := p.Messages[2]; r.Role != "assistant" || r.Parts[0].Kind != KindOther {
		t.Fatalf("reasoning = %+v", r)
	}
	if fc := p.Messages[3]; fc.Role != "assistant" || fc.Parts[0].Kind != KindToolUse || fc.Parts[0].ToolUseID != "call_1" || fc.Parts[0].ToolName != "shell" {
		t.Fatalf("function_call = %+v", fc)
	}
	if a := p.Messages[7]; a.Role != "assistant" || a.Parts[0].Kind != KindAssistantText {
		t.Fatalf("assistant = %+v", a)
	}
	if p.PreviousResponseID != "" {
		t.Fatal("no previous_response_id in the basic fixture")
	}
	d := parseFixture(t, ShapeResponses, "responses-delta.json")
	if d.PreviousResponseID != "resp_123" {
		t.Fatalf("previous_response_id = %q", d.PreviousResponseID)
	}
	s := Parse(Request{Shape: ShapeResponses, Body: []byte(`{"input":"just a string"}`)})
	if len(s.Messages) != 1 || s.Messages[0].Parts[0].Kind != KindUserText || s.Messages[0].Parts[0].Text != "just a string" {
		t.Fatalf("string input = %+v", s.Messages)
	}
}

func TestResponses_FunctionCallOutputCarriesToolName(t *testing.T) {
	p := parseFixture(t, ShapeResponses, "responses-basic.json")
	out := p.Messages[4]
	if out.Role == "assistant" || len(out.Parts) != 1 {
		t.Fatalf("function_call_output = %+v", out)
	}
	if r := out.Parts[0]; r.Kind != KindToolResult || r.ToolUseID != "call_1" || r.ToolName != "shell" || r.Text != "README.md\nmain.go\n" {
		t.Fatalf("result part = %+v", r)
	}
	if r := p.Messages[6].Parts[0]; r.Kind != KindToolResult || r.ToolName != "apply_patch" || r.Text != "Done." {
		t.Fatalf("custom tool output = %+v", r)
	}
}

func TestParse_OtherShapeFallsBackUnparsed(t *testing.T) {
	body := fixture(t, "chat-completions.json")
	p := Parse(Request{Shape: ShapeOther, Body: body, Window: func() string { return "WINDOW:" + string(body) }})
	if !p.Unparsed || len(p.Messages) != 1 || len(p.Messages[0].Parts) != 1 {
		t.Fatalf("parsed = %+v", p)
	}
	part := p.Messages[0].Parts[0]
	if part.Kind != KindUserText || !strings.HasPrefix(part.Text, "WINDOW:") {
		t.Fatalf("part = %+v", part)
	}
}

func TestParse_MalformedFallsBackUnparsed(t *testing.T) {
	body := fixture(t, "malformed.json")
	for _, shape := range []string{ShapeMessages, ShapeResponses} {
		p := Parse(Request{Shape: shape, Body: body, Window: func() string { return string(body) }})
		if !p.Unparsed || len(p.Messages) != 1 || p.Messages[0].Parts[0].Text != string(body) {
			t.Fatalf("%s: parsed = %+v", shape, p)
		}
	}
	if p := Parse(Request{Shape: ShapeMessages}); !p.Unparsed || len(p.Messages) != 0 {
		t.Fatalf("an empty body must parse to nothing: %+v", p)
	}
}

func TestCanonical_KeyOrderInvariant(t *testing.T) {
	a, err := CanonicalJSON([]byte(`{"b":{"y":2,"x":[3,1]},"a":"<tag> & 1.50"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := CanonicalJSON(map[string]any{"a": "<tag> & 1.50", "b": map[string]any{"x": []any{3, 1}, "y": 2}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":"<tag> & 1.50","b":{"x":[3,1],"y":2}}`
	if string(a) != want || string(b) != want {
		t.Fatalf("canonical = %s / %s, want %s", a, b, want)
	}
	if n, _ := CanonicalJSON([]byte(`{"n":1.0e2}`)); string(n) != `{"n":1.0e2}` {
		t.Fatalf("numbers must keep their literal form: %s", n)
	}
	if Digest(a) != Digest(b) || len(Digest(a)) != 64 {
		t.Fatal("digest mismatch")
	}
	if _, err := CanonicalJSON([]byte(`{`)); err == nil {
		t.Fatal("malformed input must error")
	}
}
