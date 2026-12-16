package inventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// LoadBounded reads a size-limited inventory projection for system scan. A
// missing inventory is empty. Invalid or unreadable files are left in place.
func LoadBounded(dir string, maxBytes int64) (*Inventory, error) {
	raw, err := devconfig.ReadRegularNoFollow(Path(dir), maxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return empty(), nil
	}
	if err != nil {
		// Keep filesystem paths out of errors returned to scan callers.
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			return nil, pathErr.Err
		}
		return nil, err
	}
	return DecodeBounded(raw, maxBytes)
}

// DecodeBounded decodes the system scan projection from an inventory already
// read under a caller's shared file budget. Only project roots and current
// tool-definition data are retained.
func DecodeBounded(raw []byte, maxBytes int64) (*Inventory, error) {
	if int64(len(raw)) > maxBytes {
		return nil, devconfig.ErrTooLarge
	}
	doc := &struct {
		V       int                       `json:"v"`
		Servers map[string]*boundedServer `json:"servers"`
		Skills  map[string]*struct {
			ProjectRoot string `json:"project_root"`
		} `json:"skills"`
	}{V: Version}
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil || doc.V != Version {
		return nil, ErrCorrupt
	}

	inv := empty()
	for key, record := range doc.Servers {
		if record == nil {
			return nil, ErrCorrupt
		}
		server := &Server{
			Provider: record.Provider, ProjectRoot: record.ProjectRoot, Name: record.Name,
			Tools: make(map[string]*Tool, len(record.Tools)),
		}
		for name, tool := range record.Tools {
			if tool == nil {
				return nil, ErrCorrupt
			}
			server.Tools[name] = tool.project()
		}
		inv.Servers[key] = server
	}
	for key, skill := range doc.Skills {
		if skill == nil {
			return nil, ErrCorrupt
		}
		inv.Skills[key] = &Skill{ProjectRoot: skill.ProjectRoot}
	}
	return inv, nil
}

type boundedServer struct {
	Provider    string                  `json:"provider"`
	ProjectRoot string                  `json:"project_root"`
	Name        string                  `json:"name"`
	Tools       map[string]*boundedTool `json:"tools"`
}

type boundedTool struct {
	State  string          `json:"state"`
	Def    json.RawMessage `json:"def"`
	Fields struct {
		Description string `json:"description"`
		InputSchema string `json:"input_schema"`
	} `json:"fields"`
}

func (t boundedTool) project() *Tool {
	tool := &Tool{Trust: Trust{State: t.State}, Def: t.Def}
	if bytes.Equal(tool.Def, []byte("null")) {
		tool.Def = nil
	}
	if t.Fields.Description != "" || t.Fields.InputSchema != "" {
		tool.Fields = make(map[string]string, 2)
		if t.Fields.Description != "" {
			tool.Fields["description"] = t.Fields.Description
		}
		if t.Fields.InputSchema != "" {
			tool.Fields["input_schema"] = t.Fields.InputSchema
		}
	}
	return tool
}
