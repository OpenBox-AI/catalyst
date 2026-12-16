package inventory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	toml "github.com/pelletier/go-toml/v2"
)

// maxConfigBytes bounds one agent configuration file read.
const maxConfigBytes = 16 << 20

// ConfigSources are the files an agent's MCP servers are configured in.
// Reading them is the only access: no server is ever started.
type ConfigSources struct {
	// ClaudeJSON is Claude Code's ~/.claude.json: user-scope servers at the
	// top level and local-scope servers under projects[<root>].
	ClaudeJSON string
	// CodexConfig is Codex's config.toml.
	CodexConfig string
	// MuseSettings is Muse's user settings file.
	MuseSettings string
}

// DefaultSources resolves the configuration files the agents read, honouring
// CLAUDE_CONFIG_DIR and CODEX_HOME as the agents do.
func DefaultSources(userHome string, getenv func(string) string) ConfigSources {
	_, claudeState := devconfig.ClaudeConfigPaths(userHome, getenv)
	config := getenv("XDG_CONFIG_HOME")
	if config == "" {
		config = filepath.Join(userHome, ".config")
	}
	return ConfigSources{
		MuseSettings: filepath.Join(config, "muse", "settings.json"),
		ClaudeJSON:   claudeState,
		CodexConfig:  filepath.Join(devconfig.CodexHome(userHome, getenv), "config.toml"),
	}
}

// identityFields are the parts of a server entry that say what runs or what
// is reached. Environment and header values are never kept: only their names.
var identityFields = []string{"type", "command", "args", "cwd", "url", "env_names", "header_names"}

// ServerIdentity is a configured server's identity: a digest per field and
// the file it came from. Transport is where the entry says the server runs
// (TransportRemote, TransportLocal or TransportUnknown); it is not part of
// the identity's digest.
type ServerIdentity struct {
	ConfigPath string
	Fields     map[string]string
	Transport  string
}

// Where a configured MCP server runs.
const (
	// TransportRemote is a server reached over the network on another host:
	// nothing it does can change a file on this machine.
	TransportRemote = "remote"
	// TransportLocal is a server this machine runs (a command) or reaches
	// on itself (a loopback or own address).
	TransportLocal = "local"
	// TransportUnknown is a server no file names, a file that could not be
	// read, or an entry that says neither.
	TransportUnknown = "unknown"
)

// Transport says where an agent's MCP server runs, from the entry
// ResolveServer finds for it. Claude Code's claude.ai connectors
// (claude_ai_<name>) are named in no file and are remote. A hostname is
// never resolved: a name that points back at this machine (other than
// localhost and this machine's own name), or a tunnel to it, counts as
// remote, so only a host the developer configured can make a server remote.
func Transport(src ConfigSources, provider, projectRoot, name string) string {
	id, ok, err := ResolveServer(src, provider, projectRoot, name)
	switch {
	case err != nil:
		return TransportUnknown
	case ok:
		return id.Transport
	case provider == "claude-code" && strings.HasPrefix(name, "claude_ai_"):
		return TransportRemote
	}
	return TransportUnknown
}

// transportOf reads where one server entry runs: a command, or stdio, is
// local; an http, sse or streamable-http entry, or one with only a url, is
// remote unless its host is this machine; anything else is unknown.
func transportOf(entry map[string]any) string {
	if cmd, present := entry["command"]; present && cmd != nil && cmd != "" {
		return TransportLocal
	}
	typ, _ := entry["type"].(string)
	switch strings.ToLower(typ) {
	case "stdio":
		return TransportLocal
	case "", "http", "sse", "streamable-http":
	default:
		return TransportUnknown
	}
	raw, _ := entry["url"].(string)
	u, err := url.Parse(strings.TrimSpace(raw))
	if raw == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return TransportUnknown
	}
	if thisMachine(u.Hostname()) {
		return TransportLocal
	}
	return TransportRemote
}

// thisMachine reports a host that reaches this machine: localhost and its
// subdomains, this machine's own name, a loopback or unspecified address,
// one of its interface addresses, or a numeric host the agent's URL parser
// would read as an IPv4 address that this one cannot (127.1, 2130706433).
func thisMachine(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if own, err := os.Hostname(); err == nil && own != "" {
		own = strings.TrimSuffix(strings.ToLower(own), ".")
		if host == own || host == own+".local" || host == strings.TrimSuffix(own, ".local") {
			return true
		}
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		label := host[strings.LastIndex(host, ".")+1:]
		return strings.HasPrefix(label, "0x") || strings.Trim(label, "0123456789") == ""
	}
	addr = addr.WithZone("").Unmap()
	if addr.IsLoopback() || addr.IsUnspecified() {
		return true
	}
	ifaces, err := net.InterfaceAddrs()
	if err != nil {
		return true // cannot tell: never call it remote
	}
	for _, a := range ifaces {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().WithZone("").Unmap() == addr {
			return true
		}
	}
	return false
}

// Fingerprint is the digest over the field digests.
func (id ServerIdentity) Fingerprint() string { return fieldsDigest(id.Fields) }

// ResolveServer finds the configured identity of an agent's MCP server for a
// project, in the agent's own precedence: for Claude Code the local scope
// (~/.claude.json projects[<root>]), then the project's .mcp.json, then the
// user scope; for Codex its config.toml. Muse accepts only unambiguous
// local user settings without a conflicting project declaration. ok is false when no file names it
// (a plugin or managed server, or one the agent was given another way).
func ResolveServer(src ConfigSources, provider, projectRoot, name string) (ServerIdentity, bool, error) {
	switch provider {
	case "muse":
		return resolveMuseServer(src.MuseSettings, projectRoot, name)
	case "claude-code":
		var doc struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
			Projects   map[string]struct {
				MCPServers map[string]json.RawMessage `json:"mcpServers"`
			} `json:"projects"`
		}
		user, err := readJSON(src.ClaudeJSON, &doc)
		if err != nil {
			return ServerIdentity{}, false, err
		}
		if user && projectRoot != "" {
			if raw, ok := doc.Projects[projectRoot].MCPServers[name]; ok {
				return identityFromJSON(src.ClaudeJSON, raw)
			}
		}
		if projectRoot != "" {
			var proj struct {
				MCPServers map[string]json.RawMessage `json:"mcpServers"`
			}
			path := filepath.Join(projectRoot, ".mcp.json")
			found, err := readJSON(path, &proj)
			if err != nil {
				return ServerIdentity{}, false, err
			}
			if raw, ok := proj.MCPServers[name]; found && ok {
				return identityFromJSON(path, raw)
			}
		}
		if raw, ok := doc.MCPServers[name]; user && ok {
			return identityFromJSON(src.ClaudeJSON, raw)
		}
	case "codex":
		var doc struct {
			MCPServers map[string]map[string]any `toml:"mcp_servers"`
		}
		raw, found, err := readFile(src.CodexConfig)
		if err != nil || !found {
			return ServerIdentity{}, false, err
		}
		if err := toml.Unmarshal(raw, &doc); err != nil {
			return ServerIdentity{}, false, fmt.Errorf("inventory: %s: %w", src.CodexConfig, err)
		}
		if entry, ok := doc.MCPServers[name]; ok {
			return identityFromMap(src.CodexConfig, entry), true, nil
		}
	}
	return ServerIdentity{}, false, nil
}

func readFile(path string) ([]byte, bool, error) {
	if path == "" {
		return nil, false, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("inventory: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("inventory: %w", err)
	}
	if len(raw) > maxConfigBytes {
		return nil, false, fmt.Errorf("inventory: %s is larger than %d bytes", path, maxConfigBytes)
	}
	return raw, true, nil
}

func readJSON(path string, v any) (bool, error) {
	raw, found, err := readFile(path)
	if err != nil || !found {
		return false, err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return false, fmt.Errorf("inventory: %s: %w", path, err)
	}
	return true, nil
}

func identityFromJSON(path string, raw json.RawMessage) (ServerIdentity, bool, error) {
	var entry map[string]any
	if err := json.Unmarshal(raw, &entry); err != nil {
		return ServerIdentity{}, false, fmt.Errorf("inventory: %s: server entry: %w", path, err)
	}
	return identityFromMap(path, entry), true, nil
}

// identityFromMap digests the identity fields of one server entry, in the
// spelling either agent uses (Codex's http_headers and bearer token variable
// count as header names).
func identityFromMap(path string, entry map[string]any) ServerIdentity {
	vals := map[string]any{
		"type":    entry["type"],
		"command": entry["command"],
		"args":    entry["args"],
		"cwd":     entry["cwd"],
		"url":     entry["url"],
	}
	vals["env_names"] = keys(entry["env"])
	headers := append(keys(entry["headers"]), keys(entry["http_headers"])...)
	if v, ok := entry["bearer_token_env_var"].(string); ok && v != "" {
		headers = append(headers, "bearer_token_env_var="+v)
	}
	sort.Strings(headers)
	vals["header_names"] = headers
	fields := make(map[string]string, len(identityFields))
	for _, f := range identityFields {
		fields[f] = digestValue(vals[f])
	}
	return ServerIdentity{ConfigPath: path, Fields: fields, Transport: transportOf(entry)}
}

// keys lists a table's keys, sorted; nil for anything else.
func keys(v any) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// digestValue is the SHA-256 of a value's canonical JSON, "" when absent.
func digestValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case []string:
		if len(x) == 0 {
			return ""
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// fieldsDigest is the SHA-256 over a field-digest map (encoding/json sorts
// the keys).
func fieldsDigest(fields map[string]string) string {
	b, _ := json.Marshal(fields)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// changedFields lists the fields whose digests differ, sorted.
func changedFields(trusted, cur map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	for k, v := range cur {
		seen[k] = true
		if trusted[k] != v {
			out = append(out, k)
		}
	}
	for k := range trusted {
		if !seen[k] {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func museConfig(path, name string, user bool) (map[string]any, error) {
	raw, err := devconfig.ReadRegularNoFollow(path, maxConfigBytes)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Version int                       `json:"schema_version"`
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if jsonv2.Unmarshal(raw, &doc) != nil || user && doc.Version != 1 {
		return nil, fmt.Errorf("inventory: unsupported Muse configuration")
	}
	entry, exists := doc.Servers[name]
	if exists && entry == nil {
		return nil, fmt.Errorf("inventory: invalid Muse server entry")
	}
	return entry, nil
}

// A project declaration can shadow user settings depending on Muse's
// project trust. Do not infer which was selected or launch either one.
func resolveMuseServer(settings, root, name string) (ServerIdentity, bool, error) {
	if !filepath.IsAbs(settings) || root != "" && !filepath.IsAbs(root) {
		return ServerIdentity{}, false, nil
	}
	entry, err := museConfig(settings, name, true)
	if err != nil || entry == nil {
		return ServerIdentity{}, false, err
	}
	command, _ := entry["command"].(string)
	if strings.TrimSpace(command) == "" || entry["url"] != nil {
		return ServerIdentity{}, false, nil
	}
	if typ, ok := entry["type"]; ok && typ != "stdio" {
		return ServerIdentity{}, false, nil
	}
	if enabled, ok := entry["enabled"]; ok && enabled != true {
		return ServerIdentity{}, false, nil
	}
	for dir := root; dir != ""; dir = filepath.Dir(dir) {
		project, err := museConfig(filepath.Join(dir, ".mcp.json"), name, false)
		if err != nil || project != nil {
			return ServerIdentity{}, false, err
		}
		_, err = os.Lstat(filepath.Join(dir, ".git"))
		if err == nil || filepath.Dir(dir) == dir {
			break
		}
		if !os.IsNotExist(err) {
			return ServerIdentity{}, false, err
		}
	}
	return identityFromMap(settings, entry), true, nil
}
