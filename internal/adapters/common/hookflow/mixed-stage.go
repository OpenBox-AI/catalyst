package hookflow

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// Keep the actual program and argument comparison on the original calls.
// For the literal grammar only, remove one verified data document. Its body
// is never parsed as the command that follows it.
func stagingCalls(cmd string, p shellcmd.Parsed, commands []facts.CommandFact) bool {
	if len(p.Calls) > 16 || len(p.Calls) != len(commands) {
		return false
	}
	if !strings.Contains(cmd, "<<") {
		return literalCalls(inspectionText, cmd, p, true)
	}
	for i, c := range p.Calls {
		if c.Heredoc == "" {
			continue
		}
		f := commands[i]
		if c.Name != "cat" || len(c.Argv) != 1 || len(c.Redirects) != 2 || !f.LiteralStdinComplete || f.LiteralStdinAmbiguous || f.LiteralStdin != c.Heredoc || c.PipeFrom != nil {
			return false
		}
		j := slices.IndexFunc(c.Redirects, func(r shellcmd.Redirect) bool { return r.Op == "<<" && r.Literal && r.Fd == "" })
		if j < 0 {
			return false
		}
		// Both parsers must place the exact body after the one quoted delimiter.
		start, end := c.HeredocStart, c.HeredocEnd
		// The parser includes the closing delimiter in the source span.
		bodyEnd := start + len(c.Heredoc)
		if start <= 0 || end <= bodyEnd || end >= len(cmd) || cmd[end] != '\n' || cmd[start:bodyEnd] != c.Heredoc || cmd[start-1] != '\n' {
			return false
		}
		delimiter, rest := cmd[bodyEnd:end], cmd[end+1:]
		if !plainPath.MatchString(delimiter) {
			return false
		}
		marker := "<<'" + delimiter + "'"
		header := cmd[:start]
		if strings.Count(header, marker) != 1 {
			return false
		}
		view := strings.Replace(header, marker, "", 1) + rest
		p.Calls = slices.Clone(p.Calls)
		p.Calls[i].Redirects = []shellcmd.Redirect{c.Redirects[1-j]}
		return literalCalls(inspectionText, view, p, true)
	}
	return false
}

// A write is disjoint from blanket staging only for a fresh, ordinary
// checkout entry. Existing files could be executable or linked. Bind the
// absence to the approval recheck. Do not resolve later execution through it.
type stageWrites map[string]effects.Kind

func (w stageWrites) record(root, base string, c shellcmd.Call, f facts.CommandFact) (scopeTarget, bool) {
	var name string
	kind := effects.KindWrite
	switch c.Name {
	case "mkdir":
		if !plainWriter(c, root) || len(c.Redirects) != 0 || len(f.Redirects) != 0 || !(len(c.Argv) == 2 || len(c.Argv) == 3 && c.Argv[1] == "-p") {
			return scopeTarget{}, false
		}
		name = c.Argv[len(c.Argv)-1]
	case "echo", "printf", "cat":
		if len(f.Redirects) != 1 || !shellcmd.RunsAsNamed(c) {
			return scopeTarget{}, false
		}
		var out shellcmd.Redirect
		if c.Name == "cat" {
			if len(c.Redirects) != 2 || !f.LiteralStdinComplete || c.Heredoc == "" {
				return scopeTarget{}, false
			}
			for _, r := range c.Redirects {
				if r.Op != "<<" {
					out = r
				}
			}
		} else {
			if len(c.Redirects) != 1 || !plainWriter(c, root) {
				return scopeTarget{}, false
			}
			out = c.Redirects[0]
		}
		if !out.Literal || out.Glob || out.Fd != "" && out.Fd != "1" || out.Op != ">" && out.Op != ">>" || f.Redirects[0].FD != 1 || f.Redirects[0].Target != out.Target || f.Redirects[0].Expands {
			return scopeTarget{}, false
		}
		name = out.Target
		if out.Op == ">>" {
			kind = effects.KindAppend
		}
	default:
		return scopeTarget{}, false
	}
	if !plainPath.MatchString(name) || !filepath.IsLocal(name) || strings.HasPrefix(name, "-") || slices.Contains(strings.Split(name, "/"), "..") {
		return scopeTarget{}, false
	}
	full := filepath.Join(base, name)
	t, ok := placeTarget(root, full, false)
	if !ok || t.id != "" || t.rel == "." || len(w) >= 16 {
		return scopeTarget{}, false
	}
	for part := range strings.SplitSeq(t.rel, "/") {
		if strings.HasPrefix(part, ".") {
			return scopeTarget{}, false
		}
	}
	if _, dup := w[full]; dup {
		return scopeTarget{}, false
	}
	w[full] = kind
	return t, true
}
