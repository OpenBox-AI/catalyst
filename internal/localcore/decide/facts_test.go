package decide

import (
	"encoding/json"
	"strings"
	"testing"
)

const validFacts = `{
 "facts_version": 1,
 "action_id": "11111111-1111-4111-8111-111111111111",
 "attempt_id": "22222222-2222-4222-8222-222222222222",
 "repo": "github.com/example-co/example-fe",
 "pack": {"generation": 7, "policy_hash": "` + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `", "etag": "\"` + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" + `\""},
 "coverage": "complete",
 "results": [
  {"rule_uid": "33333333-3333-4333-8333-333333333333", "rule_revision_uid": "44444444-4444-4444-8444-444444444444",
   "result": "violation", "occurrences": [{"path": "src/a.ts", "fingerprint": "` + "1111111111111111111111111111111111111111111111111111111111111111" + `"}]},
  {"rule_uid": "55555555-5555-4555-8555-555555555555", "rule_revision_uid": "66666666-6666-4666-8666-666666666666",
   "result": "unavailable", "reason_code": "opaque_shell_write"}
 ],
 "host": {"managed_settings": true},
 "session": {"branch": "feat/x", "ticket_key": "DEMO-1073", "ticket_read": true, "first_mutation": true}
}`

func mutate(t *testing.T, edit func(m map[string]any)) json.RawMessage {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(validFacts), &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func results(m map[string]any) []any { return m["results"].([]any) }
func result(m map[string]any, i int) map[string]any {
	return results(m)[i].(map[string]any)
}

func TestParseFacts_ValidObjectRoundTrips(t *testing.T) {
	f, code := ParseFacts(json.RawMessage(validFacts))
	if code != "" {
		t.Fatalf("valid facts refused: %s", code)
	}
	d := f.DeciderFacts()
	if d.PackGeneration != 7 || len(d.Results) != 2 || d.ManagedSettings == nil || !*d.ManagedSettings ||
		d.Results[0].Occurrences[0].Path != "src/a.ts" || f.HostProvider() != "claude-code" {
		t.Fatalf("decider facts %+v", d)
	}
}

func TestParseFacts_RefusesEverythingOutsideTheClosedSchema(t *testing.T) {
	cases := map[string]json.RawMessage{
		"empty object":  json.RawMessage(`{}`),
		"array":         json.RawMessage(`[]`),
		"null":          json.RawMessage(`null`),
		"trailing data": json.RawMessage(validFacts + ` {}`),
		"unknown top-level key": mutate(t, func(m map[string]any) {
			m["constraint_decision"] = map[string]any{"verdict": 0}
		}),
		"unknown nested key": mutate(t, func(m map[string]any) { result(m, 0)["matched_value"] = "#fff" }),
		"null required":      mutate(t, func(m map[string]any) { m["results"] = nil }),
		"missing results":    mutate(t, func(m map[string]any) { delete(m, "results") }),
		"uppercase uuid": mutate(t, func(m map[string]any) {
			m["action_id"] = "AAAAAAAA-1111-4111-8111-111111111111"
		}),
		"wrong version":       mutate(t, func(m map[string]any) { m["facts_version"] = 2 }),
		"fractional gen":      mutate(t, func(m map[string]any) { m["pack"].(map[string]any)["generation"] = 7.5 }),
		"zero generation":     mutate(t, func(m map[string]any) { m["pack"].(map[string]any)["generation"] = 0 }),
		"unquoted etag":       mutate(t, func(m map[string]any) { m["pack"].(map[string]any)["etag"] = strings.Repeat("b", 64) }),
		"uppercase repo":      mutate(t, func(m map[string]any) { m["repo"] = "github.com/OpenBox/fe" }),
		"unknown coverage":    mutate(t, func(m map[string]any) { m["coverage"] = "most" }),
		"free-text reason":    mutate(t, func(m map[string]any) { result(m, 1)["reason_code"] = "the shell wrote somewhere" }),
		"unknown result":      mutate(t, func(m map[string]any) { result(m, 0)["result"] = "fail" }),
		"duplicate rule":      mutate(t, func(m map[string]any) { m["results"] = append(results(m), result(m, 0)) }),
		"occurrences on pass": mutate(t, func(m map[string]any) { result(m, 0)["result"] = "pass" }),
		"duplicate occurrence": mutate(t, func(m map[string]any) {
			o := result(m, 0)["occurrences"].([]any)
			result(m, 0)["occurrences"] = append(o, o[0])
		}),
		"absolute path":     occPath(t, "/etc/passwd"),
		"escaping path":     occPath(t, "src/../../etc/passwd"),
		"dot segment":       occPath(t, "./src/a.ts"),
		"backslash path":    occPath(t, `src\a.ts`),
		"empty segment":     occPath(t, "src//a.ts"),
		"control character": occPath(t, "src/a\x01.ts"),
		"short fingerprint": mutate(t, func(m map[string]any) {
			result(m, 0)["occurrences"].([]any)[0].(map[string]any)["fingerprint"] = "abc"
		}),
		"negative count": mutate(t, func(m map[string]any) {
			result(m, 0)["occurrences"].([]any)[0].(map[string]any)["count_after"] = -1
		}),
		"lowercase ticket":   mutate(t, func(m map[string]any) { m["session"].(map[string]any)["ticket_key"] = "demo-1" }),
		"short continuation": mutate(t, func(m map[string]any) { m["continuation"] = "abc" }),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if f, code := ParseFacts(raw); f != nil || code != FactsErrMalformed {
				t.Fatalf("ParseFacts = %v, %q; want malformed", f, code)
			}
		})
	}
}

func occPath(t *testing.T, p string) json.RawMessage {
	return mutate(t, func(m map[string]any) {
		result(m, 0)["occurrences"].([]any)[0].(map[string]any)["path"] = p
	})
}

func TestParseFacts_SixteenKiBBoundary(t *testing.T) {
	base := json.RawMessage(validFacts)
	pad := MaxFactsBytes - len(base)
	atLimit := append(append(json.RawMessage{}, base[:len(base)-1]...), []byte(strings.Repeat(" ", pad)+"}")...)
	if len(atLimit) != MaxFactsBytes {
		t.Fatalf("fixture is %d bytes", len(atLimit))
	}
	if _, code := ParseFacts(atLimit); code != "" {
		t.Fatalf("a 16 KiB object was refused: %s", code)
	}
	over := append(append(json.RawMessage{}, atLimit[:len(atLimit)-1]...), []byte(" }")...)
	if _, code := ParseFacts(over); code != FactsErrTooLarge {
		t.Fatalf("a 16 KiB + 1 object = %q, want too large", code)
	}
}

func TestInputDigest_BindsTheInputNotTheAttempt(t *testing.T) {
	f, _ := ParseFacts(json.RawMessage(validFacts))
	in := json.RawMessage(`{"tool":"Edit","file_path":"src/a.ts"}`)
	base := InputDigest("Edit", in, f)
	if got := InputDigest("Edit", json.RawMessage(" {\"tool\": \"Edit\", \"file_path\": \"src/a.ts\"} "), f); got != base {
		t.Fatal("whitespace changed the input digest")
	}
	retry := *f
	retry.ActionID, retry.AttemptID = "77777777-7777-4777-8777-777777777777", "88888888-8888-4888-8888-888888888888"
	if InputDigest("Edit", in, &retry) != base {
		t.Fatal("a new action or attempt of the same input must keep the digest")
	}
	if InputDigest("Write", in, f) == base || InputDigest("Edit", json.RawMessage(`{"tool":"Edit","file_path":"src/b.ts"}`), f) == base {
		t.Fatal("a different activity or input must change the digest")
	}
	moved := mutate(t, func(m map[string]any) {
		result(m, 0)["occurrences"].([]any)[0].(map[string]any)["path"] = "src/b.ts"
	})
	g, _ := ParseFacts(moved)
	if InputDigest("Edit", in, g) == base {
		t.Fatal("a different occurrence must change the digest")
	}
	if FactsDigest(nil) != FactsDigest(json.RawMessage("null")) || FactsDigest(json.RawMessage(validFacts)) == FactsDigest(nil) {
		t.Fatal("facts digest")
	}
}
