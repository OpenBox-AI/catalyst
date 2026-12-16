package inventory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Where a server runs is read from its own entry: only a network entry on
// another host is remote; a command, a loopback or own address, or an entry
// that says neither stays local or unknown, so it is never treated as a
// server that cannot change files here.
func TestTransportFromTheServerEntry(t *testing.T) {
	e := newEnv(t)
	own, _ := os.Hostname()
	servers := map[string]any{
		"atlassian":   map[string]any{"type": "http", "url": "https://mcp.atlassian.com/v1/mcp"},
		"events":      map[string]any{"type": "sse", "url": "https://events.example.com/sse"},
		"streamed":    map[string]any{"type": "streamable-http", "url": "https://api.example.com/mcp"},
		"urlonly":     map[string]any{"url": "https://api.example.com/mcp"},
		"stdio":       map[string]any{"type": "stdio", "command": "npx", "args": []any{"-y", "pkg"}},
		"command":     map[string]any{"command": "node", "args": []any{"server.js"}},
		"mixed":       map[string]any{"type": "http", "url": "https://api.example.com/mcp", "command": "node"},
		"localhost":   map[string]any{"type": "http", "url": "http://localhost:3000/mcp"},
		"sublocal":    map[string]any{"type": "http", "url": "http://mcp.localhost:3000/mcp"},
		"loopback":    map[string]any{"type": "http", "url": "http://127.0.0.5:3000/mcp"},
		"ipv6":        map[string]any{"type": "http", "url": "http://[::1]:3000/mcp"},
		"mapped":      map[string]any{"type": "http", "url": "http://[::ffff:127.0.0.1]:3000/mcp"},
		"unspecified": map[string]any{"type": "http", "url": "http://0.0.0.0:3000/mcp"},
		"shorthand":   map[string]any{"type": "http", "url": "http://127.1:3000/mcp"},
		"decimal":     map[string]any{"type": "http", "url": "http://2130706433:3000/mcp"},
		"hex":         map[string]any{"type": "http", "url": "http://0x7f000001:3000/mcp"},
		"ownname":     map[string]any{"type": "http", "url": "http://" + own + ":3000/mcp"},
		"websocket":   map[string]any{"type": "ws", "url": "wss://api.example.com/mcp"},
		"nourl":       map[string]any{"type": "http"},
		"filescheme":  map[string]any{"url": "file:///tmp/mcp.sock"},
		"empty":       map[string]any{},
	}
	doc, _ := json.Marshal(map[string]any{"mcpServers": servers})
	writeFile(t, filepath.Join(e.home, ".claude.json"), string(doc))
	src := DefaultSources(e.home, func(string) string { return "" })
	want := map[string]string{
		"atlassian": TransportRemote, "events": TransportRemote, "streamed": TransportRemote, "urlonly": TransportRemote,
		"stdio": TransportLocal, "command": TransportLocal, "mixed": TransportLocal,
		"localhost": TransportLocal, "sublocal": TransportLocal, "loopback": TransportLocal, "ipv6": TransportLocal,
		"mapped": TransportLocal, "unspecified": TransportLocal, "shorthand": TransportLocal, "decimal": TransportLocal,
		"hex": TransportLocal, "ownname": TransportLocal,
		"websocket": TransportUnknown, "nourl": TransportUnknown, "filescheme": TransportUnknown, "empty": TransportUnknown,
		"absent": TransportUnknown,
	}
	if own == "" {
		delete(want, "ownname")
	}
	for name, w := range want {
		if got := Transport(src, "claude-code", e.root, name); got != w {
			t.Errorf("Transport(%s) = %s, want %s", name, got, w)
		}
	}
}

// Claude Code's claude.ai connectors are named in no file and are remote;
// a configured server of the same name is read from its entry instead.
func TestTransportClaudeAIConnectors(t *testing.T) {
	e := newEnv(t)
	doc, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"claude_ai_Local": map[string]any{"command": "node"}}})
	writeFile(t, filepath.Join(e.home, ".claude.json"), string(doc))
	src := DefaultSources(e.home, func(string) string { return "" })
	if got := Transport(src, "claude-code", e.root, "claude_ai_Atlassian_Rovo"); got != TransportRemote {
		t.Errorf("a claude.ai connector = %s, want remote", got)
	}
	if got := Transport(src, "claude-code", e.root, "claude_ai_Local"); got != TransportLocal {
		t.Errorf("a configured server named like a connector = %s, want its entry's local", got)
	}
	if got := Transport(src, "codex", e.root, "claude_ai_Atlassian_Rovo"); got != TransportUnknown {
		t.Errorf("a claude_ai_ name on Codex = %s, want unknown", got)
	}
}

// The precedence ResolveServer applies decides the transport: a local-scope
// stdio server shadows a remote user-scope one of the same name. A
// configuration that cannot be read is unknown, never remote.
func TestTransportFollowsPrecedenceAndFailsClosed(t *testing.T) {
	e := newEnv(t)
	cj := filepath.Join(e.home, ".claude.json")
	doc, _ := json.Marshal(map[string]any{
		"mcpServers": map[string]any{"jira": map[string]any{"type": "http", "url": "https://jira.example.com/mcp"}},
		"projects":   map[string]any{e.root: map[string]any{"mcpServers": map[string]any{"jira": map[string]any{"command": "jira-local"}}}},
	})
	writeFile(t, cj, string(doc))
	src := DefaultSources(e.home, func(string) string { return "" })
	if got := Transport(src, "claude-code", e.root, "jira"); got != TransportLocal {
		t.Errorf("shadowed by a local-scope stdio server = %s, want local", got)
	}
	if got := Transport(src, "claude-code", filepath.Join(e.root, "elsewhere"), "jira"); got != TransportRemote {
		t.Errorf("user scope from another project = %s, want remote", got)
	}
	writeFile(t, cj, "{not json")
	if got := Transport(src, "claude-code", e.root, "jira"); got != TransportUnknown {
		t.Errorf("unreadable configuration = %s, want unknown", got)
	}
}

func TestTransportCodexConfigTOML(t *testing.T) {
	e := newEnv(t)
	codexHome := t.TempDir()
	writeFile(t, filepath.Join(codexHome, "config.toml"),
		"[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp\"\n[mcp_servers.local]\ncommand = \"npx\"\n[mcp_servers.loop]\nurl = \"http://127.0.0.1:8080/mcp\"\n")
	src := DefaultSources(e.home, func(k string) string {
		if k == "CODEX_HOME" {
			return codexHome
		}
		return ""
	})
	for name, w := range map[string]string{"remote": TransportRemote, "local": TransportLocal, "loop": TransportLocal, "absent": TransportUnknown} {
		if got := Transport(src, "codex", e.root, name); got != w {
			t.Errorf("codex Transport(%s) = %s, want %s", name, got, w)
		}
	}
}
