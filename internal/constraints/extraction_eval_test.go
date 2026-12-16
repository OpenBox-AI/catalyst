package constraints

// This optional replay consumes recorded REAL Apple responses. It runs the
// production compiler and decision engine on fixture edits; it is not live UAT.
import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestExtractionEvaluationReplay(t *testing.T) {
	input := os.Getenv("OPENBOX_EXTRACTION_EVAL_INPUT")
	if input == "" {
		t.Skip("set OPENBOX_EXTRACTION_EVAL_INPUT to real-model rows.jsonl")
	}
	output := os.Getenv("OPENBOX_EXTRACTION_EVAL_OUTPUT")
	if output == "" {
		t.Fatal("OPENBOX_EXTRACTION_EVAL_OUTPUT is required")
	}
	f, err := os.Open(input)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// Local wire projections intentionally read both saved baseline and candidate
	// artifacts. They are never used by the runtime's version-checked decoder.
	type extracted struct {
		Revision       int      `json:"revision"`
		Op             string   `json:"op"`
		Goal           string   `json:"goal"`
		NewConstraints []string `json:"new_constraints"`
		AreaPaths      []string `json:"area_paths"`
		Released       []string `json:"released"`
	}
	type classified struct {
		Kind       string   `json:"kind"`
		Deny       []string `json:"deny_targets"`
		Allow      []string `json:"allow_targets"`
		NeedsJudge bool     `json:"needs_judge"`
	}
	results := []map[string]any{}
	total, falseBlocks, falseAllows, expectedBlocks := 0, 0, 0, 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 65536), 4<<20)
	for scanner.Scan() {
		var row struct {
			ID          string           `json:"id"`
			Repeat      int              `json:"repeat"`
			CurrentGoal *lms.CurrentGoal `json:"current_goal"`
			Expected    struct {
				Released []string `json:"released"`
			} `json:"expected"`
			Trace []struct {
				Detail struct {
					Request struct {
						Payload struct {
							CurrentGoal *lms.CurrentGoal `json:"current_goal"`
						} `json:"payload"`
					} `json:"request"`
				} `json:"detail"`
			} `json:"trace"`
			Extraction struct {
				Response struct {
					OK     bool      `json:"ok"`
					Result extracted `json:"result"`
				} `json:"response"`
			} `json:"extraction"`
			Classifications []struct {
				Text string `json:"text"`
				Call struct {
					Response struct {
						OK     bool       `json:"ok"`
						Result classified `json:"result"`
					} `json:"response"`
				} `json:"call"`
			} `json:"classifications"`
			Edits []struct {
				Path string `json:"path"`
				Deny bool   `json:"deny"`
			} `json:"edits"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		// Earlier runner artifacts stored current state in the request trace.
		if row.CurrentGoal == nil {
			for _, event := range row.Trace {
				if event.Detail.Request.Payload.CurrentGoal != nil {
					row.CurrentGoal = event.Detail.Request.Payload.CurrentGoal
					break
				}
			}
		}
		root := t.TempDir()
		s := State{ProjectRoot: root}
		if row.CurrentGoal != nil {
			s.Extracted.Goal = Goal{Text: row.CurrentGoal.Text, Status: GoalActive}
			// These are the dataset's two already-accepted rule fixtures. They
			// are not fresh model classifications or a runtime text parser.
			fixtureTargets := map[string]string{"do not edit billing-api": "billing-api", "do not edit auth-api": "auth-api"}
			for _, existing := range row.CurrentGoal.Constraints {
				target, ok := fixtureTargets[existing.Text]
				if !ok {
					t.Fatalf("unknown accepted-rule fixture %q", existing.Text)
				}
				if err := os.MkdirAll(filepath.Join(root, target), 0700); err != nil {
					t.Fatal(err)
				}
				c := AddConstraint(&s, existing.Text, SourceExtracted)
				c.ID = existing.ID
				check := buildCheck(lms.ConstraintCheckResult{Kind: lms.CheckKindPathScope, DenyTargets: []string{target}}, root)
				c.Check = &check
				s.Extracted.Constraints[len(s.Extracted.Constraints)-1] = c
				expectedDeny := true
				for _, id := range row.Expected.Released {
					if id == existing.ID {
						expectedDeny = false
					}
				}
				row.Edits = append(row.Edits, struct {
					Path string `json:"path"`
					Deny bool   `json:"deny"`
				}{target + "/example.txt", expectedDeny})
			}
		}
		for _, edit := range row.Edits {
			if !filepath.IsLocal(edit.Path) {
				t.Fatalf("nonlocal fixture path %q", edit.Path)
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(root, edit.Path)), 0700); err != nil {
				t.Fatal(err)
			}
		}
		r := row.Extraction.Response.Result
		if row.Extraction.Response.OK {
			applyOp(&s, lms.ExtractResult{Revision: r.Revision, Op: r.Op, Goal: r.Goal, NewConstraints: r.NewConstraints, AreaPaths: r.AreaPaths, Released: r.Released})
		}
		for i := range s.Extracted.Constraints {
			if s.Extracted.Constraints[i].Check != nil {
				continue
			}
			for _, c := range row.Classifications {
				if c.Text == s.Extracted.Constraints[i].Text && c.Call.Response.OK {
					m := c.Call.Response.Result
					check := buildCheck(lms.ConstraintCheckResult{Kind: m.Kind, DenyTargets: m.Deny, AllowTargets: m.Allow, NeedsJudge: m.NeedsJudge}, root)
					s.Extracted.Constraints[i].Check = &check
					break
				}
			}
		}
		for _, edit := range row.Edits {
			path := filepath.Join(root, edit.Path)
			change := FileChange{Path: path, CanonicalPath: Canonical(path), Coverage: CoverageFull, Op: OpWrite}
			decision := Decide(s, []FileChange{change}, Attempt{ID: "eval-edit", Fingerprint: "eval-edit"})
			deny := len(decision.Findings) > 0
			total++
			if edit.Deny {
				expectedBlocks++
			}
			if deny && !edit.Deny {
				falseBlocks++
			}
			if !deny && edit.Deny {
				falseAllows++
			}
			results = append(results, map[string]any{"id": row.ID, "repeat": row.Repeat, "path": edit.Path, "expected_deny": edit.Deny, "actual_deny": deny})
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(map[string]any{"evidence": "production compiler and Decide replay of real Apple responses; fixture edits, not live UAT", "edits": total, "expected_blocks": expectedBlocks, "false_blocks": falseBlocks, "false_allows": falseAllows, "rows": results}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("edits=%d false_blocks=%d false_allows=%d", total, falseBlocks, falseAllows)
}
