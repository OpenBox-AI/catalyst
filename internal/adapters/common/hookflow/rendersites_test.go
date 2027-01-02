package hookflow

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Every place this package turns a decision into the bytes a tool reads is
// listed here, so a new one is a decision rather than an accident: does the
// developer get a notice on it (through WithNotice, withDefaultNotice, or the
// contract it was handed), or is it a surface notices stay off (prompts)?
// The list is built from the syntax tree, so reformatting or a new wrapper
// method is still caught.
var knownRenderSites = []string{
	// The notice wrappers themselves and the other contract wrappers.
	"alsobreaks.go:alsoBreaksContract.Render:Render",
	"alsobreaks.go:alsoBreaksContract.RenderAsk:RenderAsk",
	"contextcontract.go:contextContract.Render:Render",
	"contextcontract.go:contextContract.RenderAsk:RenderAsk",
	"notice.go:noticeContract.Render:Render",
	"notice.go:noticeContract.RenderAsk:RenderAsk",
	// The ask path: a native prompt (no notice: the prompt shows the
	// question), or a deny carrying the question (askFallback's notice).
	"ask.go:RenderAsk:RenderAsk",
	"ask.go:askFallback:Render",
	"ask.go:ApplyAsk:RenderAsk",
	// Tool-call refusals: each names its cause for the developer.
	"enforce.go:ApplyDecision:Render",
	"identity.go:DenyUnidentified:Render",
	// A hook that cannot evaluate a gated call renders the contract it is
	// handed: RefuseFault adds the notice; Muse's own refusals add none.
	"hookfault.go:Refuse:Render",
	// The Multiplayer room puts a contested file to the developer as the
	// provider's own prompt (no notice: the prompt shows the question);
	// otherwise it refuses through ResourceHold, in the contract it is handed.
	"multiplayer_room.go:ApplyRoomStop:RenderAsk",
	// The resource lane's hold refuses a call it gave no lease, with the
	// lane's reason, in the contract it is handed (the adapter's tool contract).
	"resourcehold.go:ResourceHold:Render",
	"localgate.go:localDenyWritten:Render",
	"safetygate.go:writeSafetyLine:Render",
	// Personal Warn uses the tool contract for a required decision and its response.
	"personal-warn.go:writePersonalWarnDeny:Render",
	"gatelocal.go:EnforceGate.applyPersonalApproval:ApplyDecision",
	// Final Personal dispatch can reject a stale autonomous authorization.
	// ApplyDecision supplies the developer notice for that refusal.
	"gatelocal.go:EnforceGate.runLocal:ApplyDecision",
	"percall.go:PerCallGate:ApplyAsk",
	// Decisions through ApplyDecision, which adds the verdict's notice:
	// core's answer, and a halted session's replay.
	"catalystreview.go:EnforceGate.apply:ApplyDecision",
	// A dry render checks whether a redaction would grant native permission;
	// no bytes from this probe are delivered.
	"gate.go:EnforceGate.validateProceed:Render",
	"gate.go:SessionHaltReplay:ApplyDecision",
	"sessionhalt.go:ReplaySessionHalt:ApplyDecision",
	// Answers to the developer's own prompt (a reply to a question, an
	// acknowledgement): out of scope, and no prompt contract opts in.
	"localgate.go:writeAckResponse:Render",
	"orgprompt.go:OrgAck:Render",
	"replies.go:consumeReply:Render",
}

func TestEveryRenderSiteIsKnown(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var got []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		// A call qualified by an imported package (constraints.Render) is
		// a function of that package, not a contract's answer.
		pkgs := map[string]bool{}
		for _, imp := range file.Imports {
			name := filepath.Base(strings.Trim(imp.Path.Value, `"`))
			if imp.Name != nil {
				name = imp.Name.Name
			}
			pkgs[name] = true
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				name = recvName(fn.Recv.List[0].Type) + "." + name
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var callee string
				switch fun := call.Fun.(type) {
				case *ast.SelectorExpr:
					if x, ok := fun.X.(*ast.Ident); ok && pkgs[x.Name] {
						return true
					}
					callee = fun.Sel.Name
				case *ast.Ident:
					callee = fun.Name
				}
				switch callee {
				case "Render", "RenderAsk", "ApplyDecision", "ApplyAsk":
					site := f + ":" + name + ":" + callee
					if !slices.Contains(got, site) {
						got = append(got, site)
					}
				}
				return true
			})
		}
	}
	slices.Sort(got)
	want := slices.Clone(knownRenderSites)
	slices.Sort(want)
	for _, s := range got {
		if !slices.Contains(want, s) {
			t.Errorf("new render site %s: decide whether it carries a developer notice, then list it", s)
		}
	}
	for _, s := range want {
		if !slices.Contains(got, s) {
			t.Errorf("listed render site %s no longer exists: drop it from the list", s)
		}
	}
}

func recvName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return recvName(t.X)
	}
	return "?"
}
