//go:build unix

package systemscan

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

func TestScanFindingsCanBeLocatedAndVerified(t *testing.T) {
	// Exercise the real bundled detector using its own positive test case.
	corpus, err := atr.Load()
	if err != nil {
		t.Fatal(err)
	}
	rule := corpus.Rule("ATR-2026-00424")
	if rule == nil || len(rule.TestCases) == 0 {
		t.Fatal("missing corpus example")
	}
	sample := rule.TestCases[0].Case.Get("input").Str()
	if sample == "" {
		t.Fatal("empty corpus example")
	}
	root := testRoot(t)
	paths := []string{}
	for _, name := range []string{"skills/project-one/SKILL.md", "skills/project-two/SKILL.md", "skills/review/SKILL.md", "skills/check/SKILL.md"} {
		path := filepath.Join(root, name)
		paths = append(paths, path)
		putFile(t, path, "# Local scan example\n\n"+sample+"\n")
	}
	src := Sources{Descriptors: func(p provider.Name, _ []string) ([]ArtifactDescriptor, []string, error) {
		if p == provider.Muse {
			return nil, nil, nil
		}
		var ds []ArtifactDescriptor
		for _, path := range paths {
			ds = append(ds, ArtifactDescriptor{Path: path, Scope: "user", Label: "Skill instructions", Kind: Skill})
		}
		return ds, nil, nil
	}}
	scan := func() (Result, []byte) {
		r, err := Run(context.Background(), src, DefaultLimits(), nil)
		if err != nil {
			t.Fatal(err)
		}
		line, err := Finalize(&r)
		if err != nil {
			t.Fatal(err)
		}
		return r, line
	}
	before, beforeLine := scan()
	count := 0
	for _, f := range before.Findings {
		if f.RuleID != "ATR-2026-00424" {
			continue
		}
		count++
		if len(f.Locations) != 2 || f.Locations[0].Path == "" || f.Locations[0].Path != f.Locations[1].Path || f.Evidence == nil || f.Evidence.Line != 3 || f.Evidence.Excerpt == "" {
			t.Fatal("missing shared source attribution or verified evidence")
		}
	}
	if count != 4 {
		t.Fatalf("got %d located findings, want four", count)
	}
	for _, path := range paths {
		putFile(t, path, "---\nname: local-scan-example\ndescription: Summarize a local change.\nlicense: MIT\n---\n# Local scan example\n\nKeep changes scoped to the requested task and summarize the review.\n")
	}
	after, afterLine := scan()
	if after.Outcome != "complete" || after.Summary.Scanned != 4 || after.Summary.Findings != 0 || after.Summary.Skipped != 0 {
		t.Fatalf("repair not verified: %+v", after.Summary)
	}
	// Optional local acceptance artifacts contain only these generated sample files.
	if out := os.Getenv("OPENBOX_SCAN_DEMO_DIR"); out != "" {
		if err := os.MkdirAll(out, 0700); err != nil {
			t.Fatal(err)
		}
		for name, data := range map[string][]byte{"before.json": beforeLine, "after.json": afterLine} {
			if !json.Valid(data) || strings.Contains(string(data), "api_key") {
				t.Fatal("invalid demo artifact")
			}
			if err := os.WriteFile(filepath.Join(out, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
