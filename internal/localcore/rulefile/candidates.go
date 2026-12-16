// Package rulefile's instruction discovery only proposes repository text.
// It never interprets imports, runs a command or changes a provider file.
package rulefile

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type InstructionCandidate struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Line   int    `json:"line"`
	Scope  string `json:"scope"`
	Text   string `json:"text"`
}

func (c InstructionCandidate) Reference() string { return fmt.Sprintf("%s#L%d", c.Source, c.Line) }

// InstructionCandidates uses repository-local default names, from root to
// working directory. A native provider can have additional settings or trust
// restrictions. The output is a preview, never a receipt of native delivery.
func InstructionCandidates(root, dir, provider string) ([]InstructionCandidate, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("instruction directory is outside checkout")
	}
	fs, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer fs.Close()
	dirs := []string{rel}
	for d := rel; d != "."; {
		d = filepath.Dir(d)
		dirs = append(dirs, d)
	}
	slices.Reverse(dirs)
	names := []string{}
	first := true
	switch provider {
	case "muse":
		names = []string{"AGENTS.md", "CLAUDE.md", ".agents/AGENTS.md", ".claude/CLAUDE.md"}
	case "codex":
		names = []string{"AGENTS.override.md", "AGENTS.md"}
	case "claude-code":
		first = false
		names = []string{"AGENTS.md", ".claude/AGENTS.md"}
		for _, d := range dirs {
			for _, n := range []string{"CLAUDE.md", ".claude/CLAUDE.md", "CLAUDE.local.md"} {
				if _, err := fs.Stat(filepath.Join(d, n)); err == nil {
					names = []string{"CLAUDE.md", ".claude/CLAUDE.md"}
				} else if !os.IsNotExist(err) {
					return nil, err
				}
			}
		}
	default:
		return nil, fmt.Errorf("choose provider codex, claude-code, or muse")
	}
	var out []InstructionCandidate
	seen := map[string]bool{}
	budget := MaxFileBytes
	if provider == "codex" {
		budget = 32 << 10
	}
	for _, d := range dirs {
		scope := "**"
		if d != "." {
			scope = filepath.ToSlash(d) + "/**"
			if strings.ContainsAny(filepath.ToSlash(d), `*?[]{}\`) {
				return nil, fmt.Errorf("directory %q cannot be represented as a literal rule scope", d)
			}
			if _, err := validateGlob(scope, "instruction scope"); err != nil {
				return nil, err
			}
		}
		for _, n := range names {
			name := filepath.Join(d, n)
			info, err := fs.Stat(name)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%q is not a regular instruction file", name)
			}
			// Accept linked instruction files within the same directory, as in
			// a CLAUDE.md -> AGENTS.md setup. Never preview a link to arbitrary
			// checkout data with an instruction filename as its alias.
			resolved, err := filepath.EvalSymlinks(filepath.Join(root, name))
			if err != nil {
				return nil, err
			}
			target, err := filepath.Rel(filepath.Join(root, d), resolved)
			if err != nil || !slices.Contains([]string{"AGENTS.md", "AGENTS.override.md", "CLAUDE.md", ".agents/AGENTS.md", ".claude/AGENTS.md", ".claude/CLAUDE.md"}, filepath.ToSlash(target)) {
				return nil, fmt.Errorf("%q resolves outside the known instruction files for its scope", name)
			}
			if info.Size() > int64(budget) {
				return nil, fmt.Errorf("%q exceeds remaining instruction preview budget", name)
			}
			f, err := fs.Open(filepath.Join(d, target))
			if err != nil {
				return nil, err
			}
			current, err := f.Stat()
			if err != nil || !current.Mode().IsRegular() || !os.SameFile(current, info) {
				f.Close()
				return nil, fmt.Errorf("%q changed while reading instructions", name)
			}
			b, err := io.ReadAll(io.LimitReader(f, int64(budget)+1))
			f.Close()
			if err != nil {
				return nil, err
			}
			if len(b) > budget || !utf8.Valid(b) {
				return nil, fmt.Errorf("%q is oversized or not UTF-8", name)
			}
			if provider == "codex" && strings.TrimSpace(string(b)) == "" {
				continue
			}
			budget -= len(b)
			sourceHash := fmt.Sprintf("%x", sha256.Sum256(b))
			for _, c := range instructionBlocks(filepath.ToSlash(name), scope, string(b)) {
				key := c.Scope + "\x00" + c.Text
				if seen[key] {
					continue
				}
				seen[key] = true
				c.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{root, provider, c.Reference(), sourceHash, key}, "\x00"))))
				out = append(out, c)
			}
			if first {
				break
			}
		}
	}
	return out, nil
}

// A paragraph or list item is offered whole, including wrapped lines. Fenced
// examples, headings and comments never become standalone instructions.
func instructionBlocks(source, scope, body string) []InstructionCandidate {
	var out []InstructionCandidate
	var lines []string
	start := 0
	fence := ""
	comment := false
	flush := func() {
		s := strings.Join(lines, " ")
		lines = nil
		if s != "" && jsLen(s) <= maxInstruction && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
			out = append(out, InstructionCandidate{Source: source, Line: start, Scope: scope, Text: s})
		}
	}
	for i, r := range strings.Split(body, "\n") {
		s := strings.TrimSpace(r)
		if fence != "" {
			if strings.HasPrefix(s, fence) && strings.Trim(s, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if comment {
			if strings.Contains(s, "-->") {
				comment = false
			}
			continue
		}
		if strings.HasPrefix(s, "<!--") {
			flush()
			comment = !strings.Contains(s, "-->")
			continue
		}
		if strings.HasPrefix(s, "```") || strings.HasPrefix(s, "~~~") {
			flush()
			fence = s[:len(s)-len(strings.TrimLeft(s, s[:1]))]
			continue
		}
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "@") || strings.HasPrefix(s, ">") || strings.HasPrefix(s, "|") || s == "---" {
			flush()
			continue
		}
		if len(lines) == 0 && (strings.HasPrefix(r, "    ") || strings.HasPrefix(r, "\t")) {
			continue
		}
		if strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "* ") || strings.HasPrefix(s, "+ ") {
			flush()
			s = strings.TrimSpace(s[2:])
		}
		if digits, rest, ok := strings.Cut(s, ". "); ok && digits != "" && strings.Trim(digits, "0123456789") == "" {
			flush()
			s = strings.TrimSpace(rest)
		}
		if len(lines) == 0 {
			start = i + 1
		}
		lines = append(lines, s)
	}
	flush()
	return out
}
