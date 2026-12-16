package inventory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Skill file bounds.
const (
	skillFile = "SKILL.md"
	// maxSkillBytes bounds how much of one SKILL.md is hashed; a longer
	// file is hashed up to the bound, so a change past it is not seen.
	maxSkillBytes = 4 << 20
	// maxSkillText bounds the text kept for the local diff.
	maxSkillText = 64 << 10
	// maxSkillRefs bounds the skill files one call can name.
	maxSkillRefs = 4
)

// SkillRef is one skill a call uses: by the Skill tool, or by reading its
// SKILL.md (which is how an agent without a Skill tool loads one).
type SkillRef struct {
	Name string
	Path string
}

// SkillRefs lists the skills a tool call uses. claudeDir is Claude Code's
// configuration directory (~/.claude, or CLAUDE_CONFIG_DIR) for user-scope
// skills. A skill that resolves to no file is not listed.
func SkillRefs(tool string, input json.RawMessage, cwd, projectRoot, userHome, claudeDir string) []SkillRef {
	var out []SkillRef
	seen := map[string]bool{}
	add := func(name, path string) {
		if len(out) >= maxSkillRefs || seen[path] {
			return
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return
		}
		seen[path] = true
		out = append(out, SkillRef{Name: name, Path: path})
	}
	if tool == "Skill" {
		var in struct {
			Skill   string `json:"skill"`
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &in)
		name := strings.TrimPrefix(strings.TrimSpace(firstNonEmpty(in.Skill, in.Command)), "/")
		// A plugin skill (plugin:name) lives in the plugin's own tree, which
		// is not read here.
		if validSkillName(name) {
			var dirs []string
			if projectRoot != "" {
				dirs = append(dirs, filepath.Join(projectRoot, ".claude", "skills"))
			}
			if claudeDir != "" {
				dirs = append(dirs, filepath.Join(claudeDir, "skills"))
			}
			// The first that exists is the one the agent loads.
			for _, dir := range dirs {
				n := len(out)
				add(name, filepath.Join(dir, name, skillFile))
				if len(out) > n {
					break
				}
			}
		}
	}
	for _, s := range inputStrings(input) {
		for _, p := range skillPaths(s, cwd, userHome) {
			add(filepath.Base(filepath.Dir(p)), p)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func validSkillName(name string) bool {
	return name != "" && !strings.ContainsAny(name, `/\:`) && name != "." && name != ".."
}

// inputStrings lists every string value of a JSON input.
func inputStrings(input json.RawMessage) []string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case string:
			if strings.Contains(t, skillFile) {
				out = append(out, t)
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(v)
	return out
}

// skillPaths finds the paths ending in /SKILL.md in a string (a file path or
// a command line), resolved against cwd and the developer's home.
func skillPaths(s, cwd, userHome string) []string {
	var out []string
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '"' || r == '\'' || r == '=' || r == ';' || r == '|' || r == '&' || r == '<' || r == '>' || r == '(' || r == ')'
	}) {
		if tok != skillFile && !strings.HasSuffix(tok, "/"+skillFile) {
			continue
		}
		switch {
		case tok == "~" || strings.HasPrefix(tok, "~/"):
			tok = filepath.Join(userHome, strings.TrimPrefix(tok, "~"))
		case strings.HasPrefix(tok, "$HOME/"):
			tok = filepath.Join(userHome, strings.TrimPrefix(tok, "$HOME"))
		case !filepath.IsAbs(tok):
			if cwd == "" {
				continue
			}
			tok = filepath.Join(cwd, tok)
		}
		out = append(out, filepath.Clean(tok))
	}
	return out
}

// SkillFingerprint is the SHA-256 of a SKILL.md (its first maxSkillBytes)
// and its text when short enough to keep for the local diff.
func SkillFingerprint(path string) (fp, text string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", fmt.Errorf("inventory: skill: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSkillBytes))
	if err != nil {
		return "", "", fmt.Errorf("inventory: skill: %w", err)
	}
	sum := sha256.Sum256(raw)
	if len(raw) <= maxSkillText {
		text = string(raw)
	}
	return hex.EncodeToString(sum[:]), text, nil
}
