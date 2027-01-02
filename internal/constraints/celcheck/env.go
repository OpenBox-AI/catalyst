// Package celcheck evaluates exact checks: one CEL expression per rule, over
// the check input (internal/constraints/checkinput), true when the call
// breaks the rule. The expression may use CEL's standard functions, the
// strings extension, the macros all, exists, exists_one, filter and map, and
// the helpers in helpers.go; nothing else. It runs only on the developer's
// Mac.
package celcheck

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/common/types/traits"
	"github.com/google/cel-go/ext"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

// Bounds on one expression and one evaluation.
const (
	MaxExprBytes = 4 << 10
	// CostLimit is the runtime cost one evaluation may spend; an overrun is
	// an error, never a block.
	CostLimit = 1_000_000
)

// ErrCostLimit is an evaluation stopped by CostLimit.
var ErrCostLimit = errors.New("the check exceeded its evaluation cost limit")

// Object types of the input's variables.
const (
	actionType  = "checkinput.Action"
	sessionType = "checkinput.Session"
	repoType    = "checkinput.Repo"
	callType    = "checkinput.Call"
)

var (
	envOnce sync.Once
	envErr  error
	theEnv  *cel.Env
	checked sync.Map // sha256(expr) -> *Checked
)

// env is the one CEL environment: the input's typed variables, the helper
// declarations, the strings extension and the allowed macros.
func env() (*cel.Env, error) {
	envOnce.Do(func() {
		opts := []cel.EnvOption{
			ext.NativeTypes(ext.ParseStructTags(true),
				reflect.TypeOf(checkinput.Action{}), reflect.TypeOf(checkinput.Change{}),
				reflect.TypeOf(checkinput.Call{}), reflect.TypeOf(checkinput.Session{}), reflect.TypeOf(checkinput.Repo{})),
			cel.Variable("action", cel.ObjectType(actionType)),
			cel.Variable("session", cel.ObjectType(sessionType)),
			cel.Variable("repo", cel.ObjectType(repoType)),
			ext.Strings(),
			cel.ClearMacros(),
			cel.Macros(cel.AllMacro, cel.ExistsMacro, cel.ExistsOneMacro, cel.FilterMacro, cel.MapMacro),
		}
		opts = append(opts, helperDecls()...)
		// Last, so that it wraps the provider NativeTypes installs.
		opts = append(opts, func(e *cel.Env) (*cel.Env, error) {
			return cel.CustomTypeProvider(historyProvider{e.CELTypeProvider()})(e)
		})
		theEnv, envErr = cel.NewEnv(opts...)
	})
	return theEnv, envErr
}

// ErrHistoryGap is a check that needs an earlier call that was not kept.
var ErrHistoryGap = errors.New("the check needs an earlier action of this session that OpenBox did not keep")

// ErrHistoryRunning is a check whose answer depends on a call with no result.
var ErrHistoryRunning = errors.New("the check depends on an earlier action of this session that has not reported a result")

// ErrUnreadChange is a check of a file change whose path or content cannot
// be told before the action runs.
var ErrUnreadChange = errors.New("the files or lines the action changes could not be read beforehand")

// historyProvider makes a check an error where it reads a part of an earlier
// call that was not kept, or counts a history that lost calls. CEL then
// decides from the calls that are known where they are enough (exists with a
// match, all with a mismatch), so a gap never reads as proof that nothing
// happened.
type historyProvider struct{ types.Provider }

func (p historyProvider) FindStructFieldType(structType, field string) (*types.FieldType, bool) {
	ft, ok := p.Provider.FindStructFieldType(structType, field)
	if !ok || structType != callType && (structType != sessionType || field != "history") {
		return ft, ok
	}
	get, guarded := ft.GetFrom, *ft
	guarded.GetFrom = func(obj any) (any, error) {
		switch o := obj.(type) {
		case checkinput.Call:
			if !o.KindKnown() || field == "target" && !o.Known() {
				return nil, ErrHistoryGap
			}
		case checkinput.Session:
			if slices.ContainsFunc(o.History, func(c checkinput.Call) bool { return !c.KindKnown() }) {
				return uncountedList{types.NewDynamicList(theEnv.CELTypeAdapter(), o.History).(traits.Lister)}, nil
			}
		}
		return get(obj)
	}
	return &guarded, true
}

// uncountedList is a history whose length is not known.
type uncountedList struct{ traits.Lister }

func (uncountedList) Size() ref.Val { return types.WrapErr(ErrHistoryGap) }

// Checked is a parsed and type-checked expression, shared by every
// evaluation of the same expression in this process.
type Checked struct {
	Expr string
	ast  *cel.Ast
}

// ReadsCommand reports whether this check needs the command of the writer.
func (c *Checked) ReadsCommand() bool {
	reads := false
	ast.PreOrderVisit(c.ast.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		switch e.Kind() {
		case ast.CallKind:
			reads = reads || e.AsCall().FunctionName() == "command_matches"
		case ast.SelectKind:
			reads = reads || e.AsSelect().FieldName() == "command"
		}
	}))
	return reads
}

// commandPatterns are the patterns a check gives command_matches.
type commandPatterns struct {
	// triggers are what the rule is about, and exceptions those that stop it:
	// the ones under a negation. One used in a comparison is both.
	triggers, exceptions []string
	// Whether a pattern of either use is computed (["a", "b"].exists(p, …)).
	computedTrigger, computedException bool
}

func (c *Checked) commandPatterns() commandPatterns {
	var p commandPatterns
	lists := map[string][]string{} // the texts a loop variable stands for
	var walk func(e ast.Expr, trigger, exception bool)
	walk = func(e ast.Expr, trigger, exception bool) {
		switch e.Kind() {
		case ast.CallKind:
			call := e.AsCall()
			args := call.Args()
			switch call.FunctionName() {
			case "command_matches":
				texts := literalTexts(args[0])
				if args[0].Kind() == ast.IdentKind {
					texts = lists[args[0].AsIdent()]
				}
				if trigger {
					p.triggers = append(p.triggers, texts...)
					p.computedTrigger = p.computedTrigger || texts == nil
				}
				if exception {
					p.exceptions = append(p.exceptions, texts...)
					p.computedException = p.computedException || texts == nil
				}
				return
			case operators.LogicalNot:
				trigger, exception = exception, trigger
			case operators.LogicalAnd, operators.LogicalOr:
			case operators.Conditional:
				walk(args[0], true, true)
				args = args[1:]
			default:
				trigger, exception = true, true
			}
			if call.IsMemberFunction() {
				walk(call.Target(), trigger, exception)
			}
			for _, arg := range args {
				walk(arg, trigger, exception)
			}
		case ast.ComprehensionKind:
			loop := e.AsComprehension()
			walk(loop.IterRange(), true, true)
			lists[loop.IterVar()] = literalTexts(loop.IterRange())
			walk(loop.LoopStep(), trigger, exception)
			walk(loop.Result(), trigger, exception)
		case ast.ListKind:
			for _, item := range e.AsList().Elements() {
				walk(item, true, true)
			}
		case ast.SelectKind:
			walk(e.AsSelect().Operand(), true, true)
		}
	}
	walk(c.ast.NativeRep().Expr(), true, false)
	return p
}

// literalTexts are the texts of a literal, or of a list of them, and nil when
// any is not one.
func literalTexts(e ast.Expr) (texts []string) {
	switch e.Kind() {
	case ast.LiteralKind:
		if text, ok := e.AsLiteral().Value().(string); ok {
			return []string{text}
		}
	case ast.ListKind:
		for _, item := range e.AsList().Elements() {
			if item.Kind() != ast.LiteralKind {
				return nil
			}
			texts = append(texts, literalTexts(item)...)
		}
	}
	return texts
}

// unread reports that triggers and exceptions are both computed, so that a
// pattern does not say which it is.
func (p commandPatterns) unread() bool { return p.computedTrigger && p.computedException }

// stops reports a pattern that may stop the rule.
func (p commandPatterns) stops(pattern string) bool {
	return slices.Contains(p.exceptions, pattern) || p.computedException && !slices.Contains(p.triggers, pattern)
}

// namesCalls reports a check that uses the history only to ask whether some
// call exists that is something, not that is not something. More ways to name the
// same calls change the answer of any other one, such as a count.
func (c *Checked) namesCalls() bool {
	if !ReadsHistory(c.Expr) {
		return false
	}
	plain, reads, exists := true, 0, 0
	ast.PreOrderVisit(c.ast.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		if e.Kind() == ast.SelectKind && e.AsSelect().FieldName() == "history" {
			reads++
		}
		if e.Kind() != ast.ComprehensionKind {
			return
		}
		if from := e.AsComprehension().IterRange(); from.Kind() != ast.SelectKind || from.AsSelect().FieldName() != "history" {
			return
		}
		if start := e.AsComprehension().AccuInit(); start.Kind() == ast.LiteralKind && start.AsLiteral().Value() == false {
			exists++
		}
		ast.PreOrderVisit(e.AsComprehension().LoopStep(), ast.NewExprVisitor(func(e ast.Expr) {
			if e.Kind() == ast.CallKind {
				switch call := e.AsCall(); call.FunctionName() {
				case operators.LogicalAnd, operators.LogicalOr, operators.In, operators.NotStrictlyFalse, "matches", "contains", "startsWith", "endsWith", "path_matches":
				case operators.LogicalNot:
					// The one that ends the loop of a nested exists.
					arg := call.Args()[0]
					plain = plain && arg.Kind() == ast.IdentKind && strings.HasPrefix(arg.AsIdent(), "@")
				case operators.Equals:
					plain = plain && slices.ContainsFunc(call.Args(), func(a ast.Expr) bool {
						if a.Kind() != ast.LiteralKind {
							return false
						}
						_, text := a.AsLiteral().Value().(string)
						return text
					})
				default:
					plain = false
				}
			}
		}))
	}))
	return plain && reads == exists
}

// ReadsHistory reports whether an expression may read the session's earlier
// calls. It can report one that does not, never miss one that does, and it
// needs no compile, so a hook can ask it about every rule.
func ReadsHistory(expr string) bool { return strings.Contains(expr, "history") }

// comparesCalls reports whether the check compares whole calls, which no
// field read guards.
func (c *Checked) comparesCalls() bool {
	compares := false
	ast.PreOrderVisit(c.ast.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		if e.Kind() != ast.CallKind {
			return
		}
		switch e.AsCall().FunctionName() {
		case operators.Equals, operators.NotEquals, operators.In:
			for _, arg := range e.AsCall().Args() {
				compares = compares || strings.Contains(c.ast.NativeRep().GetType(arg.ID()).String(), callType)
			}
		}
	}))
	return compares
}

// forbiddenOverloads are standard functions an exact check may not call:
// time values and conversions are not part of a deterministic check.
var forbiddenOverloads = []string{"timestamp", "duration", "time"}

// Compile parses and type-checks an expression. It refuses an expression
// over MaxExprBytes, one that does not type-check to bool, and one that
// calls a time function.
func Compile(expr string) (*Checked, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, errors.New("the check is empty")
	}
	if len(expr) > MaxExprBytes {
		return nil, fmt.Errorf("the check is longer than %d bytes", MaxExprBytes)
	}
	key := sha256.Sum256([]byte(expr))
	if c, ok := checked.Load(key); ok {
		return c.(*Checked), nil
	}
	e, err := env()
	if err != nil {
		return nil, fmt.Errorf("check environment: %w", err)
	}
	ast, iss := e.Compile(expr)
	if iss.Err() != nil {
		return nil, fmt.Errorf("the check does not type-check: %w", iss.Err())
	}
	if !ast.OutputType().IsExactType(cel.BoolType) {
		return nil, fmt.Errorf("the check must be true or false, not %s", ast.OutputType())
	}
	for _, ref := range ast.NativeRep().ReferenceMap() {
		for _, id := range ref.OverloadIDs {
			for _, f := range forbiddenOverloads {
				if strings.Contains(strings.ToLower(id), f) {
					return nil, fmt.Errorf("the check may not use %s", id)
				}
			}
		}
	}
	c := &Checked{Expr: expr, ast: ast}
	actual, _ := checked.LoadOrStore(key, c)
	return actual.(*Checked), nil
}

// ObservedPathGlobs identifies exact checks made entirely from path or
// line matchers with literal globs, including their boolean combinations.
func (c *Checked) ObservedPathGlobs() []string {
	var globs []string
	var visit func(ast.Expr) bool
	visit = func(e ast.Expr) bool {
		if e.Kind() != ast.CallKind {
			return false
		}
		call := e.AsCall()
		args := call.Args()
		switch call.FunctionName() {
		case "_||_", "_&&_":
			return len(args) == 2 && visit(args[0]) && visit(args[1])
		case "changed", "added_matches", "removed_matches":
			if len(args) == 0 || args[0].Kind() != ast.LiteralKind {
				return false
			}
			glob, ok := args[0].AsLiteral().Value().(string)
			if ok {
				globs = append(globs, glob)
			}
			return ok
		}
		return false
	}
	if !visit(c.ast.NativeRep().Expr()) {
		return nil
	}
	return globs
}
