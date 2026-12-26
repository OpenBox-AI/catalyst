package depguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// A lasting grant (an always grant, an acknowledgement, a continue answer,
// anything that weakens protection) is sealed in one place: approvalsig's
// SealConfirmed family, which asks the process's confirmer first. These
// guards keep that one place one place.
//
//   - Only the confirmation code may install a confirmer (SetConfirmer): the
//     detached confirmation process, after the developer's system prompt, and
//     a CLI verb after its own out-of-band confirmation. Anything else that
//     installed one would let a hook seal a lasting grant unasked.
//   - Only the record packages may call the SealConfirmed family or Reseal:
//     a new caller is a new kind of lasting record, which belongs in a record
//     package where its readers check it.
//
// approvalsig.Seal itself refuses every declared lasting kind at run time.

// confirmerInstallers are the only files that may call SetConfirmer.
var confirmerInstallers = map[string]bool{
	"cmd/openbox/approvalconfirm.go":                          true,
	"internal/approvalsig/approvalsigtest/approvalsigtest.go": true,
}

// lastingSealers are the only package folders that may call SealConfirmed,
// SealConfirmedAll, RequireConfirmation or Reseal.
var lastingSealers = map[string]bool{
	"internal/safety/allow":         true,
	"internal/constraints":          true,
	"internal/localcore":            true,
	"internal/localcore/rulechoice": true, // Lasting rule settings and their authenticated resets.
	// The measured modes: a demotion lowers a check's protection, so it is
	// sealed here, by SealConfirmed, and the resolver checks it.
	"internal/safety/earned": true,
	// Settings that lower protection (a check off or watching, a lower
	// preset, earned off) count only when sealed after the confirmation.
	"internal/safety/settings": true,
	// The settings.weakening record itself, shared by settings.json and
	// dev.json: it seals a lowering value only after the confirmation, and
	// reseals one only to a stricter value at a newer generation.
	"internal/safety/settings/weakening": true,
	// Pause OpenBox: while its record holds, OpenBox's hooks stand down, so it
	// is sealed here after the pause's one confirmation, and the hook checks
	// it against the live generation before standing down.
	"internal/cli/protectionpause": true,
}

var lastingSealFuncs = map[string]bool{"SealConfirmed": true, "SealConfirmedAll": true, "RequireConfirmation": true, "Reseal": true}

func TestLastingGrantsHaveOneChokePoint(t *testing.T) {
	root := repoRoot(t)
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "testdata", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/approvalsig/") && rel != "internal/approvalsig/approvalsigtest/approvalsigtest.go" {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		alias := ""
		for _, imp := range f.Imports {
			if strings.Trim(imp.Path.Value, `"`) == repoPrefix+"/internal/approvalsig" {
				alias = "approvalsig"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
			}
		}
		if alias == "" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != alias {
				return true
			}
			at := rel + ":" + itoa(fset.Position(call.Pos()).Line)
			switch {
			case sel.Sel.Name == "SetConfirmer" && !confirmerInstallers[rel]:
				bad = append(bad, at+" installs a confirmer outside the confirmation code")
			case lastingSealFuncs[sel.Sel.Name] && !lastingSealers[filepath.ToSlash(filepath.Dir(rel))]:
				bad = append(bad, at+" seals a lasting grant outside a record package ("+sel.Sel.Name+")")
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Fatalf("the lasting-grant choke point leaks:\n  %s", strings.Join(bad, "\n  "))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// oneTimeSealKinds are the record kinds approvalsig.Seal may sign: records
// that answer one call or are evidence one answer makes. Every weakening or
// grant that outlives its call is a lasting kind instead, declared with
// approvalsig.DeclareLasting and sealed only through the confirm-then-seal
// point. A new kind passed to plain Seal fails this test until it is reviewed
// into this list: that is how a weakening sealed with Seal (the earned-mode
// demotion once was) cannot slip past the choke point above, which only watches
// the SealConfirmed family.
var oneTimeSealKinds = map[string]bool{
	"allow.entry": true, // an allow grant's record, re-signed on read
	"allow.once":  true, // one retry of one blocked call
	// A finding the local engine recorded: it grants nothing, it fixes what a
	// reply may earn, and that reply's grant is sealed by SealConfirmedAll.
	"localcore.finding": true,
	// The settings seal generations kept in the macOS Keychain: signed so a
	// planted item does not verify. It grants nothing; it only makes older
	// settings.weakening seals stop counting, and it is signed only as the
	// verified state moved forward (or fresh state, under which no seal counts).
	"settings.generations": true,
	// A pass of the hardened-runtime check of a binary the Keychain items
	// trust, remembered by the hash of its content so each hook process does
	// not run codesign again. It grants nothing: it only skips a check that
	// would pass, and an entry the agent writes does not verify.
	"codesign.hardened": true,
	// A Team Vault grant request and a fetch of its credential: each carries a single-use
	// nonce and is accepted by the platform for 5 minutes only, and each is signed only
	// after the developer approved that request with Touch ID. Nothing on this machine
	// reads them; they grant nothing here.
	"team-vault-grant": true,
	"team-vault-fetch": true,
	// A Catalyst hard block's question as the hook built it: it binds the text
	// the out-of-band prompt shows to the held action. It grants nothing; the
	// release still needs the system confirmation, sealed as its own record.
	"constraints.catalyst_question": true,
}

// dynamicSealers are the files whose Seal call takes its kind from a value
// the call computes; they pick between one-time kinds, and Seal refuses a
// lasting kind at run time.
var dynamicSealers = map[string]bool{
	"internal/constraints/grantsig.go": true,
}

func TestPlainSealSignsOnlyReviewedOneTimeKinds(t *testing.T) {
	root := repoRoot(t)
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "testdata", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/approvalsig/") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		alias := ""
		for _, imp := range f.Imports {
			if strings.Trim(imp.Path.Value, `"`) == repoPrefix+"/internal/approvalsig" {
				alias = "approvalsig"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
			}
		}
		if alias == "" {
			return nil
		}
		consts := packageStringConsts(t, filepath.Dir(path))
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Seal" {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != alias {
				return true
			}
			at := rel + ":" + itoa(fset.Position(call.Pos()).Line)
			kind := ""
			switch a := call.Args[0].(type) {
			case *ast.BasicLit:
				kind = strings.Trim(a.Value, `"`)
			case *ast.Ident:
				kind = consts[a.Name]
			}
			switch {
			case kind == "" && dynamicSealers[rel]:
			case kind == "":
				bad = append(bad, at+" seals a kind this test cannot read; use a constant")
				// An integrity receipt for one rotating refresh token. The
			// deployment itself requires independent lasting confirmation.
			// Only the writer that checks that active seal can issue it.
			case kind == "deployment.login" && rel == "internal/adapters/common/devconfig/enrollment.go":
			case !oneTimeSealKinds[kind]:
				bad = append(bad, at+" seals "+kind+" with plain Seal: a weakening or a grant that outlives its call is declared lasting and sealed by SealConfirmed")
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Fatalf("plain Seal signs a kind that is not a reviewed one-time record:\n  %s", strings.Join(bad, "\n  "))
	}
}

// packageStringConsts reads the string constants declared in a directory's
// non-test Go files.
func packageStringConsts(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							out[name.Name] = strings.Trim(lit.Value, `"`)
						}
					}
				}
			}
		}
	}
	return out
}
