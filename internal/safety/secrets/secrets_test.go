package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Fixture secrets are built in code so no literal token sits in the source.
var (
	githubToken = "ghp_" + strings.Repeat("Zq7T", 9)
	npmToken    = "npm_" + strings.Repeat("k3v9x2", 6)
	openAIKey   = "sk-proj-" + strings.Repeat("Ab3dE", 8)
)

func fakeFP(kind, match string) (string, string, error) {
	return kind + "#" + reverse(match), "test-key", nil
}

func reverse(s string) string {
	b := []byte(s)
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
	return string(b)
}

func TestDetect_SpansRecovered(t *testing.T) {
	text := "first " + githubToken + " then npm token " + npmToken + "\nend"
	hits := Detect(text)
	got := map[string]string{}
	for _, h := range hits {
		got[h.Category] = h.Span
	}
	if got["github_token"] != githubToken {
		t.Errorf("format-rule span: got %q (all %v)", got["github_token"], hits)
	}
	if got["npm-access-token"] != npmToken {
		t.Errorf("gitleaks-rule span: got %q (all %v)", got["npm-access-token"], hits)
	}
	if len(hits) != 2 {
		t.Errorf("want 2 hits, got %d", len(hits))
	}
	// A placeholder already in the text is not a secret.
	if hits := Detect("value: ${OPENBOX_REDACTED_AWS_KEY} and " + githubToken); len(hits) != 1 || hits[0].Span != githubToken {
		t.Errorf("pre-redacted placeholder: %v", hits)
	}
	// An assignment keeps its key; only the value is the span.
	hits = Detect("password=hunter2hunter2 ok")
	if len(hits) != 1 || hits[0].Category != "secret_assignment" || hits[0].Span != "hunter2hunter2" {
		t.Errorf("assignment: %v", hits)
	}
}

func TestDetect_NoHitNoAlloc(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not stable under the race detector; the non-race CI run covers this")
	}
	clean := strings.Repeat("plain words and numbers 12345 ", 40)
	if hits := Detect(clean); hits != nil {
		t.Fatalf("want nil, got %v", hits)
	}
	r := decision.NewRedactor()
	base := testing.AllocsPerRun(20, func() { r.RedactText(clean) })
	got := testing.AllocsPerRun(20, func() { Detect(clean) })
	if got > base {
		t.Fatalf("Detect allocates beyond the scanner on clean text: %.0f > %.0f", got, base)
	}
}

func TestRedactionPass_SharedWithEgress(t *testing.T) {
	text := "k " + githubToken + " and " + npmToken + " password=hunter2hunter2"
	red, cats, _ := decision.NewRedactor().RedactText(text)
	if got, want := DetectRedacted(text, red, cats), Detect(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("DetectRedacted %v != Detect %v", got, want)
	}
	calls := 0
	r := decision.NewRedactor()
	ctx := WithRedaction(context.Background(), func(s string) (string, []string, bool) {
		calls++
		return r.RedactText(s)
	})
	in := tool("Write", map[string]string{"file_path": "/w/a.py", "content": text})
	got := (&ToolCallCheck{Fingerprint: fakeFP}).Evaluate(ctx, in)
	want := (&ToolCallCheck{Fingerprint: fakeFP}).Evaluate(context.Background(), in)
	if calls != 1 || !reflect.DeepEqual(got, want) {
		t.Fatalf("shared pass: calls=%d\n got %+v\nwant %+v", calls, got, want)
	}
	if got := (&PromptCheck{Fingerprint: fakeFP}).Evaluate(ctx, check.Input{Prompt: text}); calls != 2 || len(got) != 3 {
		t.Fatalf("prompt through the shared pass: calls=%d %+v", calls, got)
	}
}

func bash(cmd string) check.Input {
	raw, _ := json.Marshal(map[string]string{"command": cmd})
	return check.Input{Checkpoint: check.CheckpointToolCall, Tool: "Bash", ToolName: "Bash", Kind: check.KindShell, Input: raw, Cwd: "/w", Home: "/h"}
}

func tool(name string, in any) check.Input {
	raw, _ := json.Marshal(in)
	return check.Input{Checkpoint: check.CheckpointToolCall, Tool: name, ToolName: name, Kind: check.KindOf(name), Input: raw, Cwd: "/w", Home: "/h"}
}

func TestToolCall_BashPlantedKey(t *testing.T) {
	c := &ToolCallCheck{Fingerprint: fakeFP}
	got := c.Evaluate(context.Background(), bash("export OPENAI_API_KEY="+openAIKey+" && npm test"))
	if len(got) != 1 || got[0].Rule != "secret_in_tool_call/ai_api_key" || got[0].Grade != check.GradeProven {
		t.Fatalf("got %+v", got)
	}
	if got[0].Fingerprint != "secret:ai_api_key#"+reverse(openAIKey) || got[0].Path != "tool_input.command" {
		t.Fatalf("fingerprint or path: %+v", got[0])
	}
	if strings.Contains(got[0].Display(), "sk-proj") {
		t.Fatalf("display carries the secret: %s", got[0].Display())
	}
	if got := c.Evaluate(context.Background(), bash("npm test")); len(got) != 0 {
		t.Fatalf("clean command: %+v", got)
	}
	if got := c.Evaluate(context.Background(), bash("echo "+strings.Repeat("x", 9000))); len(got) != 0 {
		t.Fatalf("a long clean command is scanned, not unscanned: %+v", got)
	}
	huge := bash("echo " + strings.Repeat("x", maxScan))
	if got := c.Evaluate(context.Background(), huge); len(got) != 1 || got[0].Grade != check.GradeUnknown || got[0].Rule != "secret_in_tool_call/unscanned" || got[0].Reason != "command over 1 MiB" {
		t.Fatalf("over the cap: %+v", got)
	}
}

// The block and the redaction come from one scan, so they agree on a URL
// password: a reference or a known placeholder sent to this machine alone is
// neither blocked nor redacted; a remote host, a name that is loopback only
// by the resolver's say-so (host.docker.internal), or any other password,
// short or not, is both.
func TestToolCall_URLPasswordBlockAndRedactionAgree(t *testing.T) {
	c := &ToolCallCheck{Fingerprint: fakeFP}
	r := decision.NewRedactor()
	for _, tc := range []struct {
		cmd    string
		secret bool
	}{
		{"psql postgres://postgres:password@localhost:5432/app -c 'select 1'", false},
		{"docker run -e DATABASE_URL=postgres://app:${PGPASSWORD}@localhost/app img", false},
		{"docker run -e DATABASE_URL=postgres://app:${PGPASSWORD}@host.docker.internal/app img", true},
		{"psql postgres://admin:Zq3!x9L@localhost:5432/prod -c 'select 1'", true},
		{"psql postgres://postgres:password@db.example.com:5432/app -c 'select 1'", true},
		{"psql postgres://postgres:Xq7!v9Lw2Rz@localhost:5432/app -c 'select 1'", true},
	} {
		got := c.Evaluate(context.Background(), bash(tc.cmd))
		_, _, redacted := r.RedactText(tc.cmd)
		blocked := len(got) == 1 && got[0].Rule == "secret_in_tool_call/url_password"
		if blocked != tc.secret || redacted != tc.secret || len(got) > 1 || (len(got) == 1 && !blocked) {
			t.Errorf("%q: blocked=%v redacted=%v results=%+v, want both %v", tc.cmd, blocked, redacted, got, tc.secret)
		}
	}
}

// Every input up to the cap is scanned whole: a secret at the start, the
// middle, the end, or straddling a window's edge of a 40 KiB here-document
// is caught, once.
func TestToolCall_ScansTheWholeInput(t *testing.T) {
	c := &ToolCallCheck{Fingerprint: fakeFP}
	const size = 40 << 10
	filler := strings.Repeat("the quick brown fox jumps over the lazy dog\n", size/44+1)[:size]
	for name, at := range map[string]int{
		"start":                          0,
		"middle":                         size / 2,
		"end":                            size - len(githubToken),
		"across the first window's end":  scanWindow - len(githubToken)/2,
		"across the next window's start": scanStride - len(githubToken)/2,
	} {
		t.Run(name, func(t *testing.T) {
			planted := " " + githubToken + " "
			at = min(at, size-len(planted))
			body := filler[:at] + planted + filler[at+len(planted):]
			got := c.Evaluate(context.Background(), bash("cat > notes.md <<'EOF'\n"+body+"\nEOF"))
			if len(got) != 1 || got[0].Rule != "secret_in_tool_call/github_token" || got[0].Grade != check.GradeProven {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// The windows cover every byte, overlap by more than any secret, and cut on
// rune boundaries.
func TestScanWindowsCoverEveryByte(t *testing.T) {
	text := strings.Repeat("é", 50<<10) // two bytes a rune: 100 KiB
	var spans [][2]int
	scanWindows(text, func(w string) []Hit {
		if !utf8.ValidString(w) || len(w) > scanWindow {
			t.Fatalf("window of %d bytes, valid %v", len(w), utf8.ValidString(w))
		}
		spans = append(spans, [2]int{0, len(w)})
		return nil
	})
	total, overlap := 0, scanWindow-scanStride
	for i, s := range spans {
		total += s[1]
		if i > 0 {
			total -= overlap
		}
	}
	if len(spans) < 4 || total < len(text)-4 {
		t.Fatalf("%d windows reach %d of %d bytes", len(spans), total, len(text))
	}
	if overlap < 8<<10 {
		t.Fatalf("windows overlap by %d bytes", overlap)
	}
}

func TestToolCall_WriteBodyKey(t *testing.T) {
	c := &ToolCallCheck{Fingerprint: fakeFP}
	in := tool("Write", map[string]string{"file_path": "/w/config.py", "content": "TOKEN = '" + githubToken + "'\n"})
	before := bytes.Clone(in.Input)
	got := c.Evaluate(context.Background(), in)
	if len(got) != 1 || got[0].Rule != "secret_in_tool_call/github_token" || got[0].Path != "/w/config.py" {
		t.Fatalf("got %+v", got)
	}
	if !bytes.Equal(before, in.Input) {
		t.Fatal("the input was changed")
	}
	mcp := tool("mcp__notes__save", map[string]any{"text": "key " + githubToken})
	if got := c.Evaluate(context.Background(), mcp); len(got) != 1 || got[0].Path != "tool_input" {
		t.Fatalf("MCP args: %+v", got)
	}
}

func TestToolCall_EditOldSecretNotNew(t *testing.T) {
	c := &ToolCallCheck{Fingerprint: fakeFP}
	same := tool("Edit", map[string]string{"file_path": "/w/a.py", "old_string": "K = '" + githubToken + "'", "new_string": "K = '" + githubToken + "'  # keep"})
	if got := c.Evaluate(context.Background(), same); len(got) != 0 {
		t.Fatalf("a secret already in the file is not new: %+v", got)
	}
	added := tool("MultiEdit", map[string]any{"file_path": "/w/a.py", "edits": []map[string]string{
		{"old_string": "x = 1", "new_string": "x = '" + npmToken + "'"},
		{"old_string": "K = '" + githubToken + "'", "new_string": "K = '" + githubToken + "'"},
	}})
	got := c.Evaluate(context.Background(), added)
	if len(got) != 1 || got[0].Rule != "secret_in_tool_call/npm-access-token" {
		t.Fatalf("new secret in an edit: %+v", got)
	}
}

func TestPrompt_HoldReason(t *testing.T) {
	c := &PromptCheck{Fingerprint: fakeFP}
	got := c.Evaluate(context.Background(), check.Input{Checkpoint: check.CheckpointAIRequest, Prompt: "my key is " + githubToken})
	if len(got) != 1 || got[0].Rule != "secret_in_prompt/github_token" || got[0].Reason != ReasonPrompt || got[0].Path != "prompt" {
		t.Fatalf("got %+v", got)
	}
	if ReasonPrompt != "Remove it and send again" {
		t.Fatal("prompt reason text changed")
	}
	if got := c.Evaluate(context.Background(), check.Input{Prompt: "no secrets here"}); len(got) != 0 {
		t.Fatalf("clean prompt: %+v", got)
	}
	if got := c.Evaluate(context.Background(), bash("echo "+githubToken)); len(got) != 0 {
		t.Fatalf("a tool call is not a prompt: %+v", got)
	}
}

func TestSecrets_EntropyAndAssignmentAreInferred(t *testing.T) {
	c := &PromptCheck{Fingerprint: fakeFP}
	got := c.Evaluate(context.Background(), check.Input{Prompt: "password=hunter2hunter2 and value = Zx9Qw3Er7Ty1Ui5Op2As8Df4Gh6Jk0L"})
	cats := map[string]check.Grade{}
	for _, r := range got {
		cats[r.Rule] = r.Grade
	}
	for _, rule := range []string{"secret_in_prompt/secret_assignment", "secret_in_prompt/entropy"} {
		grade, ok := cats[rule]
		if !ok {
			t.Errorf("want %s in %v", rule, cats)
		} else if grade != check.GradeInferred {
			t.Errorf("%s graded %q, want inferred", rule, grade)
		}
	}
	for cat, want := range map[string]check.Grade{"entropy": check.GradeInferred, "secret_assignment": check.GradeInferred,
		"github_token": check.GradeProven, "npm-access-token": check.GradeProven, "private_key": check.GradeProven} {
		if got := Grade(cat); got != want {
			t.Errorf("Grade(%q) = %q, want %q", cat, got, want)
		}
	}
	// decision spells the grades as strings (it may not import check): the
	// spellings must stay the same.
	for d, c := range map[string]check.Grade{decision.GradeProven: check.GradeProven, decision.GradeInferred: check.GradeInferred,
		decision.GradeUnknown: check.GradeUnknown} {
		if check.Grade(d) != c {
			t.Errorf("decision grade %q != check grade %q", d, c)
		}
	}
}

// TestSecrets_NoRedactedTextExported: every exported function of the package
// is exercised with planted secrets and no value it returns, at any depth,
// carries redacted text; the source is parsed so a new exported function
// cannot skip this test.
func TestSecrets_NoRedactedTextExported(t *testing.T) {
	exercised := map[string]func() []any{
		"Detect":   func() []any { return []any{Detect("k " + githubToken)} },
		"Grade":    func() []any { return []any{Grade("github_token")} },
		"RuleName": func() []any { return []any{RuleName("1password-secret-key")} },
		"DetectRedacted": func() []any {
			text := "k " + githubToken
			red, cats, _ := decision.NewRedactor().RedactText(text)
			return []any{DetectRedacted(text, red, cats)}
		},
		"Windowed": func() []any {
			hits, cut := Windowed(Detect, "k "+githubToken)
			return []any{hits, cut}
		},
		"WithRedaction":  func() []any { return []any{WithRedaction(context.Background(), nil) != nil} },
		"WithURLSeen":    func() []any { return []any{WithURLSeen(context.Background(), nil) != nil} },
		"PromptCheck.ID": func() []any { return []any{(&PromptCheck{}).ID()} },
		"PromptCheck.Evaluate": func() []any {
			return []any{(&PromptCheck{Fingerprint: fakeFP}).Evaluate(context.Background(), check.Input{Prompt: githubToken + " password=hunter2hunter2"})}
		},
		"ToolCallCheck.ID": func() []any { return []any{(&ToolCallCheck{}).ID()} },
		"ToolCallCheck.Evaluate": func() []any {
			return []any{(&ToolCallCheck{Fingerprint: fakeFP}).Evaluate(context.Background(), bash("echo "+githubToken+" "+npmToken))}
		},
	}
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || !fd.Name.IsExported() {
				continue
			}
			name := fd.Name.Name
			if fd.Recv != nil {
				typ := fd.Recv.List[0].Type
				if st, ok := typ.(*ast.StarExpr); ok {
					typ = st.X
				}
				name = typ.(*ast.Ident).Name + "." + name
			}
			if _, ok := exercised[name]; !ok {
				t.Errorf("exported %s is not exercised by this test", name)
			}
		}
	}
	for name, call := range exercised {
		for _, v := range call() {
			walk(reflect.ValueOf(v), func(s string) {
				if strings.Contains(s, "OPENBOX_REDACTED") || strings.Contains(s, githubToken) || strings.Contains(s, npmToken) {
					t.Errorf("%s returned redacted text or a secret: %q", name, s)
				}
			})
		}
	}
	if raw, _ := os.ReadFile("spans.go"); !bytes.Contains(raw, []byte("RedactText")) {
		t.Error("spans.go no longer calls RedactText; update this test")
	}
}

// walk visits every string reachable from v, unexported fields included,
// except Result.match, which by design holds the span in process.
func walk(v reflect.Value, fn func(string)) {
	switch v.Kind() {
	case reflect.String:
		fn(v.String())
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			walk(v.Elem(), fn)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			walk(v.Index(i), fn)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			walk(k, fn)
			walk(v.MapIndex(k), fn)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type() == reflect.TypeOf(check.Result{}) && v.Type().Field(i).Name == "match" {
				continue
			}
			if v.Type() == reflect.TypeOf(Hit{}) && v.Type().Field(i).Name == "Span" {
				continue
			}
			if v.Type() == reflect.TypeOf(check.Result{}) && v.Type().Field(i).Name == "Fingerprint" {
				continue // the test fingerprinter is reversible on purpose
			}
			walk(v.Field(i), fn)
		}
	}
}

func TestWindows_HeadAndTailOfALongBody(t *testing.T) {
	if hits, cut := Windowed(Detect, "k "+githubToken); cut || len(hits) != 1 {
		t.Fatalf("short body: %v %v", hits, cut)
	}
	long := strings.Repeat("é", 30<<10) // two bytes a rune: 60 KiB
	var w []string
	record := func(s string) []Hit { w = append(w, s); return nil }
	if _, cut := Windowed(record, long); !cut || len(w) != 2 || len(w[0]) > headWindow || len(w[1]) > tailWindow || !utf8.ValidString(w[0]) || !utf8.ValidString(w[1]) {
		t.Fatalf("long body: %d windows, cut %v", len(w), cut)
	}
	// A secret at either end of a long body is found.
	hits, _ := Windowed(Detect, githubToken+" "+long+" "+npmToken)
	if len(hits) != 2 {
		t.Fatalf("hits at the ends: %d", len(hits))
	}
}
