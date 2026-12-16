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
	"strings"
	"sync"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/ast"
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
		theEnv, envErr = cel.NewEnv(opts...)
	})
	return theEnv, envErr
}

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
