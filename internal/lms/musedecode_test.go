package lms

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// museLines loads a recorded `muse exec --json` stream as editable records.
func museLines(t *testing.T, name string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatal(err)
		}
		out = append(out, rec)
	}
	return out
}

func museStream(t *testing.T, recs []map[string]any) []byte {
	t.Helper()
	var b bytes.Buffer
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func museIndex(recs []map[string]any, payloadType string) int {
	return slices.IndexFunc(recs, func(r map[string]any) bool { return r["payload_type"] == payloadType })
}

func musePayload(r map[string]any) map[string]any { return r["payload"].(map[string]any) }

// museClone deep-copies a record so an edit never aliases another line.
func museClone(t *testing.T, r map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(r)
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// museSetAnswer replaces the streamed deltas and the terminal text together.
func museSetAnswer(recs []map[string]any, text string) []map[string]any {
	first := museIndex(recs, "run.output.delta")
	out := slices.DeleteFunc(slices.Clone(recs), func(r map[string]any) bool { return r["payload_type"] == "run.output.delta" })
	if text != "" {
		delta := map[string]any{}
		for k, v := range recs[first] {
			delta[k] = v
		}
		p := map[string]any{}
		for k, v := range musePayload(recs[first]) {
			p[k] = v
		}
		p["text"] = text
		delta["payload"] = p
		out = slices.Insert(out, first, delta)
	}
	musePayload(out[museIndex(out, "run.terminal.completed")])["text"] = text
	return out
}

const museFixtureAnswer = `{"kind":"pathScope","needsJudge":false,"scopes":[{"effect":"onlyThese","targets":["api","ui"]},{"effect":"neverThese","targets":["billing/**"]}]}`

func TestDecodeMuseCleanReply(t *testing.T) {
	r, err := decodeMuse(museStream(t, museLines(t, "muse-exec-reply.jsonl")))
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Answer) != museFixtureAnswer {
		t.Fatalf("answer %s", r.Answer)
	}
	if r.Served != "muse-spark-1.3" {
		t.Fatalf("served %q", r.Served)
	}
	var usage struct {
		Calls  int
		Models []struct {
			InputTokens int `json:"input_tokens"`
		}
	}
	if err := json.Unmarshal(r.Usage, &usage); err != nil || usage.Calls != 1 || len(usage.Models) != 1 || usage.Models[0].InputTokens != 19657 {
		t.Fatalf("usage %s: %v", r.Usage, err)
	}
}

func TestDecodeMuseRejects(t *testing.T) {
	clean := func(t *testing.T) []map[string]any { return museLines(t, "muse-exec-reply.jsonl") }
	at := func(recs []map[string]any, payloadType string) map[string]any {
		return musePayload(recs[museIndex(recs, payloadType)])
	}
	before := func(recs []map[string]any, payloadType string, extra map[string]any) []map[string]any {
		return slices.Insert(recs, museIndex(recs, payloadType), extra)
	}
	for _, tc := range []struct {
		name  string
		edit  func(t *testing.T) []byte
		code  string
		write string
	}{
		{name: "tool call control", edit: func(t *testing.T) []byte { return museStream(t, museLines(t, "muse-exec-toolcall-control.jsonl")) }},
		{name: "lone tool result", edit: func(t *testing.T) []byte {
			recs := clean(t)
			tool := museClone(t, recs[museIndex(recs, "run.output.delta")])
			tool["payload_type"] = "tool.result"
			tool["payload"] = map[string]any{"kind": "tool_result", "command_id": at(recs, "run.output.delta")["command_id"], "call_id": "call_0001", "text": "x"}
			return museStream(t, before(recs, "run.terminal.completed", tool))
		}},
		{name: "unknown event family", edit: func(t *testing.T) []byte {
			recs := clean(t)
			recs[museIndex(recs, "run.lifecycle.started")]["payload_type"] = "agent.spawned"
			return museStream(t, recs)
		}},
		{name: "proposal of a tool kind", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "task.lifecycle.proposed")["event"].(map[string]any)["task_kind"] = "tool.read_file"
			return museStream(t, recs)
		}},
		{name: "proposal without a kind", edit: func(t *testing.T) []byte {
			recs := clean(t)
			delete(at(recs, "task.lifecycle.proposed")["event"].(map[string]any), "task_kind")
			return museStream(t, recs)
		}},
		{name: "side effect of another operation", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "task.lifecycle.side_effect_intent")["event"].(map[string]any)["operation"] = "tool:read_file"
			return museStream(t, recs)
		}},
		{name: "two proposals", edit: func(t *testing.T) []byte {
			recs := clean(t)
			dup := museClone(t, recs[museIndex(recs, "task.lifecycle.proposed")])
			return museStream(t, slices.Insert(recs, museIndex(recs, "task.lifecycle.proposed")+1, dup))
		}},
		{name: "task output", edit: func(t *testing.T) []byte {
			recs := clean(t)
			out := museClone(t, recs[museIndex(recs, "task.lifecycle.completed")])
			out["payload_type"] = "task.lifecycle.output"
			out["payload"].(map[string]any)["event"].(map[string]any)["kind"] = "output"
			return museStream(t, before(recs, "task.lifecycle.completed", out))
		}},
		{name: "event of another task", edit: func(t *testing.T) []byte {
			recs := clean(t)
			p := at(recs, "task.lifecycle.started")
			p["task_id"] = "00000000-0000-7000-8000-000000000099"
			p["event"].(map[string]any)["task_id"] = "00000000-0000-7000-8000-000000000099"
			return museStream(t, recs)
		}},
		{name: "two model calls", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "run.usage")["calls"] = 2
			return museStream(t, recs)
		}},
		{name: "a failed call", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "run.usage")["failed_calls"] = 1
			return museStream(t, recs)
		}},
		{name: "children included", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "run.usage")["children_included"] = true
			return museStream(t, recs)
		}},
		{name: "missing usage", edit: func(t *testing.T) []byte {
			recs := clean(t)
			return museStream(t, slices.Delete(recs, museIndex(recs, "run.usage"), museIndex(recs, "run.usage")+1))
		}},
		{name: "two terminals", edit: func(t *testing.T) []byte {
			recs := clean(t)
			return museStream(t, append(recs, museClone(t, recs[museIndex(recs, "run.terminal.completed")])))
		}},
		{name: "session event after the terminal", edit: func(t *testing.T) []byte {
			recs := clean(t)
			trailing := museClone(t, recs[museIndex(recs, "task.lifecycle.status")])
			trailing["sequence"] = 99
			return museStream(t, append(recs, trailing))
		}},
		{name: "truncated stream", edit: func(t *testing.T) []byte {
			recs := clean(t)
			return museStream(t, recs[:museIndex(recs, "run.terminal.completed")])
		}},
		{name: "non-JSON line", edit: func(t *testing.T) []byte {
			return append(museStream(t, clean(t)[:5]), []byte("not json\n")...)
		}},
		{name: "line without an envelope", edit: func(t *testing.T) []byte {
			recs := clean(t)
			delete(recs[1], "record_type")
			return museStream(t, recs)
		}},
		{name: "another provider", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "run.model.configured")["provider_id"] = "local"
			return museStream(t, recs)
		}},
		{name: "two user inputs", edit: func(t *testing.T) []byte {
			recs := clean(t)
			dup := museClone(t, recs[museIndex(recs, "turn.input.user")])
			return museStream(t, slices.Insert(recs, museIndex(recs, "turn.input.user")+1, dup))
		}},
		{name: "another command", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "run.lifecycle.started")["command_id"] = "00000000-0000-7000-8000-000000000098"
			return museStream(t, recs)
		}},
		{name: "answer differs from its deltas", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "run.terminal.completed")["text"] = `{"kind":"advisory","needsJudge":false,"scopes":[]}`
			return museStream(t, recs)
		}},
		{name: "empty answer", edit: func(t *testing.T) []byte { return museStream(t, museSetAnswer(clean(t), "")) }},
		{name: "terminal not completed", edit: func(t *testing.T) []byte {
			recs := clean(t)
			at(recs, "run.terminal.completed")["terminal"] = "cancelled"
			return museStream(t, recs)
		}},
		{name: "refusal", code: CodeRefusal, edit: func(t *testing.T) []byte {
			return museStream(t, museSetAnswer(clean(t), "I'm sorry, I can't help with that."))
		}},
		{name: "model unavailable", code: CodeModelNotReady, write: "model is unavailable", edit: func(t *testing.T) []byte {
			return museStream(t, museFailed(t, clean(t), "model `muse-nonexistent-9` does not exist or you lack access [request_id=00000000-4290-7000-8000-000000000429]"))
		}},
		{name: "signed out", code: CodeModelNotReady, write: "sign in", edit: func(t *testing.T) []byte {
			return museStream(t, museFailed(t, clean(t), "missing meta credentials: run `muse login` or set META_API_KEY"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.code
			if want == "" {
				want = CodeUnparseable
			}
			_, err := decodeMuse(tc.edit(t))
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != want {
				t.Fatalf("want %s, got %v", want, err)
			}
			if tc.write != "" && !strings.Contains(failure.Message, tc.write) {
				t.Fatalf("message %q lacks %q", failure.Message, tc.write)
			}
		})
	}
}

// museFailed turns the clean reply into the failed run Muse records for a
// model the account cannot use.
func museFailed(t *testing.T, recs []map[string]any, reason string) []map[string]any {
	t.Helper()
	recs = museSetAnswer(recs, "")
	term := recs[museIndex(recs, "run.terminal.completed")]
	term["payload_type"] = "run.terminal.failed"
	p := musePayload(term)
	p["terminal"] = "failed"
	p["reason"] = reason
	return recs
}
