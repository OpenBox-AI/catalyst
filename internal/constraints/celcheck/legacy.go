package celcheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// FromLegacy converts a typed exact check (path_scope, design_tokens or
// sequence, as a rule file or the backend stores it) to the CEL expression
// that decides every call the same way. The conversion is deterministic:
// globs and patterns are sorted, so the same check always gives the same
// expression. testdata/legacy-to-cel.json is the shared contract.
func FromLegacy(check map[string]any) (string, error) {
	kind, _ := check["kind"].(string)
	switch kind {
	case "path_scope":
		deny, allow := strs(check["deny"]), strs(check["allow"])
		if len(deny)+len(allow) == 0 {
			return "", fmt.Errorf("path_scope needs a deny or an allow glob")
		}
		var terms []string
		for _, g := range deny {
			terms = append(terms, "changed("+lit(g)+")")
		}
		if len(allow) > 0 {
			terms = append(terms, "changed_outside("+list(allow)+")")
		}
		return strings.Join(terms, " || "), nil
	case "design_tokens":
		ref, _ := check["allowlist_reference"].(string)
		files, patterns := strs(check["files"]), strs(check["patterns"])
		if ref == "" || len(patterns) == 0 {
			return "", fmt.Errorf("design_tokens needs an allowlist_reference and a pattern")
		}
		if len(files) == 0 {
			files = []string{"**"}
		}
		return "token_violations(" + lit(ref) + ", " + list(files) + ", " + list(patterns) + ") > 0", nil
	case "sequence":
		req := strs(check["require"])
		ref, read := slices.Contains(req, "ticket_reference"), slices.Contains(req, "ticket_read")
		switch {
		case ref && read:
			return "session.first_change && (!ticket_mentioned() || !ticket_read())", nil
		case ref:
			return "session.first_change && !ticket_mentioned()", nil
		case read:
			return "session.first_change && !ticket_read()", nil
		}
		return "", fmt.Errorf("sequence needs ticket_reference or ticket_read")
	case "judged":
		return "", fmt.Errorf("a judged check has no exact form")
	}
	return "", fmt.Errorf("unknown check kind %q", kind)
}

// strs reads a list of strings from a decoded check, sorted.
func strs(v any) []string {
	var out []string
	switch t := v.(type) {
	case []string:
		out = slices.Clone(t)
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// lit is a CEL string literal; JSON's string escapes are valid CEL.
func lit(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func list(ss []string) string {
	q := make([]string, 0, len(ss))
	for _, s := range ss {
		q = append(q, lit(s))
	}
	return "[" + strings.Join(q, ", ") + "]"
}
