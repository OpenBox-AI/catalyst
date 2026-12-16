package constraints

import (
	"path/filepath"
	"strings"
)

// CheckPath runs a path_scope check on one change: a violation when any of
// its paths (new and old, given and canonical) matches a Deny glob, or lies
// under the project root and matches no Allow glob. A change whose path is
// unknown is one unavailable finding. The match is the path relative to the
// project root.
func CheckPath(c Check, fc FileChange) []Finding {
	return checkPath(c, fc, nil)
}

func checkPath(c Check, fc FileChange, accepted []Constraint) []Finding {
	if c.Kind != KindPathScope || !c.Enforcing() {
		return nil
	}
	if fc.Coverage == CoverageUnavailable || fc.Path == "" {
		return []Finding{{Kind: KindPathScope, Result: ResultUnavailable, Fingerprint: Fingerprint(KindPathScope, "unavailable"),
			Reason: orDefault(fc.Reason, "the path of this change is not known")}}
	}
	root, canonRoot := c.Root, ""
	if root != "" {
		canonRoot = Canonical(root)
	}
	for _, pair := range [][2]string{{fc.Path, fc.CanonicalPath}, {fc.OldPath, fc.OldCanonicalPath}} {
		given, canon := pair[0], pair[1]
		if given == "" {
			continue
		}
		if canon == "" {
			canon = Canonical(given)
		}
		if violatesScope(c, given, canon, root, canonRoot) && !explicitlyPermitted(accepted, given, canon) {
			match := relativeTo(canon, canonRoot)
			if match == "" {
				match = relativeTo(given, root)
			}
			if match == "" { // outside the project root: the absolute path
				match = filepath.ToSlash(canon)
			}
			return []Finding{{Kind: KindPathScope, Result: ResultViolation, Path: canon,
				Fingerprint: Fingerprint(KindPathScope, match), Match: match}}
		}
	}
	return nil
}

// A positive path grant waives an inferred path restriction only for the
// matching endpoint. A passing deny-only rule grants no permissions.
func explicitlyPermitted(accepted []Constraint, given, canon string) bool {
	for _, c := range accepted {
		check := c.Check
		if c.Released || check == nil || check.Kind != KindPathScope || len(check.Allow) == 0 {
			continue
		}
		if check.Root == "" {
			continue
		}
		root := Canonical(check.Root)
		if !under(canon, root) || violatesScope(*check, given, canon, check.Root, root) {
			continue
		}
		lexical := pathAtRoot(given, check.Root, root)
		for _, g := range check.Allow {
			g = pathAtRoot(g, check.Root, root)
			if Match(g, lexical) && Match(g, canon) {
				return true
			}
		}
	}
	return false
}

// Map alternate spellings of the checkout (e.g. /var vs /private/var on
// macOS) to the same root. Keep the part inside the checkout verbatim, so
// an allowed symlink cannot silently grant access to its target elsewhere.
func pathAtRoot(p, root, canonicalRoot string) string {
	if canonicalRoot == "" || !filepath.IsAbs(p) || under(p, canonicalRoot) {
		return p
	}
	if under(p, root) {
		return filepath.Join(canonicalRoot, relativeTo(p, root))
	}
	for dir := p; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved == canonicalRoot {
			return filepath.Join(canonicalRoot, relativeTo(p, dir))
		}
	}
	return p
}

func violatesScope(c Check, given, canon, root, canonRoot string) bool {
	matches := func(g string) bool {
		if Match(g, given) || Match(g, canon) {
			return true
		}
		g = pathAtRoot(g, root, canonRoot)
		return Match(g, canon) || Match(g, pathAtRoot(given, root, canonRoot))
	}
	for _, g := range c.Deny {
		if matches(g) {
			return true
		}
	}
	if len(c.Allow) == 0 || root == "" {
		return false
	}
	if !under(given, root) && !under(canon, canonRoot) {
		return false
	}
	for _, g := range c.Allow {
		if matches(g) {
			return false
		}
	}
	return true
}

// under reports whether p is root or below it.
func under(p, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// relativeTo is p relative to root, slash-separated, when p is under root;
// otherwise empty.
func relativeTo(p, root string) string {
	if !under(p, root) {
		return ""
	}
	rel, _ := filepath.Rel(root, p)
	return filepath.ToSlash(rel)
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
