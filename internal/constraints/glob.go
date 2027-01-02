package constraints

import (
	"path"
	"path/filepath"
	"strings"
)

// maxBraceExpansions bounds what one pattern's {a,b} groups may expand to, so
// a hostile or mistyped pattern cannot cost more than a few hundred matches.
const maxBraceExpansions = 256

// Match reports whether the file path matches pattern. Both are compared
// slash-separated and cleaned. A "**" segment matches zero or more path
// segments; every other segment is a path.Match pattern; {a,b,c} groups
// expand to alternatives (not nested). A malformed pattern matches nothing.
func Match(pattern, file string) bool {
	for _, p := range ExpandBraces(pattern) {
		if matchSegments(splitSegments(p), splitSegments(file)) {
			return true
		}
	}
	return false
}

func splitSegments(p string) []string {
	p = filepath.ToSlash(p)
	if p == "" {
		return nil
	}
	p = path.Clean(p)
	return strings.Split(p, "/")
}

func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			rest := pat[1:]
			for len(rest) > 0 && rest[0] == "**" {
				rest = rest[1:]
			}
			if len(rest) == 0 {
				return true
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegments(rest, segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], segs[0])
		if err != nil || !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

// BalancedBraces reports that each brace of a pattern has its other half. A
// pattern with half a brace matches only a file with that brace in its name.
func BalancedBraces(p string) bool {
	depth := 0
	for _, r := range p {
		switch r {
		case '{':
			depth++
		case '}':
			if depth--; depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

// ExpandBraces turns "a.{ts,tsx}" into ["a.ts", "a.tsx"]. An unbalanced
// brace is left as written, and white space around an alternative is dropped (path.Match then treats it literally).
func ExpandBraces(p string) []string {
	out := []string{p}
	for {
		var next []string
		expanded := false
		for _, s := range out {
			open := strings.IndexByte(s, '{')
			if open < 0 {
				next = append(next, s)
				continue
			}
			end := strings.IndexByte(s[open:], '}')
			if end < 0 {
				next = append(next, s)
				continue
			}
			end += open
			expanded = true
			for _, alt := range strings.Split(s[open+1:end], ",") {
				next = append(next, s[:open]+strings.TrimSpace(alt)+s[end+1:])
			}
		}
		if len(next) > maxBraceExpansions {
			return next[:maxBraceExpansions]
		}
		out = next
		if !expanded {
			return out
		}
	}
}
