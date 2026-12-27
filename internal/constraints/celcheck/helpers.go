package celcheck

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/functions"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/common/types/traits"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// The helpers an exact check may call besides CEL's standard functions and
// the strings extension. Each reads the call it is evaluated for. A helper
// that finds a breaking change answers true even when another change could
// not be inspected; with nothing found and a change it could not inspect, it
// is an error, never a silent pass.
//
//	path_matches(path, glob)           the glob matches the path
//	changed(glob)                      a change (or a rename's old path) matches the glob
//	changed_outside([globs])           a change inside the repository matches none of the globs
//	added_matches(glob, regex)         an added line of a change under glob matches the regex
//	removed_matches(glob, regex)       a removed line of a change under glob matches the regex
//	command_matches(regex)             the shell command matches the regex
//	history_has(kind, glob)            an earlier call of the kind ("" for any) has a target under glob
//	ticket_read()                      the referenced ticket was read (error when no read can be proven)
//	ticket_mentioned()                 the branch or prompts reference a ticket key
//	token_violations(glob)             raw hex and rgb colour values added under glob
//	token_violations(ref, [files], [patterns])  colour values added that the design system file ref does not define
const (
	ovPathMatches     = "path_matches_string_string"
	ovChanged         = "changed_string"
	ovChangedOutside  = "changed_outside_list_string"
	ovAddedMatches    = "added_matches_string_string"
	ovRemovedMatches  = "removed_matches_string_string"
	ovCommandMatches  = "command_matches_string"
	ovHistoryHas      = "history_has_string_string"
	ovTicketRead      = "ticket_read"
	ovTicketMentioned = "ticket_mentioned"
	ovTokens          = "token_violations_string"
	ovTokensAllowlist = "token_violations_string_list_list"
)

// Helpers lists every helper name, the set the compiler may emit.
var Helpers = []string{"path_matches", "changed", "changed_outside", "added_matches", "removed_matches",
	"command_matches", "history_has", "ticket_read", "ticket_mentioned", "token_violations"}

var listOfString = cel.ListType(cel.StringType)

func helperDecls() []cel.EnvOption {
	s, b, i := cel.StringType, cel.BoolType, cel.IntType
	return []cel.EnvOption{
		cel.Function("path_matches", cel.Overload(ovPathMatches, []*cel.Type{s, s}, b)),
		cel.Function("changed", cel.Overload(ovChanged, []*cel.Type{s}, b)),
		cel.Function("changed_outside", cel.Overload(ovChangedOutside, []*cel.Type{listOfString}, b)),
		cel.Function("added_matches", cel.Overload(ovAddedMatches, []*cel.Type{s, s}, b)),
		cel.Function("removed_matches", cel.Overload(ovRemovedMatches, []*cel.Type{s, s}, b)),
		cel.Function("command_matches", cel.Overload(ovCommandMatches, []*cel.Type{s}, b)),
		cel.Function("history_has", cel.Overload(ovHistoryHas, []*cel.Type{s, s}, b)),
		cel.Function("ticket_read", cel.Overload(ovTicketRead, []*cel.Type{}, b)),
		cel.Function("ticket_mentioned", cel.Overload(ovTicketMentioned, []*cel.Type{}, b)),
		cel.Function("token_violations",
			cel.Overload(ovTokens, []*cel.Type{s}, i),
			cel.Overload(ovTokensAllowlist, []*cel.Type{s, listOfString, listOfString}, i)),
	}
}

// bindings are the helpers' implementations for one call.
func (c Call) bindings() []*functions.Overload {
	str := func(v ref.Val) string { s, _ := v.(types.String); return string(s) }
	boolOrErr := func(ok bool, err error) ref.Val {
		if err != nil {
			return types.WrapErr(err)
		}
		return types.Bool(ok)
	}
	return []*functions.Overload{
		{Operator: ovPathMatches, Binary: func(p, g ref.Val) ref.Val { return types.Bool(constraints.Match(str(g), str(p))) }},
		{Operator: ovChanged, Unary: func(g ref.Val) ref.Val {
			return boolOrErr(c.pathScope(constraints.Check{Deny: []string{str(g)}}))
		}},
		{Operator: ovChangedOutside, Unary: func(l ref.Val) ref.Val {
			globs, err := stringList(l)
			if err != nil {
				return types.WrapErr(err)
			}
			if len(globs) == 0 {
				return types.WrapErr(errors.New("changed_outside needs at least one glob"))
			}
			return boolOrErr(c.pathScope(constraints.Check{Allow: globs}))
		}},
		{Operator: ovAddedMatches, Binary: func(g, re ref.Val) ref.Val { return boolOrErr(c.linesMatch(str(g), str(re), true)) }},
		{Operator: ovRemovedMatches, Binary: func(g, re ref.Val) ref.Val { return boolOrErr(c.linesMatch(str(g), str(re), false)) }},
		{Operator: ovCommandMatches, Unary: func(re ref.Val) ref.Val {
			rx, err := compileRegex(str(re))
			if err != nil {
				return types.WrapErr(err)
			}
			return types.Bool(c.Input.Action.Command != "" && rx.MatchString(c.Input.Action.Command))
		}},
		{Operator: ovHistoryHas, Binary: func(k, g ref.Val) ref.Val {
			kind, glob := str(k), str(g)
			unknown := false
			for _, h := range c.Input.Session.History {
				switch {
				case h.KindKnown() && kind != "" && h.Kind != kind:
				case !h.Known():
					unknown = true
				case constraints.Match(glob, h.Target):
					return types.True
				}
			}
			if unknown {
				return types.WrapErr(ErrHistoryGap)
			}
			return types.False
		}},
		{Operator: ovTicketRead, Function: func(...ref.Val) ref.Val { return boolOrErr(c.ticketRead()) }},
		{Operator: ovTicketMentioned, Function: func(...ref.Val) ref.Val {
			return types.Bool(ticketKey.MatchString(c.Input.Session.TicketKey))
		}},
		{Operator: ovTokens, Unary: func(g ref.Val) ref.Val {
			n, err := c.tokens("", []string{str(g)}, nil, []string{str(g)})
			if err != nil {
				return types.WrapErr(err)
			}
			return types.Int(n)
		}},
		{Operator: ovTokensAllowlist, Function: func(args ...ref.Val) ref.Val {
			files, err := stringList(args[1])
			if err != nil {
				return types.WrapErr(err)
			}
			patterns, err := stringList(args[2])
			if err != nil {
				return types.WrapErr(err)
			}
			n, err := c.tokens(str(args[0]), files, patterns, nil)
			if err != nil {
				return types.WrapErr(err)
			}
			return types.Int(n)
		}},
	}
}

var ticketKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}$`)

func stringList(v ref.Val) ([]string, error) {
	l, ok := v.(traits.Lister)
	if !ok {
		return nil, fmt.Errorf("expected a list of strings")
	}
	var out []string
	it := l.Iterator()
	for it.HasNext() == types.True {
		s, ok := it.Next().(types.String)
		if !ok {
			return nil, fmt.Errorf("expected a list of strings")
		}
		out = append(out, string(s))
	}
	return out, nil
}

var regexCache sync.Map // pattern -> *regexp.Regexp

func compileRegex(p string) (*regexp.Regexp, error) {
	if r, ok := regexCache.Load(p); ok {
		return r.(*regexp.Regexp), nil
	}
	r, err := regexp.Compile(p)
	if err != nil {
		return nil, fmt.Errorf("invalid regex %q: %v", p, err)
	}
	regexCache.Store(p, r)
	return r, nil
}

// absGlobs anchors repo-relative globs at the root, as the authored rule
// evaluator does.
func (c Call) absGlobs(globs []string) []string {
	out := make([]string, 0, len(globs))
	for _, g := range globs {
		out = append(out, filepath.ToSlash(filepath.Join(c.Root, filepath.FromSlash(g))))
	}
	return out
}

// pathScope runs the path scope check over every change: a violation in
// any change is true; otherwise a change it could not inspect is an error.
func (c Call) pathScope(chk constraints.Check) (bool, error) {
	chk.Kind, chk.Root = constraints.KindPathScope, c.Root
	chk.Deny, chk.Allow = c.absGlobs(chk.Deny), c.absGlobs(chk.Allow)
	unavailable := false
	for _, fc := range c.Changes {
		for _, f := range constraints.CheckPath(chk, fc) {
			switch f.Result {
			case constraints.ResultViolation:
				return true, nil
			case constraints.ResultUnavailable:
				unavailable = true
			}
		}
	}
	if unavailable {
		return false, errors.New("a changed path could not be inspected")
	}
	return false, nil
}

func (c Call) linesMatch(glob, pattern string, added bool) (bool, error) {
	rx, err := compileRegex(pattern)
	if err != nil {
		return false, err
	}
	unavailable := false
	for _, ch := range c.Input.Action.Changes {
		if ch.Path == "" || ch.Coverage == constraints.CoverageUnavailable {
			unavailable = true
			continue
		}
		if !constraints.Match(glob, ch.Path) {
			continue
		}
		if ch.Coverage == constraints.CoveragePathOnly {
			unavailable = true
			continue
		}
		lines := ch.Removed
		if added {
			lines = ch.Added
		}
		if slices.ContainsFunc(lines, rx.MatchString) {
			return true, nil
		}
	}
	if unavailable {
		return false, errors.New("a change's content could not be inspected")
	}
	return false, nil
}

func (c Call) ticketRead() (bool, error) {
	s := c.Input.Session
	if s.TicketKey != "" && slices.Contains(s.TicketsRead, s.TicketKey) {
		return true, nil
	}
	if s.ReadUnprovable {
		return false, errors.New("this host cannot show whether the ticket was read")
	}
	return false, nil
}

// tokenPatterns are the colour patterns the scanner reports.
var tokenPatterns = map[string]func(match string) bool{
	"hex": func(m string) bool { return strings.Contains(m, "#") },
	"rgb": func(m string) bool { return strings.HasPrefix(strings.ToLower(m), "rgb") },
}

// tokens counts design-token violations in the changes. With ref set, the
// allowlist is read from that file and files are the globs it covers;
// without it, every colour value added under files counts. patterns nil
// means every pattern the scanner reports.
func (c Call) tokens(ref string, files, patterns, only []string) (int, error) {
	if len(c.Changes) == 0 {
		return 0, nil
	}
	allow := &constraints.TokenAllowlist{Files: c.absGlobs(files)}
	if ref != "" {
		a, err := constraints.AllowlistFromReference(c.Root, ref, files)
		if err != nil {
			return 0, err
		}
		allow = a
	}
	var accept []func(string) bool
	unsupported := false
	for _, p := range patterns {
		if fn, ok := tokenPatterns[p]; ok {
			accept = append(accept, fn)
		} else {
			unsupported = true
		}
	}
	chk := constraints.Check{Kind: constraints.KindDesignTokens, Root: c.Root, Allowlist: allow}
	n, notInspectable := 0, false
	for i, fc := range c.Changes {
		if only != nil && !constraints.Match(only[0], c.Input.Action.Changes[i].Path) && c.Input.Action.Changes[i].Path != "" {
			continue
		}
		for _, f := range constraints.CheckTokens(chk, fc) {
			switch f.Result {
			case constraints.ResultViolation:
				if patterns == nil || slices.ContainsFunc(accept, func(ok func(string) bool) bool { return ok(f.Match) }) {
					n++
				}
			case constraints.ResultUnavailable:
				notInspectable = true
			}
		}
	}
	switch {
	case n > 0:
		return n, nil
	case unsupported:
		return 0, errors.New("a requested token pattern cannot be scanned for")
	case notInspectable:
		return 0, errors.New("a change's content could not be inspected")
	}
	return 0, nil
}
