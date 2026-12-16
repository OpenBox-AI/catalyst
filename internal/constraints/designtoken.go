package constraints

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// TokenPattern is one literal-styling pattern the design_tokens check counts.
// Capture group 1 is the value compared with the allowlist; Exemptable is
// false for a pattern no allowlist value can excuse (an inline style object).
type TokenPattern struct {
	Name       string
	Expr       *regexp.Regexp
	Exemptable bool
}

// TokenPatterns is the compiled pattern list, the single place the check's
// patterns live: a precision replay over real changes reads this list, and a
// pattern it drops is removed here. The replay over 50 merged frontend pull
// requests dropped three candidates for more than 10 % false hits: a raw hex
// colour (it fires on brand-logo SVG fills), a Tailwind arbitrary px value (it
// fires on component widths and heights) and a React inline style object (it
// fires on runtime-computed layout). Only the two colour patterns remain.
var TokenPatterns = []TokenPattern{
	// Tailwind arbitrary hex: text-[#ff5a1f].
	{Name: "bracket_hex", Expr: regexp.MustCompile(`-\[(#[0-9a-fA-F]{3,8})\]`), Exemptable: true},
	// A literal rgb()/rgba() colour.
	{Name: "rgb", Expr: regexp.MustCompile(`(rgba?\([^)]*\)?)`), Exemptable: true},
}

// classChars extends a bracket match left over the utility prefix, so the
// developer is shown text-[#ff5a1f] rather than -[#ff5a1f].
const classChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_:/.!"

// NormaliseTokenValue is how a value is compared: lowercase, no spaces,
// short hex (#abc, #abcd) expanded to its long form, and an rgb()/rgba()
// value's components joined by single commas whatever separated them
// (spaces, commas, the slash before an alpha), so rgb(255 0 0) equals
// rgb(255,0,0) and never equals rgb(25 50 0).
func NormaliseTokenValue(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if open := strings.IndexByte(v, '('); open > 0 && strings.HasPrefix(v, "rgb") {
		inner := strings.TrimSuffix(v[open+1:], ")")
		parts := strings.FieldsFunc(inner, func(r rune) bool { return r == ',' || r == '/' || r == ' ' || r == '\t' || r == '\n' })
		return strings.TrimSpace(v[:open]) + "(" + strings.Join(parts, ",") + ")"
	}
	v = strings.Join(strings.Fields(v), "")
	if len(v) == 4 || len(v) == 5 {
		if v[0] == '#' && isHex(v[1:]) {
			var b strings.Builder
			b.WriteByte('#')
			for i := 1; i < len(v); i++ {
				b.WriteByte(v[i])
				b.WriteByte(v[i])
			}
			return b.String()
		}
	}
	return v
}

func isHex(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

type tokenKey struct{ pattern, value string }

type tokenHit struct {
	key   tokenKey
	match string
}

// scanTokens returns every pattern hit in the lines that the allowlist does
// not exempt.
func scanTokens(ls []string, allow map[string]bool) []tokenHit {
	var out []tokenHit
	for _, l := range ls {
		for _, p := range TokenPatterns {
			for _, m := range p.Expr.FindAllStringSubmatchIndex(l, -1) {
				raw := l[m[2]:m[3]]
				value := NormaliseTokenValue(raw)
				if p.Exemptable && (allow[value] || strings.Contains(value, "var(--")) {
					continue
				}
				start := m[2]
				if strings.HasPrefix(p.Name, "bracket_") {
					start = m[0]
					for start > 0 && strings.IndexByte(classChars, l[start-1]) >= 0 {
						start--
					}
					out = append(out, tokenHit{tokenKey{p.Name, value}, l[start:m[1]]})
					continue
				}
				out = append(out, tokenHit{tokenKey{p.Name, value}, raw})
			}
		}
	}
	return out
}

// CheckTokens runs a design_tokens check on one change in a file it covers.
// Per (pattern, normalised value) it counts occurrences added minus removed,
// and reports a violation only where that is positive: a legacy value already
// in the file never triggers, wherever the line moves, but one more copy of
// it does. A change to a file the allowlist was read from (the design system
// itself) and a deletion are not checked. When the change's content is not
// known the result is unavailable.
func CheckTokens(c Check, fc FileChange) []Finding {
	if c.Kind != KindDesignTokens || !c.Enforcing() || fc.Op == OpDelete {
		return nil
	}
	if fc.Coverage == CoverageUnavailable || fc.Path == "" {
		return []Finding{{Kind: KindDesignTokens, Result: ResultUnavailable, Fingerprint: Fingerprint(KindDesignTokens, "unavailable"),
			Reason: orDefault(fc.Reason, "the path of this change is not known")}}
	}
	canon := orDefault(fc.CanonicalPath, Canonical(fc.Path))
	if !tokenFileCovered(c.Allowlist, fc.Path, canon) {
		return nil
	}
	if fc.Coverage == CoveragePathOnly {
		return []Finding{{Kind: KindDesignTokens, Result: ResultUnavailable, Path: canon,
			Fingerprint: Fingerprint(KindDesignTokens, "unavailable"), Reason: orDefault(fc.Reason, "the content of this change is not known")}}
	}
	allow := make(map[string]bool, len(c.Allowlist.Values))
	for _, v := range c.Allowlist.Values {
		allow[NormaliseTokenValue(v)] = true
	}
	count := map[tokenKey]int{}
	first := map[tokenKey]string{}
	var order []tokenKey
	for _, h := range scanTokens(fc.Added, allow) {
		if _, seen := first[h.key]; !seen {
			first[h.key] = h.match
			order = append(order, h.key)
		}
		count[h.key]++
	}
	for _, h := range scanTokens(fc.Removed, allow) {
		count[h.key]--
	}
	sort.SliceStable(order, func(i, j int) bool { return first[order[i]] < first[order[j]] })
	var out []Finding
	for _, k := range order {
		if n := count[k]; n > 0 {
			out = append(out, Finding{Kind: KindDesignTokens, Result: ResultViolation, Path: canon,
				Fingerprint: Fingerprint(KindDesignTokens, k.pattern+" "+k.value), Match: first[k],
				Reason: fmt.Sprintf("%d new %s %s not in the design system", n, k.pattern, k.value)})
		}
	}
	return out
}

// tokenFileCovered reports whether a path is one the check covers: it
// matches the check's file globs and is not one of the allowlist's sources.
func tokenFileCovered(a *TokenAllowlist, given, canon string) bool {
	for _, s := range a.Sources {
		if s == given || s == canon || Canonical(s) == canon {
			return false
		}
	}
	for _, g := range a.Files {
		if Match(g, given) || Match(g, canon) {
			return true
		}
	}
	return false
}
