package depguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The approval key signs only messages approvalsig builds: a record sealed
// under its kind, or a peer proof bound to a role, a challenge, an id and a
// payload hash. A raw Signer.Sign over caller-chosen bytes would sign anything,
// a peer proof included, so it stays inside approvalsig's own builders; and
// SignWith, which signs with a key held in memory, stays in the Windows
// approval service, which checks each request's kind before it signs.
//
// The guard is syntactic, over whole files: a call named Sign with one
// argument (Signer.Sign's shape; PeerSigner.Sign takes three, ed25519.Sign
// two), a method value named Sign, or SignWith, in any non-test Go file. Every allowed site must still exist, so
// a rename cannot leave the list guarding nothing.
var rawSigningSites = map[string]bool{
	"internal/approvalsig/approvalsig.go:seal":                   true, // one-time records
	"internal/approvalsig/confirm.go:signLasting":                true, // lasting records, after confirmation
	"internal/approvalsig/peer.go:Sign":                          true, // PeerSigner.Sign and processSigner.Sign: role-bound proofs
	"cmd/openbox/approvalpipe.go:answerApprovalRequest:SignWith": true,
	// Reviewed look-alikes: approvalsig.Event.Sign is a bool, and the team
	// vault's Source.Sign is cmd/openbox's teamVaultSign, which builds the
	// message with approvalsig.Message and signs only the team-vault kinds.
	"cmd/openbox/approvalkey.go:traceApprovalEvent:value": true,
	"internal/teamvault/source.go:Request:value":          true,
	"internal/teamvault/source.go:Fetch:value":            true,
}

func TestRawSigningStaysInItsBuilders(t *testing.T) {
	root := repoRoot(t)
	found := map[string]bool{}
	var bad []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "target" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		// The whole file, package-level function literals included; a call's
		// site is its enclosing function, or the package-level declaration.
		calls := map[*ast.SelectorExpr]*ast.CallExpr{}
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if s, ok := c.Fun.(*ast.SelectorExpr); ok {
					calls[s] = c
				}
			}
			return true
		})
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			s, ok := n.(*ast.SelectorExpr)
			if !ok || (s.Sel.Name != "Sign" && s.Sel.Name != "SignWith") {
				return true
			}
			owner := "package-level"
			for _, a := range stack {
				if fn, ok := a.(*ast.FuncDecl); ok {
					owner = fn.Name.Name
				}
			}
			c := calls[s]
			var site string
			switch {
			case s.Sel.Name == "SignWith" && rel != "internal/approvalsig/approvalsig.go":
				site = rel + ":" + owner + ":SignWith"
			case s.Sel.Name == "Sign" && c != nil && len(c.Args) == 1:
				site = rel + ":" + owner
			case s.Sel.Name == "Sign" && c == nil:
				// A method value (f := s.Sign) can be called with any bytes later.
				site = rel + ":" + owner + ":value"
			default:
				return true
			}
			if rawSigningSites[site] {
				found[site] = true
			} else {
				bad = append(bad, site+" (line "+itoa(fset.Position(s.Pos()).Line)+")")
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("raw signing with the approval key outside approvalsig's builders: %s. Build the message in approvalsig (a sealed kind or a role-bound peer proof) instead.", b)
	}
	for site := range rawSigningSites {
		if !found[site] {
			t.Errorf("allowed raw signing site %s no longer exists: remove it from the list", site)
		}
	}
}
