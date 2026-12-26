package shellcmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// WorktreeCleanup records absolute paths and an optional branch name.
// Destination is empty if the script does not make a backup.
type WorktreeCleanup struct {
	Start, Target, Directory, Branch, Destination string
}

// ResolveWorktreeCleanup refines only the path evidence for an ordered worktree
// cleanup. The caller must still verify the checkouts and apply their rules.
// Keep Parse's ordinary bindings, redirects and self-protection unchanged.
// An unsupported construct anywhere discards the entire refinement.
func ResolveWorktreeCleanup(script, cwd string, p Parsed) (WorktreeCleanup, bool) {
	if p.Unavailable || p.HomeEdits || p.UnreadAssign || !cleanRulePath(cwd) ||
		len(script) > 16<<10 || len(p.Calls) > 128 || !strings.Contains(script, "worktree") {
		return WorktreeCleanup{}, false
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(script), "")
	if err != nil {
		return WorktreeCleanup{}, false
	}
	r := rulePaths{bindings: map[string]string{"PWD": filepath.ToSlash(cwd)}, calls: make(map[int]*Call)}
	for i := range p.Calls {
		c := &p.Calls[i]
		if c.DirectNameEnd == 0 || len(c.Wrappers) != 0 || len(c.Redirects) != 0 || len(c.globs) != 0 {
			return WorktreeCleanup{}, false
		}
		r.calls[c.DirectNameStart] = c
	}
	for _, stmt := range f.Stmts {
		valid := true
		syntax.Walk(stmt, func(n syntax.Node) bool {
			valid = valid && r.visit(n, stmt.Cmd)
			return valid
		})
		if !valid {
			return WorktreeCleanup{}, false
		}
	}
	if len(r.calls) != 0 || r.Target == "" || !r.keepsCommands(p.Calls) {
		return WorktreeCleanup{}, false
	}
	r.Start = cwd
	return r.WorktreeCleanup, true
}

type rulePaths struct {
	WorktreeCleanup
	bindings   map[string]string
	calls      map[int]*Call
	errexit    bool
	pathPrefix string
}

// Only direct top-level statements may change state. Traverse checks too,
// including both sides of a pipe and commands inside substitutions.
func (r *rulePaths) visit(n syntax.Node, top syntax.Command) bool {
	switch x := n.(type) {
	case *syntax.Stmt:
		return !x.Background && !x.Coprocess && !x.Negated && len(x.Redirs) == 0
	case *syntax.DeclClause:
		return x == top && x.Variant.Value == "export" && r.assign(x.Args)
	case *syntax.CallExpr:
		if len(x.Args) == 0 {
			return x == top && r.assign(x.Assigns)
		}
		pos := int(x.Args[0].Pos().Offset())
		c := r.calls[pos]
		delete(r.calls, pos)
		if c == nil || len(x.Assigns) != 0 || x.Args[0].Lit() != c.Name || len(x.Args) != len(c.Argv) {
			return false
		}
		return r.call(c, x.Args, x == top)
	case *syntax.BinaryCmd:
		return x.Op == syntax.Pipe
	case *syntax.IfClause:
		return true
	case syntax.Command, *syntax.ProcSubst, *syntax.ArithmExp, *syntax.ExtGlob:
		return false
	case *syntax.CmdSubst:
		return !x.Backquotes && !x.TempFile && !x.ReplyVar
	case *syntax.ParamExp:
		if x.Param == nil {
			return false
		}
		name := x.Param.Value
		v := printWord(&syntax.Word{Parts: []syntax.WordPart{x}})
		return v == "$"+name || v == "${"+name+"}"
	}
	return true
}

func (r *rulePaths) assign(args []*syntax.Assign) bool {
	for _, a := range args {
		if r.Directory != "" || a.Name == nil || a.Naked || a.Append || a.Index != nil || a.Array != nil || a.Value == nil {
			return false
		}
		name := a.Name.Value
		if _, exists := r.bindings[name]; exists || strings.HasPrefix(strings.ToUpper(name), "GIT_") || slices.Contains(HomeVars, name) {
			return false
		}
		if name == "PATH" {
			// Accept one quoted home-relative prefix with the inherited search path.
			suffix, ok := strings.CutPrefix(printWord(a.Value), `"$HOME/`)
			if !ok {
				return false
			}
			suffix, ok = strings.CutSuffix(suffix, `:$PATH"`)
			if !ok || !fs.ValidPath(suffix) || !filepath.IsLocal(suffix) || strings.ContainsAny(suffix, "\\\":$`;&*?[]{}") {
				return false
			}
			r.pathPrefix = suffix
			r.bindings[name] = ""
			continue
		}
		// Only plain local names or simple exported settings. In particular,
		// reject loader overrides, shell options and computed parameters.
		if len(name) > 1 && strings.ToLower(name) != name {
			switch name {
			case "GOMAXPROCS", "CARGO_BUILD_JOBS", "VITEST_MAX_WORKERS":
				v := a.Value.Lit()
				if v == "" || strings.Trim(v, "0123456789") != "" {
					return false
				}
			default:
				return false
			}
		}
		if name == "path" || name == "cdpath" || name == "status" {
			return false
		}
		value, ok := plainWord(a.Value)
		if v := printWord(a.Value); v == `"$PWD"` || v == `"${PWD}"` {
			value, ok = r.bindings["PWD"]
		}
		if !ok || value == "" || strings.ContainsAny(value, "*?[]{}~\\") || zshColonEquals(a.Value, &state{}) {
			return false
		}
		st := state{locals: map[string]string{"PWD": r.bindings["PWD"]}}
		var w walker
		w.localAssign(a, &st)
		if st.locals[name] != value {
			return false
		}
		r.bindings[name] = value
	}
	return true
}

// A PATH prefix must not shadow a command, including via the backup itself.
// Inspect names only. Never execute a program from the proposed search path.
func (r *rulePaths) keepsCommands(calls []Call) bool {
	if r.pathPrefix == "" {
		return true
	}
	if len(calls) == 0 || !cleanRulePath(calls[0].home) {
		return false
	}
	dir := filepath.Join(calls[0].home, filepath.FromSlash(r.pathPrefix))
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return true
	} else if err != nil {
		return false
	}
	seen := make(map[string]bool)
	for _, c := range calls {
		if seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		for _, ext := range []string{"", ".exe", ".cmd", ".bat", ".com"} {
			if strings.EqualFold(filepath.Base(r.Destination), c.Name+ext) {
				return false
			}
			if _, err := os.Lstat(filepath.Join(dir, c.Name+ext)); !os.IsNotExist(err) {
				return false
			}
		}
	}
	return true
}

func (r *rulePaths) call(c *Call, args []*syntax.Word, direct bool) bool {
	switch c.Name {
	case "test":
		return ReadsOnly(*c)
	case "echo", "cmp", "grep", "exit":
		return true
	case "set":
		r.errexit = direct && c.Literal && slices.Equal(c.Argv, []string{"set", "-e"})
		return r.errexit
	case "git":
		if c.Literal && len(args) > 1 {
			switch c.Argv[1] {
			case "log", "rev-parse", "status", "merge-base":
				return ReadsOnly(*c)
			case "worktree":
				if slices.Equal(c.Argv, []string{"git", "worktree", "list", "--porcelain"}) {
					return true
				}
			}
		}
	case "cp", "cd":
	default:
		return false
	}
	argv, ok := r.resolve(c, args)
	if !direct || !ok {
		return false
	}
	switch c.Name {
	case "cp":
		if r.Destination != "" || r.Directory != "" || len(args) != 3 || strings.HasPrefix(argv[1], "-") || !cleanRulePath(argv[2]) {
			return false
		}
		r.Destination = filepath.FromSlash(argv[2])
	case "cd":
		if r.Directory != "" || !r.errexit || len(args) != 2 || !cleanRulePath(argv[1]) {
			return false
		}
		r.Directory = filepath.FromSlash(argv[1])
		delete(r.bindings, "PWD")
	case "git":
		if r.Directory == "" || len(args) != 4 {
			return false
		}
		switch {
		case r.Target == "" && argv[1] == "worktree" && argv[2] == "remove" && cleanRulePath(argv[3]):
			r.Target = filepath.FromSlash(argv[3])
		case r.Target != "" && r.Branch == "" && argv[1] == "branch" && argv[2] == "-d" && !strings.HasPrefix(argv[3], "-"):
			r.Branch = argv[3]
		default:
			return false
		}
	}
	return true
}

func cleanRulePath(path string) bool {
	path = filepath.FromSlash(path)
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.HasPrefix(filepath.ToSlash(path), "//")
}

// Only double-quoted, simple variable references can supply a path. Never
// feed a computed value back through the shell parser as source.
func (r *rulePaths) resolve(c *Call, args []*syntax.Word) ([]string, bool) {
	argv := slices.Clone(c.Argv)
	for i, arg := range args {
		if value, plain := plainWord(arg); plain && value == argv[i] {
			continue
		}
		if len(arg.Parts) != 1 {
			return nil, false
		}
		q, ok := arg.Parts[0].(*syntax.DblQuoted)
		if !ok || q.Dollar {
			return nil, false
		}
		var b strings.Builder
		for _, part := range q.Parts {
			switch x := part.(type) {
			case *syntax.Lit:
				if strings.Contains(x.Value, "\\") {
					return nil, false
				}
				b.WriteString(x.Value)
			case *syntax.ParamExp:
				if x.Param == nil || r.bindings[x.Param.Value] == "" {
					return nil, false
				}
				b.WriteString(r.bindings[x.Param.Value])
			default:
				return nil, false
			}
			if b.Len() > 4096 {
				return nil, false
			}
		}
		argv[i] = b.String()
	}
	return argv, true
}
