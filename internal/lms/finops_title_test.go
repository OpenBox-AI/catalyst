package lms

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestFinopsTitleInputIsCappedAndRedacted(t *testing.T) {
	// A synthetic credential-shaped canary; it is not a credential.
	canary := "ghp_" + strings.Repeat("Z", 36)
	long := "Rotate " + canary + " then " + strings.Repeat("é", FinopsTitleInputBytes)
	b, err := Prepare(OpFinopsTitle, FinopsTitlePayload{Context: long})
	if err != nil {
		t.Fatal(err)
	}
	var input FinopsTitlePayload
	if err := json.Unmarshal([]byte(b.Input), &input); err != nil {
		t.Fatalf("input is not the payload: %v", err)
	}
	if len(input.Context) > FinopsTitleInputBytes || !utf8.ValidString(input.Context) {
		t.Fatalf("input context is %d bytes, valid UTF-8 %v", len(input.Context), utf8.ValidString(input.Context))
	}
	if strings.Contains(b.Input, canary) {
		t.Fatal("input was not redacted")
	}
	if !strings.HasPrefix(input.Context, "Rotate ") {
		t.Fatalf("opening text dropped: %.40q", input.Context)
	}
	// A secret straddling the cap is redacted before the cut.
	straddle := strings.Repeat("a", FinopsTitleInputBytes-10) + " " + canary
	b, err = Prepare(OpFinopsTitle, FinopsTitlePayload{Context: straddle})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.Input, canary[:12]) {
		t.Fatal("a secret cut by the cap reached the model")
	}
	for _, bad := range []string{"", "   \n"} {
		if _, err := Prepare(OpFinopsTitle, FinopsTitlePayload{Context: bad}); err == nil {
			t.Fatalf("accepted empty context %q", bad)
		}
	}
}

func TestFinopsTitleOutputIsShortAndValidated(t *testing.T) {
	b, err := Prepare(OpFinopsTitle, FinopsTitlePayload{Context: "fix the flaky login test on CI please"})
	if err != nil {
		t.Fatal(err)
	}
	canary := "ghp_" + strings.Repeat("Q", 36)
	for _, tc := range []struct {
		name, answer, want string
		valid              bool
	}{
		{"short", `{"title":"Fix flaky login test"}`, "Fix flaky login test", true},
		{"empty abstains", `{"title":""}`, "", true},
		{"trimmed", `{"title":"  Fix flaky login test.  "}`, "Fix flaky login test", true},
		{"quoted", `{"title":"\"Fix flaky login test\""}`, "Fix flaky login test", true},
		{"sixty runes", `{"title":"` + strings.Repeat("é", 60) + `"}`, strings.Repeat("é", 60), true},
		{"too long", `{"title":"` + strings.Repeat("x", 61) + `"}`, "", false},
		{"newline", `{"title":"Fix\nlogin"}`, "", false},
		{"code fence", "{\"title\":\"```go\"}", "", false},
		{"invalid JSON", `{"title":`, "", false},
		{"extra field", `{"title":"Fix","reason":"x"}`, "", false},
		{"not a string", `{"title":7}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := b.Normalize([]byte(tc.answer))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
			if !tc.valid {
				return
			}
			var out FinopsTitleResult
			if err := r.Decode(&out); err != nil {
				t.Fatal(err)
			}
			if out.Title != tc.want {
				t.Fatalf("title %q, want %q", out.Title, tc.want)
			}
		})
	}
	r, err := b.Normalize([]byte(`{"title":"Rotate ` + canary + `"}`))
	if err == nil && bytes.Contains(r, []byte(canary)) {
		t.Fatal("output was not redacted")
	}
}

func TestFinopsTitleDeadlineAndPrivateGuard(t *testing.T) {
	called := 0
	c := Client{Respond: func(ctx context.Context, r Request) (Result, error) {
		called++
		deadline, _ := ctx.Deadline()
		if time.Until(deadline) > DefaultDeadline || r.BudgetMS > 15000 {
			t.Error("title exceeded the FinOps deadline")
		}
		if bytes.Contains(r.Payload, []byte("ghp_")) {
			t.Error("replay seam received unredacted input")
		}
		return Result(`{"title":"Fix login"}`), nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	got, err := c.TitleFinops(ctx, testSession("title"), FinopsTitlePayload{Context: "fix login ghp_" + strings.Repeat("Z", 36)})
	if err != nil || got.Title != "Fix login" {
		t.Fatalf("title %+v %v", got, err)
	}
	if _, err := c.TitleFinops(WithPrivate(ctx, true), testSession("private"), FinopsTitlePayload{Context: "fix login"}); err == nil {
		t.Fatal("private evidence accepted")
	}
	if called != 1 {
		t.Fatalf("respond calls=%d", called)
	}
	if err := (Request{V: ProtocolVersion, ID: "x", Session: testSession("s"), Op: OpFinopsTitle, BudgetMS: 15001, Payload: json.RawMessage(`{}`)}).Validate(); err == nil {
		t.Fatal("title budget above the FinOps cap accepted")
	}
}

func TestFinopsTitleCodexSchemaDropsLocalOnlyKeywords(t *testing.T) {
	fixtureCLI(t, Codex, "exit 0")
	b, err := Prepare(OpFinopsTitle, FinopsTitlePayload{Context: "fix login"})
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := cliCommand(t.Context(), BuiltinPair(Codex), b, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i, arg := range cmd.Args {
		if arg == "--output-schema" && i+1 < len(cmd.Args) {
			wire, err := os.ReadFile(cmd.Args[i+1])
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(wire, []byte("maxLength")) {
				t.Fatalf("local-only keyword sent to Codex: %s", wire)
			}
			if !bytes.Contains(b.Schema, []byte("maxLength")) {
				t.Fatal("local schema lost its length bound")
			}
			return
		}
	}
	t.Fatal("no output schema sent to Codex")
}

func TestLowestEffortPerProviderVocabulary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		efforts []string
		current string
		want    string
	}{
		{"claude", []string{ModelDefault, "low", "medium", "high", "xhigh", "max"}, "high", "low"},
		{"codex floors at low", []string{ModelDefault, "minimal", "low", "medium", "high"}, "high", "low"},
		{"codex none floors at low", []string{"high", "none", "low"}, "high", "low"},
		{"muse", []string{ModelDefault, "low", "xhigh"}, "xhigh", "low"},
		{"nothing at or above low keeps the saved effort", []string{"none", "minimal"}, "minimal", "minimal"},
		{"lowest above the floor", []string{"none", "medium", "high"}, "high", "medium"},
		{"unknown names keep the saved effort", []string{ModelDefault, "turbo"}, "high", "high"},
		{"no list keeps the saved effort", nil, ModelDefault, ModelDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := lowestEffort(tc.efforts, tc.current); got != tc.want {
				t.Fatalf("lowestEffort(%v, %q) = %q, want %q", tc.efforts, tc.current, got, tc.want)
			}
		})
	}
}

func TestLowestEffortReadsTheProviderCatalog(t *testing.T) {
	models := `{"models":[{"slug":"gpt-6-luna","visibility":"list","supported_reasoning_levels":[{"effort":"minimal"},{"effort":"low"},{"effort":"high"}]}]}`
	fixtureCLI(t, Codex, "cat <<'OPENBOX_EOF'\n"+models+"\nOPENBOX_EOF")
	got := LowestEffort(t.Context(), Selection{Provider: Codex, Model: "gpt-6-luna", Effort: "high"})
	if got != (Selection{Provider: Codex, Model: "gpt-6-luna", Effort: "low"}) {
		t.Fatalf("selection %+v", got)
	}
	// A model the catalog does not list keeps its saved effort.
	if got := LowestEffort(t.Context(), Selection{Provider: Codex, Model: "other", Effort: "high"}); got.Effort != "high" {
		t.Fatalf("unlisted model changed effort: %+v", got)
	}
	// A selection with a reason is returned untouched.
	missing := Selection{Reason: MissingDefaultReason}
	if got := LowestEffort(t.Context(), missing); got != missing {
		t.Fatalf("missing default changed: %+v", got)
	}
}

func TestFinopsTitleFramesValidateAgainstProtocolSchema(t *testing.T) {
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
	frame := func(budget int) []byte {
		payload, _ := json.Marshal(FinopsTitlePayload{Context: "fix the login test"})
		b, _ := json.Marshal(Request{V: ProtocolVersion, ID: "title-request", Session: testSession("title-session"), Op: OpFinopsTitle, BudgetMS: budget, Payload: payload})
		return b
	}
	for _, tc := range []struct {
		def   string
		data  []byte
		valid bool
	}{
		{"request", frame(15000), true},
		{"request", frame(15001), false},
		{"finopsTitleResult", []byte(`{"title":"Fix login test"}`), true},
		{"finopsTitleResult", []byte(`{"title":"` + strings.Repeat("x", 61) + `"}`), false},
	} {
		sch, err := c.Compile(url + "#/$defs/" + tc.def)
		if err != nil {
			t.Fatal(err)
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(tc.data))
		if err != nil {
			t.Fatal(err)
		}
		if err := sch.Validate(value); (err == nil) != tc.valid {
			t.Fatalf("%s %s: valid=%v error=%v", tc.def, tc.data, tc.valid, err)
		}
	}
}
