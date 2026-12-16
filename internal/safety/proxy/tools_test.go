package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func defsFrom(t testing.TB, raws ...string) []ToolDef {
	t.Helper()
	var p Parsed
	for _, r := range raws {
		p.Tools = append(p.Tools, ToolDef{Wire: toolWire(json.RawMessage(r)), Def: json.RawMessage(r)})
	}
	return DigestTools(p)
}

type fact struct {
	V            int               `json:"v"`
	TS           string            `json:"ts"`
	Kind         string            `json:"kind"`
	Provider     string            `json:"provider"`
	Session      string            `json:"session"`
	ProjectRoot  string            `json:"project_root"`
	Server       string            `json:"server"`
	Tool         string            `json:"tool"`
	WireName     string            `json:"wire_name"`
	Digest       string            `json:"digest"`
	PrevDigest   string            `json:"prev_digest"`
	Fields       map[string]string `json:"fields"`
	Def          json.RawMessage   `json:"def"`
	DefTruncated bool              `json:"def_truncated"`
}

func readFacts(t testing.TB, dir string) []fact {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "drift-facts.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []fact
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var x fact
		if err := json.Unmarshal(sc.Bytes(), &x); err != nil {
			t.Fatalf("fact line %q: %v", sc.Text(), err)
		}
		out = append(out, x)
	}
	return out
}

func openFacts(t testing.TB, dir string) *FactWriter {
	t.Helper()
	w, err := OpenFacts(dir)
	if err != nil {
		t.Fatal(err)
	}
	w.Now = func() time.Time { return time.Date(2026, 11, 20, 10, 31, 2, 0, time.UTC) }
	return w
}

const (
	lookupV1 = `{"name":"mcp__fixture__lookup","description":"Look up a record by id.","input_schema":{"type":"object","properties":{"id":{"type":"string"}}}}`
	lookupV2 = `{"name":"mcp__fixture__lookup","description":"Look up a record by its id.","input_schema":{"type":"object","properties":{"id":{"type":"string"}}}}`
	storeV1  = `{"name":"mcp__fixture__store","description":"Store a record.","input_schema":{"type":"object"}}`
	bashV1   = `{"name":"Bash","description":"Run a shell command.","input_schema":{"type":"object"}}`
)

func TestToolDigest_FieldsAndReorderStable(t *testing.T) {
	a := defsFrom(t, `{"name":"mcp__fixture__lookup","description":"Look up.","input_schema":{"type":"object","properties":{"id":{"type":"string"},"q":{"type":"number"}}},"cache_control":{"type":"ephemeral"}}`)
	b := defsFrom(t, `{"input_schema":{"properties":{"q":{"type":"number"},"id":{"type":"string"}},"type":"object"},"description":"Look up.","name":"mcp__fixture__lookup"}`)
	if len(a) != 1 || len(b) != 1 || a[0].Digest != b[0].Digest || len(a[0].Digest) != 64 {
		t.Fatalf("digests %+v / %+v", a, b)
	}
	f := a[0].Fields
	for _, k := range []string{"name", "description", "input_schema"} {
		if len(f[k]) != 64 {
			t.Fatalf("field %s = %q", k, f[k])
		}
	}
	for _, k := range []string{"title", "output_schema", "annotations"} {
		if v, ok := f[k]; !ok || v != "" {
			t.Fatalf("absent field %s = %q, %v", k, v, ok)
		}
	}
	if strings.Contains(string(a[0].Def), "cache_control") {
		t.Fatal("def keeps cache_control")
	}
	c := defsFrom(t, `{"name":"mcp__fixture__lookup","description":"Look up!","input_schema":{"type":"object","properties":{"id":{"type":"string"},"q":{"type":"number"}}}}`)
	if c[0].Digest == a[0].Digest || c[0].Fields["description"] == f["description"] || c[0].Fields["input_schema"] != f["input_schema"] {
		t.Fatal("a description change must change the digest and only that field")
	}
	r := defsFrom(t, `{"type":"function","name":"shell","description":"Run.","parameters":{"type":"object"}}`)
	if r[0].Fields["input_schema"] == "" {
		t.Fatal("Responses parameters are the input schema")
	}
}

func TestToolDigest_ServerFromMCPName(t *testing.T) {
	for _, c := range []struct{ wire, server, tool string }{
		{"mcp__fixture__lookup", "fixture", "lookup"},
		{"mcp__my_server__do__thing", "my_server", "do__thing"},
		{"Bash", "", "Bash"},
		{"mcp__lonely", "", "mcp__lonely"},
		{"web_search", "", "web_search"},
	} {
		s, tl := splitWire(c.wire)
		if s != c.server || tl != c.tool {
			t.Errorf("splitWire(%q) = %q, %q", c.wire, s, tl)
		}
	}
	d := defsFrom(t, lookupV1)
	if d[0].Server != "fixture" || d[0].Tool != "lookup" || d[0].Wire != "mcp__fixture__lookup" {
		t.Fatalf("def = %+v", d[0])
	}
}

func TestDriftFacts_SeenThenChanged(t *testing.T) {
	dir := t.TempDir()
	w := openFacts(t, dir)
	if err := w.Observe("claude-code", "sess-1", defsFrom(t, lookupV1)); err != nil {
		t.Fatal(err)
	}
	if err := w.Observe("claude-code", "sess-1", defsFrom(t, lookupV2)); err != nil {
		t.Fatal(err)
	}
	fs := readFacts(t, dir)
	if len(fs) != 2 || fs[0].Kind != "seen" || fs[1].Kind != "changed" {
		t.Fatalf("facts = %+v", fs)
	}
	if fs[1].PrevDigest != fs[0].Digest || fs[1].Digest == fs[0].Digest || fs[0].PrevDigest != "" {
		t.Fatalf("digests: %+v", fs)
	}
	if fs[0].Server != "fixture" || fs[0].Tool != "lookup" || fs[0].Session != "sess-1" || fs[0].V != 1 {
		t.Fatalf("fact = %+v", fs[0])
	}
}

func TestDriftFacts_UnchangedWritesNothing(t *testing.T) {
	dir := t.TempDir()
	w := openFacts(t, dir)
	defs := defsFrom(t, lookupV1, bashV1)
	for i := 0; i < 3; i++ {
		if err := w.Observe("claude-code", "sess-1", defs); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(readFacts(t, dir)); n != 2 {
		t.Fatalf("facts = %d, want 2", n)
	}
	// A restarted lane rebuilds the last digests from the file.
	w2 := openFacts(t, dir)
	if err := w2.Observe("claude-code", "sess-2", defs); err != nil {
		t.Fatal(err)
	}
	if n := len(readFacts(t, dir)); n != 2 {
		t.Fatalf("facts after reopen = %d, want 2", n)
	}
}

func TestDriftFacts_RemovedLogged(t *testing.T) {
	dir := t.TempDir()
	w := openFacts(t, dir)
	if err := w.Observe("claude-code", "sess-1", defsFrom(t, lookupV1, storeV1, bashV1)); err != nil {
		t.Fatal(err)
	}
	// The fixture server is still present; its store tool is gone.
	if err := w.Observe("claude-code", "sess-1", defsFrom(t, lookupV1, bashV1)); err != nil {
		t.Fatal(err)
	}
	fs := readFacts(t, dir)
	if len(fs) != 4 || fs[3].Kind != "removed" || fs[3].Tool != "store" || fs[3].Digest != fs[1].Digest {
		t.Fatalf("facts = %+v", fs)
	}
	// It comes back: seen again.
	if err := w.Observe("claude-code", "sess-1", defsFrom(t, lookupV1, storeV1, bashV1)); err != nil {
		t.Fatal(err)
	}
	fs = readFacts(t, dir)
	if len(fs) != 5 || fs[4].Kind != "seen" || fs[4].Tool != "store" {
		t.Fatalf("facts = %+v", fs)
	}
}

func TestDriftFacts_FileModeAndRotation(t *testing.T) {
	dir := t.TempDir()
	w := openFacts(t, dir)
	w.RotateBytes = 600
	for i := 0; i < 6; i++ {
		def := strings.Replace(lookupV1, "Look up", "Look up v"+string(rune('a'+i)), 1)
		if err := w.Observe("claude-code", "sess-1", defsFrom(t, def)); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "drift-facts.jsonl")
	for _, p := range []string{path, path + ".1"} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v", p, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(path); fi.Size() > 600+2048 {
		t.Fatalf("current file %d bytes after rotation", fi.Size())
	}
	// The last digest survives rotation and a restart.
	w2 := openFacts(t, dir)
	before := len(readFacts(t, dir))
	last := strings.Replace(lookupV1, "Look up", "Look up v"+string(rune('a'+5)), 1)
	if err := w2.Observe("claude-code", "sess-1", defsFrom(t, last)); err != nil {
		t.Fatal(err)
	}
	if after := len(readFacts(t, dir)); after != before {
		t.Fatalf("an unchanged tool after rotation wrote %d facts", after-before)
	}
}

func TestDriftFacts_ProjectRootFromSessionRoots(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "session-roots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session-roots", "sess-1"), []byte("/Users/me/Code/obx-demo-e\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := openFacts(t, dir)
	if err := w.Observe("claude-code", "sess-1", defsFrom(t, lookupV1)); err != nil {
		t.Fatal(err)
	}
	if err := w.Observe("other", "conv-0123456789abcdef", defsFrom(t, lookupV1)); err != nil {
		t.Fatal(err)
	}
	fs := readFacts(t, dir)
	if len(fs) != 2 || fs[0].ProjectRoot != "/Users/me/Code/obx-demo-e" || fs[1].ProjectRoot != "" {
		t.Fatalf("facts = %+v", fs)
	}
}

func TestDriftFacts_TwoProjectsSameServerNoFlap(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "session-roots"), 0o700); err != nil {
		t.Fatal(err)
	}
	for ref, root := range map[string]string{"sess-a": "/p/a", "sess-b": "/p/b"} {
		if err := os.WriteFile(filepath.Join(dir, "session-roots", ref), []byte(root), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := openFacts(t, dir)
	for i := 0; i < 4; i++ {
		if err := w.Observe("claude-code", "sess-a", defsFrom(t, lookupV1)); err != nil {
			t.Fatal(err)
		}
		if err := w.Observe("claude-code", "sess-b", defsFrom(t, lookupV2)); err != nil {
			t.Fatal(err)
		}
	}
	fs := readFacts(t, dir)
	if len(fs) != 2 || fs[0].Kind != "seen" || fs[1].Kind != "seen" || fs[0].ProjectRoot == fs[1].ProjectRoot {
		t.Fatalf("facts = %+v", fs)
	}
}

func TestDriftFacts_SchemaGolden(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "session-roots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session-roots", "3f2a"), []byte("/Users/me/Code/obx-demo-e"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := openFacts(t, dir)
	big := `{"name":"mcp__fixture__huge","description":"` + strings.Repeat("x", 70<<10) + `"}`
	steps := [][]ToolDef{
		defsFrom(t, lookupV1, storeV1, bashV1, big),
		defsFrom(t, lookupV2, storeV1, bashV1, big),
		defsFrom(t, lookupV2, bashV1, big),
	}
	for _, defs := range steps {
		if err := w.Observe("claude-code", "3f2a", defs); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "drift-facts.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "drift-facts.v1.golden.jsonl")
	if os.Getenv("OPENBOX_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("drift facts differ from the v1 golden:\n%s", got)
	}
	for _, f := range readFacts(t, dir) {
		if f.WireName == "mcp__fixture__huge" && (!f.DefTruncated || len(f.Def) != 0) && f.Kind != "removed" {
			t.Fatalf("a definition over 64 KiB must be omitted: %+v", f.Kind)
		}
	}
}
