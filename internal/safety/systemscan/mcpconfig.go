package systemscan

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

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
