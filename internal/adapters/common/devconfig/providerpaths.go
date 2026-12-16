package devconfig

import "path/filepath"

// ClaudeConfigPaths resolves Claude Code's user config directory and state
// file. The default state file is alongside .claude; an override places it
// inside the overridden directory.
func ClaudeConfigPaths(home string, getenv func(string) string) (dir, state string) {
	if getenv != nil {
		if dir := getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			return dir, filepath.Join(dir, ".claude.json")
		}
	}
	if home == "" {
		return "", ".claude.json"
	}
	return filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json")
}

// CodexHome resolves the directory shared by the installer and MCP inventory.
func CodexHome(home string, getenv func(string) string) string {
	if getenv != nil {
		if dir := getenv("CODEX_HOME"); dir != "" {
			return dir
		}
	}
	return filepath.Join(home, ".codex")
}
