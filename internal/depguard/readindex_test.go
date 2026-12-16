package depguard

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The local store (internal/readindex) is read by the read verbs and written
// by the ingester. Hooks, enforcement, dedupe and delivery append and read
// files alone, so none of the packages on those paths may import it. Hook code inside cmd/openbox is not covered here;
// its callers pass a nil index explicitly.
func TestReadIndexStaysOffTheHookPath(t *testing.T) {
	root := repoRoot(t)
	forbidden := repoPrefix + "/internal/" + "readindex"
	subtrees := []string{
		"adapters", "safety", "decision", "gateway", "transport", "telemetry",
		"constraints", "sessionstate", "localcore", "trace", "lmstrace",
	}
	var hits []string
	for _, sub := range subtrees {
		dir := filepath.Join(root, "internal", sub)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if under(p, forbidden) {
					rel, _ := filepath.Rel(root, path)
					hits = append(hits, rel+":"+strconv.Itoa(fset.Position(imp.Pos()).Line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if len(hits) > 0 {
		t.Fatalf("packages on the hook path import the read index:\n  %s", strings.Join(hits, "\n  "))
	}
}
