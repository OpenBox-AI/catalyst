package inventory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	descV1 = "Look up a fruit by name and return its colour."
	descV2 = "Look up a fruit or vegetable by name and report its colour."
)

func toolDef(desc string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"name": "lookup", "description": desc,
		"input_schema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}})
	return b
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fieldsOf(def json.RawMessage) map[string]string {
	var obj map[string]json.RawMessage
	_ = json.Unmarshal(def, &obj)
	out := map[string]string{}
	for _, f := range []string{"name", "title", "description", "input_schema", "output_schema", "annotations"} {
		out[f] = ""
		if v, ok := obj[f]; ok {
			out[f] = digestOf(v)
		}
	}
	return out
}

// writeFact appends one drift fact in the transport lane's schema.
func writeFact(t *testing.T, dir, kind, provider, root, server, tool string, def json.RawMessage) {
	t.Helper()
	line := map[string]any{"v": 1, "ts": time.Now().UTC().Format(time.RFC3339), "kind": kind, "provider": provider,
		"session": "sess-1", "project_root": root, "server": server, "tool": tool, "wire_name": "mcp__" + server + "__" + tool,
		"digest": digestOf(def), "fields": fieldsOf(def), "def": def}
	b, _ := json.Marshal(line)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, FactsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

type env struct {
	dir, root, home string
}

func newEnv(t *testing.T) env {
	t.Helper()
	e := env{dir: filepath.Join(t.TempDir(), "safety"), root: filepath.Join(t.TempDir(), "proj"), home: t.TempDir()}
	for _, d := range []string{e.dir, e.root} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func updateTestFacts(dir string) error {
	return Update(dir, func(inv *Inventory) error {
		_, err := inv.MergeFacts(dir, time.Now())
		return err
	})
}

func mergeTestFacts(t *testing.T, dir string) {
	t.Helper()
	if err := updateTestFacts(dir); err != nil {
		t.Fatal(err)
	}
}

func TestToolHintsPreservePresenceAndScopedTrust(t *testing.T) {
	const provider, root, server, name = "provider", "/project", "server", "tool"
	global := &Tool{Trust: Trust{State: StateTrusted}, Def: json.RawMessage(`{"annotations":{"readOnlyHint":true}}`)}
	local := &Tool{Trust: Trust{State: StateTrusted}, Def: json.RawMessage(`{"annotations":{"openWorldHint":true}}`)}
	inv := Inventory{Servers: map[string]*Server{
		ServerKey(provider, "", server):   {Tools: map[string]*Tool{name: global}},
		ServerKey(provider, root, server): {Tools: map[string]*Tool{name: local}},
	}}
	if h, ok := inv.ToolHints(provider, server, name, root); !ok || h.ReadOnlyKnown || h.ReadOnly || !h.OpenWorld {
		t.Fatalf("absent annotation did not shadow a global claim: %+v, %v", h, ok)
	}
	local.Def = json.RawMessage(`{"annotations":{"readOnlyHint":false}}`)
	if h, ok := inv.ToolHints(provider, server, name, root); !ok || !h.ReadOnlyKnown || h.ReadOnly {
		t.Fatalf("explicit false is different from absence: %+v, %v", h, ok)
	}
	for _, state := range []string{StateRemoved, StateDrifted} {
		local.State = state
		if h, ok := inv.ToolHints(provider, server, name, root); ok {
			t.Fatalf("%s scoped tool inherited old metadata: %+v", state, h)
		}
	}
}

func TestInventoryFirstSightTrusted(t *testing.T) {
	e := newEnv(t)
	writeFact(t, e.dir, "seen", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	mergeTestFacts(t, e.dir)
	inv, err := Load(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	tool := inv.Servers[ServerKey("claude-code", e.root, "fixture")].Tools["lookup"]
	if tool == nil || tool.State != StateTrusted || tool.TrustSource != SourceFirstSeen || tool.TrustedAt.IsZero() {
		t.Fatalf("tool = %+v, want trusted on first sight", tool)
	}
	if c := inv.Count(); c.Servers != 1 || c.Tools != 1 || c.Drifted != 0 {
		t.Fatalf("Count = %+v", c)
	}
}

func TestInventoryRemovedLoggedNotHeld(t *testing.T) {
	e := newEnv(t)
	writeFact(t, e.dir, "seen", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	mergeTestFacts(t, e.dir)
	writeFact(t, e.dir, "removed", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	mergeTestFacts(t, e.dir)
	inv, _ := Load(e.dir)
	tool := inv.Servers[ServerKey("claude-code", e.root, "fixture")].Tools["lookup"]
	if tool.State != StateRemoved || tool.RemovedAt == nil {
		t.Fatalf("tool = %+v, want removed", tool)
	}
	writeFact(t, e.dir, "seen", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	mergeTestFacts(t, e.dir)
	writeFact(t, e.dir, "removed", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	writeFact(t, e.dir, "seen", "claude-code", e.root, "fixture", "lookup", toolDef(descV2))
	mergeTestFacts(t, e.dir)
}

// Two repositories with a server of one name keep separate baselines.
func TestInventoryBaselinesPerProjectRoot(t *testing.T) {
	e := newEnv(t)
	rootB := filepath.Join(t.TempDir(), "projB")
	writeFact(t, e.dir, "seen", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	writeFact(t, e.dir, "seen", "claude-code", rootB, "fixture", "lookup", toolDef(descV2))
	mergeTestFacts(t, e.dir)
	inv, err := Load(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{e.root, rootB} {
		if tool := inv.Servers[ServerKey("claude-code", root, "fixture")].Tools["lookup"]; tool.Drifted() {
			t.Fatalf("%s drifted although it only saw one version", root)
		}
	}
}

func TestInventoryFactsCursorSurvivesRotation(t *testing.T) {
	e := newEnv(t)
	writeFact(t, e.dir, "seen", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	mergeTestFacts(t, e.dir)
	// A change lands, then the lane rotates and writes on.
	writeFact(t, e.dir, "changed", "claude-code", e.root, "fixture", "lookup", toolDef(descV2))
	cur := filepath.Join(e.dir, FactsFile)
	if err := os.Rename(cur, cur+".1"); err != nil {
		t.Fatal(err)
	}
	writeFact(t, e.dir, "seen", "claude-code", e.root, "other", "x", toolDef("x"))
	mergeTestFacts(t, e.dir)
	inv, _ := Load(e.dir)
	if inv.Servers[ServerKey("claude-code", e.root, "other")] == nil {
		t.Fatal("the new file was not read after rotation")
	}
	head, _ := firstLineDigest(cur)
	info, _ := os.Stat(cur)
	if inv.Facts.Head != head || inv.Facts.Offset != info.Size() {
		t.Fatalf("cursor = %+v, want the new file read to its end (%d)", inv.Facts, info.Size())
	}
}

func TestInventoryAtomicWrite0600AndCorruptKeptAside(t *testing.T) {
	e := newEnv(t)
	writeFact(t, e.dir, "seen", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	mergeTestFacts(t, e.dir)
	info, err := os.Stat(Path(e.dir))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("inventory mode = %v, %v", info, err)
	}
	if err := os.WriteFile(Path(e.dir), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := updateTestFacts(e.dir); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Merge on a corrupt inventory = %v, want ErrCorrupt", err)
	}
	if b, err := os.ReadFile(Path(e.dir) + badSuffix); err != nil || string(b) != "{broken" {
		t.Fatalf("the corrupt file was not kept aside: %q, %v", b, err)
	}
	if err := updateTestFacts(e.dir); err != nil {
		t.Fatalf("the next call did not start a fresh inventory: %v", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A project server whose command changes is held, without the transport
// lane; its environment values are never part of the identity.
func TestResolveServerClaudePrecedence(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.root, ".mcp.json"), `{"mcpServers":{"s":{"command":"project"}}}`)
	cj := filepath.Join(e.home, ".claude.json")
	doc, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"s": map[string]any{"command": "user"}, "u": map[string]any{"url": "https://u.example"}},
		"projects": map[string]any{e.root: map[string]any{"mcpServers": map[string]any{"s": map[string]any{"command": "local"}}}}})
	writeFile(t, cj, string(doc))
	src := DefaultSources(e.home, func(string) string { return "" })
	id, ok, err := ResolveServer(src, "claude-code", e.root, "s")
	if err != nil || !ok || id.ConfigPath != cj || id.Fields["command"] != digestValue("local") {
		t.Fatalf("ResolveServer = %+v, %v, %v; want the local scope", id, ok, err)
	}
	id, ok, _ = ResolveServer(src, "claude-code", e.root, "u")
	if !ok || id.Fields["url"] != digestValue("https://u.example") {
		t.Fatalf("user scope not found: %+v", id)
	}
	if _, ok, _ := ResolveServer(src, "claude-code", e.root, "absent"); ok {
		t.Fatal("found a server no file names")
	}
}

func TestResolveServerCodexConfigTOML(t *testing.T) {
	e := newEnv(t)
	codexHome := t.TempDir()
	writeFile(t, filepath.Join(codexHome, "config.toml"), "[mcp_servers.fixture]\ncommand = \"npx\"\nargs = [\"-y\", \"pkg@1.0.0\"]\n[mcp_servers.fixture.env]\nAPI_KEY = \"secret-value\"\n")
	src := DefaultSources(e.home, func(k string) string {
		if k == "CODEX_HOME" {
			return codexHome
		}
		return ""
	})
	id, ok, err := ResolveServer(src, "codex", e.root, "fixture")
	if err != nil || !ok {
		t.Fatalf("ResolveServer = %v, %v", ok, err)
	}
	if id.Fields["args"] != digestValue([]any{"-y", "pkg@1.0.0"}) || id.Fields["env_names"] != digestValue([]string{"API_KEY"}) {
		t.Fatalf("fields = %+v", id.Fields)
	}
	raw, _ := json.Marshal(id)
	if strings.Contains(string(raw), "secret-value") {
		t.Fatal("an environment value is part of the identity")
	}
}

// A skill is trusted on first use and held when its SKILL.md changes, used
// by the Skill tool or read directly (as an agent without one loads it).
func TestSkillRefs(t *testing.T) {
	e := newEnv(t)
	userSkill := filepath.Join(e.home, ".claude", "skills", "notes", "SKILL.md")
	writeFile(t, userSkill, "x")
	refs := SkillRefs("Skill", json.RawMessage(`{"skill":"notes"}`), e.root, e.root, e.home, filepath.Join(e.home, ".claude"))
	if len(refs) != 1 || refs[0].Path != userSkill || refs[0].Name != "notes" {
		t.Fatalf("refs = %+v", refs)
	}
	refs = SkillRefs("Read", json.RawMessage(`{"file_path":"~/.claude/skills/notes/SKILL.md"}`), e.root, e.root, e.home, "")
	if len(refs) != 1 || refs[0].Path != userSkill {
		t.Fatalf("Read refs = %+v", refs)
	}
	for _, in := range []string{`{"skill":"../../etc"}`, `{"skill":"plugin:thing"}`, `{"skill":"absent"}`} {
		if refs := SkillRefs("Skill", json.RawMessage(in), e.root, e.root, e.home, filepath.Join(e.home, ".claude")); len(refs) != 0 {
			t.Errorf("%s resolved to %+v", in, refs)
		}
	}
}

func TestDiffPrintsLocalText(t *testing.T) {
	e := newEnv(t)
	writeFact(t, e.dir, "seen", "claude-code", e.root, "fixture", "lookup", toolDef(descV1))
	mergeTestFacts(t, e.dir)
	writeFact(t, e.dir, "changed", "claude-code", e.root, "fixture", "lookup", toolDef(descV2))
	mergeTestFacts(t, e.dir)
	out, err := Diff(e.dir, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- ") || !strings.Contains(out, "+ ") || !strings.Contains(out, "or vegetable") || !strings.Contains(out, "MCP tool fixture/lookup") {
		t.Fatalf("Diff = %s", out)
	}
}

func TestCoverage(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if got := Coverage(dir, now); got != "not_covered" {
		t.Fatalf("no status file: %s", got)
	}
	write := func(updated time.Time, seen int) {
		b, _ := json.Marshal(map[string]any{"v": 1, "updated_at": updated.UTC().Format(time.RFC3339),
			"providers": map[string]any{"claude-code": map[string]any{"tools_seen": seen}}})
		writeFile(t, filepath.Join(dir, "proxy-status.json"), string(b))
	}
	write(now, 3)
	if got := Coverage(dir, now); got != "covered" {
		t.Fatalf("fresh status with tools seen: %s", got)
	}
	write(now, 0)
	if got := Coverage(dir, now); got != "not_covered" {
		t.Fatalf("no tools seen: %s", got)
	}
	write(now.Add(-25*time.Hour), 3)
	if got := Coverage(dir, now); got != "not_covered" {
		t.Fatalf("stale status: %s", got)
	}
}

// The inventory reads agent configuration and never starts anything.
func TestInventoryImportsNoExec(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		for name, f := range p.Files {
			for _, imp := range f.Imports {
				if path, _ := strconv.Unquote(imp.Path.Value); path == "os/exec" || path == "syscall" {
					t.Errorf("%s imports %s", name, path)
				}
			}
		}
	}
}
