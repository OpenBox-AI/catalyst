package systemscan

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// FrontMatter is the settings at the top of a Markdown document, as JSON with
// only these keys, or nil when it sets none of them. Agents accept front matter
// that is not valid YAML as a whole, such as a description with a colon in it,
// so each key then counts on its own.
func FrontMatter(data []byte, keys ...string) ([]byte, error) {
	text := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	end := 1
	for end < len(lines) && strings.TrimRight(lines[end], " \t") != "---" {
		end++
	}
	if strings.TrimRight(lines[0], " \t") != "---" || end >= len(lines) {
		return nil, nil
	}
	lines = lines[1:end]
	doc := make(map[string]any)
	if yaml.Unmarshal([]byte(strings.Join(lines, "\n")), &doc) != nil {
		clear(doc)
		for start := 0; start < len(lines); {
			next := start + 1
			for next < len(lines) && (lines[next] == "" || strings.ContainsAny(lines[next][:1], " \t-#")) {
				next++
			}
			name, _, _ := strings.Cut(lines[start], ":")
			if slices.Contains(keys, strings.Trim(strings.TrimSpace(name), `"'`)) &&
				yaml.Unmarshal([]byte(strings.Join(lines[start:next], "\n")), &doc) != nil {
				return nil, devconfig.ErrMalformedScanConfig
			}
			start = next
		}
	}
	maps.DeleteFunc(doc, func(key string, value any) bool { return value == nil || !slices.Contains(keys, key) })
	if len(doc) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, devconfig.ErrMalformedScanConfig
	}
	return raw, nil
}

var keychainRead = regexp.MustCompile("^(?:/usr/bin/)?security find-(?:generic|internet)-password(?: +(?:\"[^\"`(]*\"|'[^']*'|[\\w.@$/{}:+=-]+))*$")

// KeychainRead reports a command that only reads one password from the macOS
// Keychain. A setting whose purpose is to supply a key does that by design, while
// anywhere else, or with anything added, the rules still see it.
func KeychainRead(command string) bool { return keychainRead.MatchString(command) }

type scanMCPServer struct {
	Type string `json:"type"`
	URL  string `json:"url"`
	devconfig.ScanCommand
}

// ProjectMCP reads local launch commands and reports unsupported identities without exposing URLs.
func ProjectMCP(data []byte, unsupported string) ([]Projection, error) {
	var doc *struct {
		Servers map[string]scanMCPServer `json:"mcpServers"`
	}
	if json.Unmarshal(data, &doc) != nil || doc == nil {
		return nil, devconfig.ErrMalformedScanConfig
	}
	var projections []Projection
	for _, name := range slices.Sorted(maps.Keys(doc.Servers)) {
		s := doc.Servers[name]
		switch {
		case (s.Type == "" || s.Type == "stdio") && s.Command != "":
			projections = append(projections, Projection{Kind: MCPLaunchCommand, Text: s.Text(), Selector: fmt.Sprintf("mcpServers[%q]", name)})
		case s.URL != "":
			projections = append(projections, Projection{Kind: MCPLaunchCommand, Gap: "remote_mcp_identity"})
		default:
			projections = append(projections, Projection{Kind: MCPLaunchCommand, Gap: unsupported})
		}
	}
	return projections, nil
}
