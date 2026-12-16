package devconfig

import "strings"

// expandMachinePath expands the %NAME% references in a path a machine policy
// names, with vars: the machine-level folders, never this process's
// environment (an elevated process on Windows inherits the developer's, and
// a variable the governed agent can set must not move an administrator's
// write). Names match case-insensitively, as Windows matches them. A path
// that refers to any other variable, or holds a lone %, is refused with "".
func expandMachinePath(raw string, vars map[string]string) string {
	upper := make(map[string]string, len(vars))
	for k, v := range vars {
		if v != "" {
			upper[strings.ToUpper(k)] = v
		}
	}
	var b strings.Builder
	for rest := raw; ; {
		i := strings.IndexByte(rest, '%')
		if i < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:i])
		rest = rest[i+1:]
		j := strings.IndexByte(rest, '%')
		if j < 0 {
			return ""
		}
		v, ok := upper[strings.ToUpper(rest[:j])]
		if !ok {
			return ""
		}
		b.WriteString(v)
		rest = rest[j+1:]
	}
	return b.String()
}
