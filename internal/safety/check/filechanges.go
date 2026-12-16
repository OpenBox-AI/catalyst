package check

import (
	"encoding/json"
	"strings"
)

// File operations a change can carry.
const (
	OpRead   = "read"
	OpWrite  = "write"
	OpDelete = "delete"
	OpRename = "rename"
)

// How much of a change is known.
const (
	CoverageFull        = "full"
	CoveragePathOnly    = "path_only"
	CoverageUnavailable = "unavailable"
)

// FileChange is one file a tool call reads, writes, deletes or renames.
type FileChange struct {
	Path          string
	CanonicalPath string
	Op            string
	// Possible is set when the path is known but its role or effect is unverified.
	Possible bool
	// Body is the new content when the call carries it.
	Body     string
	Coverage string
}

// FileChanges lists the files a tool call touches.
type FileChanges interface {
	Changes(tool, toolName string, input json.RawMessage, cwd string) ([]FileChange, error)
}

// DirectPaths reads the files a tool call names directly in its input: the
// Claude Code file tools and MCP arguments named like paths. Shell commands
// are not its business (their files come from the parsed command), and any
// other tool yields no changes.
type DirectPaths struct{ Home string }

var _ FileChanges = DirectPaths{}

// mcpPathKeys are the MCP argument names read as paths, in output order.
var mcpPathKeys = []string{"path", "source", "destination", "file", "filename"}

// MCPPathArgument identifies direct arguments whose values can refer to files.
// A path argument alone does not establish an operation.
func MCPPathArgument(key string) bool {
	for _, candidate := range mcpPathKeys {
		if key == candidate {
			return true
		}
	}
	return false
}

// Changes implements FileChanges.
func (d DirectPaths) Changes(tool, toolName string, input json.RawMessage, cwd string) ([]FileChange, error) {
	if len(input) == 0 {
		return nil, nil
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, err
	}
	str := func(key string) string {
		var s string
		if raw, ok := args[key]; ok {
			_ = json.Unmarshal(raw, &s)
		}
		return s
	}
	one := func(path, op, body string) []FileChange {
		if path == "" {
			return nil
		}
		return []FileChange{d.change(path, op, body, cwd)}
	}
	switch tool {
	case "Read":
		return one(str("file_path"), OpRead, ""), nil
	case "NotebookRead":
		return one(firstNonEmpty(str("notebook_path"), str("file_path")), OpRead, ""), nil
	case "Grep", "Glob":
		return one(str("path"), OpRead, ""), nil
	case "Write":
		return one(str("file_path"), OpWrite, str("content")), nil
	case "Edit":
		return one(str("file_path"), OpWrite, str("new_string")), nil
	case "MultiEdit":
		var edits []struct {
			NewString string `json:"new_string"`
		}
		if raw, ok := args["edits"]; ok {
			_ = json.Unmarshal(raw, &edits)
		}
		bodies := make([]string, 0, len(edits))
		for _, e := range edits {
			bodies = append(bodies, e.NewString)
		}
		return one(str("file_path"), OpWrite, strings.Join(bodies, "\n")), nil
	case "NotebookEdit":
		return one(firstNonEmpty(str("notebook_path"), str("file_path")), OpWrite, str("new_source")), nil
	}
	if KindOf(tool) != KindMCP {
		return nil, nil
	}
	name := strings.ToLower(firstNonEmpty(toolName, tool))
	var out []FileChange
	for _, key := range mcpPathKeys {
		p := str(key)
		if p == "" {
			continue
		}
		op := mcpOp(name, key)
		out = append(out, d.change(p, op, "", cwd))
	}
	return out, nil
}

func (d DirectPaths) change(path, op, body, cwd string) FileChange {
	cov := CoveragePathOnly
	if body != "" {
		cov = CoverageFull
	}
	return FileChange{
		Path:          ExpandHome(path, d.Home),
		CanonicalPath: CanonicalPath(path, cwd, d.Home),
		Op:            op,
		Body:          body,
		Coverage:      cov,
	}
}

// mcpOp infers what an MCP tool does with a path argument from the tool's
// name. A destination is always written; a source of a move is renamed.
func mcpOp(name, key string) string {
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(name, w) {
				return true
			}
		}
		return false
	}
	switch {
	case key == "destination":
		return OpWrite
	case has("move", "rename"):
		return OpRename
	case has("delete", "remove", "unlink"):
		return OpDelete
	case has("write", "create", "edit", "save", "put", "upload", "append", "copy"):
		return OpWrite
	}
	return OpRead
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
