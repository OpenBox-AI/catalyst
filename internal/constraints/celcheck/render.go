package celcheck

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Bounds on a compiled condition.
const (
	MaxConditionNodes = 12
	MaxConditionDepth = 4
)

// Condition is what the selected model fills when it compiles a rule: all,
// any, not, or one call of a helper with string arguments. Exactly one of
// the fields is set. It is stored beside the rendered expression so a
// developer can see what the model produced.
type Condition struct {
	All  []Condition `json:"all,omitempty"`
	Any  []Condition `json:"any,omitempty"`
	Not  *Condition  `json:"not,omitempty"`
	Call string      `json:"call,omitempty"`
	Args []string    `json:"args,omitempty"`
}

// Node is one node of the flat form the helper returns: node 0 is the root.
type Node struct {
	Op       string
	Call     string
	Args     []string
	Children []int
}

// AppliesTo is which calls a check can concern: the action kinds, and for
// changes the paths (["**"] for any). A call outside it cannot break the
// rule, so it is the cheap pre-filter before evaluation.
type AppliesTo struct {
	Kinds []string `json:"kinds"`
	Paths []string `json:"paths"`
}

// Rendered is a condition rendered to CEL with what it applies to.
type Rendered struct {
	Expr      string
	AppliesTo AppliesTo
}

// helperSpec is a helper the model may call: its argument count (-1 for one
// or more), which arguments are globs and regexes, and the kind of call it
// concerns.
type helperSpec struct {
	args    int
	globs   []int
	regexes []int
	kind    string
	anyPath bool // concerns every path, not just its globs
}

var modelHelpers = map[string]helperSpec{
	"changed":          {args: 1, globs: []int{0}, kind: "change"},
	"changed_outside":  {args: -1, globs: []int{-1}, kind: "change", anyPath: true},
	"added_matches":    {args: 2, globs: []int{0}, regexes: []int{1}, kind: "change"},
	"removed_matches":  {args: 2, globs: []int{0}, regexes: []int{1}, kind: "change"},
	"command_matches":  {args: 1, regexes: []int{0}, kind: "command"},
	"history_has":      {args: 2, globs: []int{1}, kind: "change", anyPath: true},
	"ticket_read":      {args: 0, kind: "change", anyPath: true},
	"ticket_mentioned": {args: 0, kind: "change", anyPath: true},
	"token_violations": {args: 1, globs: []int{0}, kind: "change"},
}

// FromNodes turns the helper's flat nodes into a condition: node 0 is the
// root, every other node is the child of exactly one node, and there are no
// cycles.
func FromNodes(nodes []Node) (Condition, error) {
	if len(nodes) == 0 {
		return Condition{}, errors.New("the condition is empty")
	}
	if len(nodes) > MaxConditionNodes {
		return Condition{}, fmt.Errorf("the condition has more than %d nodes", MaxConditionNodes)
	}
	used := make([]bool, len(nodes))
	used[0] = true
	var build func(i, depth int) (Condition, error)
	build = func(i, depth int) (Condition, error) {
		if depth > MaxConditionDepth {
			return Condition{}, fmt.Errorf("the condition is deeper than %d", MaxConditionDepth)
		}
		n := nodes[i]
		var kids []Condition
		for _, k := range n.Children {
			if k <= 0 || k >= len(nodes) || used[k] {
				return Condition{}, fmt.Errorf("node %d names child %d, which is out of range or already used", i, k)
			}
			used[k] = true
			c, err := build(k, depth+1)
			if err != nil {
				return Condition{}, err
			}
			kids = append(kids, c)
		}
		switch n.Op {
		case "call":
			if len(kids) > 0 {
				return Condition{}, fmt.Errorf("call node %d has children", i)
			}
			return Condition{Call: n.Call, Args: slices.Clone(n.Args)}, nil
		case "not":
			if len(kids) != 1 {
				return Condition{}, fmt.Errorf("not node %d needs one child", i)
			}
			return Condition{Not: &kids[0]}, nil
		case "all", "any":
			if len(kids) == 0 {
				return Condition{}, fmt.Errorf("%s node %d has no children", n.Op, i)
			}
			if n.Op == "all" {
				return Condition{All: kids}, nil
			}
			return Condition{Any: kids}, nil
		}
		return Condition{}, fmt.Errorf("node %d has unknown op %q", i, n.Op)
	}
	c, err := build(0, 1)
	if err != nil {
		return Condition{}, err
	}
	if slices.Contains(used, false) {
		return Condition{}, errors.New("the condition has nodes no other node uses")
	}
	return c, nil
}

// Render validates a condition and renders it to CEL deterministically,
// then type-checks the result.
func Render(c Condition) (Rendered, error) {
	count := 0
	expr, scope, err := render(c, 1, &count, false)
	if err != nil {
		return Rendered{}, err
	}
	if _, err := Compile(expr); err != nil {
		return Rendered{}, err
	}
	return Rendered{Expr: expr, AppliesTo: scope.appliesTo()}, nil
}

// scope accumulates what a sub-condition applies to.
type scope struct {
	kinds   []string
	paths   []string
	anyPath bool
}

func (s scope) appliesTo() AppliesTo {
	kinds := slices.Clone(s.kinds)
	slices.Sort(kinds)
	paths := []string{"**"}
	if !s.anyPath && len(s.paths) > 0 {
		paths = slices.Clone(s.paths)
		slices.Sort(paths)
		paths = slices.Compact(paths)
	}
	return AppliesTo{Kinds: slices.Compact(kinds), Paths: paths}
}

func render(c Condition, depth int, count *int, nested bool) (string, scope, error) {
	*count++
	if *count > MaxConditionNodes {
		return "", scope{}, fmt.Errorf("the condition has more than %d nodes", MaxConditionNodes)
	}
	if depth > MaxConditionDepth {
		return "", scope{}, fmt.Errorf("the condition is deeper than %d", MaxConditionDepth)
	}
	set := 0
	for _, b := range []bool{len(c.All) > 0, len(c.Any) > 0, c.Not != nil, c.Call != ""} {
		if b {
			set++
		}
	}
	if set != 1 {
		return "", scope{}, errors.New("each condition node is exactly one of all, any, not or call")
	}
	switch {
	case c.Call != "":
		return renderCall(c)
	case c.Not != nil:
		inner, s, err := render(*c.Not, depth+1, count, true)
		if err != nil {
			return "", scope{}, err
		}
		// A negation is true for calls the inner condition never looks at,
		// so it concerns every path of the kinds it reads.
		s.anyPath = true
		return "!" + inner, s, nil
	}
	kids, op := c.All, " && "
	if len(c.Any) > 0 {
		kids, op = c.Any, " || "
	}
	parts := make([]string, 0, len(kids))
	var out scope
	first := true
	for _, k := range kids {
		e, s, err := render(k, depth+1, count, len(kids) > 1)
		if err != nil {
			return "", scope{}, err
		}
		parts = append(parts, e)
		if op == " || " {
			out.kinds = append(out.kinds, s.kinds...)
			out.paths = append(out.paths, s.paths...)
			out.anyPath = out.anyPath || s.anyPath
			continue
		}
		// A conjunction is true only where every part is: its kinds are the
		// common kinds, and any part bound to paths bounds it.
		if first {
			out.kinds = s.kinds
		} else {
			out.kinds = intersect(out.kinds, s.kinds)
		}
		first = false
		if !s.anyPath {
			out.paths = append(out.paths, s.paths...)
		}
	}
	if op == " && " && len(out.paths) == 0 {
		out.anyPath = true
	}
	e := strings.Join(parts, op)
	if nested && len(kids) > 1 {
		e = "(" + e + ")"
	}
	return e, out, nil
}

func renderCall(c Condition) (string, scope, error) {
	spec, ok := modelHelpers[c.Call]
	if !ok {
		return "", scope{}, fmt.Errorf("%q is not a helper a rule may use", c.Call)
	}
	if (spec.args >= 0 && len(c.Args) != spec.args) || (spec.args < 0 && len(c.Args) == 0) {
		return "", scope{}, fmt.Errorf("%s takes %d argument(s), not %d", c.Call, spec.args, len(c.Args))
	}
	s := scope{kinds: []string{spec.kind}, anyPath: spec.anyPath}
	for i, a := range c.Args {
		if slices.Contains(spec.globs, i) || slices.Contains(spec.globs, -1) {
			if err := validGlob(a); err != nil {
				return "", scope{}, err
			}
			s.paths = append(s.paths, a)
		}
		if slices.Contains(spec.regexes, i) {
			if _, err := compileRegex(a); err != nil {
				return "", scope{}, err
			}
		}
	}
	if spec.kind == "command" {
		s.anyPath = false
	}
	var e string
	switch {
	case spec.args < 0:
		e = c.Call + "(" + list(c.Args) + ")"
	default:
		lits := make([]string, 0, len(c.Args))
		for _, a := range c.Args {
			lits = append(lits, lit(a))
		}
		e = c.Call + "(" + strings.Join(lits, ", ") + ")"
	}
	if c.Call == "token_violations" {
		e += " > 0"
	}
	return e, s, nil
}

// validGlob: a repo-relative glob with forward slashes that stays inside the
// repository.
func validGlob(g string) error {
	switch {
	case g == "" || len(g) > 512:
		return errors.New("a glob is 1..512 characters")
	case strings.HasPrefix(g, "/") || strings.Contains(g, `\`) || (len(g) > 1 && g[1] == ':'):
		return fmt.Errorf("glob %q must be repo-relative with forward slashes", g)
	case slices.Contains(strings.Split(g, "/"), ".."):
		return fmt.Errorf("glob %q escapes the repository", g)
	}
	return nil
}

func intersect(a, b []string) []string {
	var out []string
	for _, x := range a {
		if slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}
