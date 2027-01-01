//go:build unix

package systemscan

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

func TestDiscoverAllowlistAndAttribution(t *testing.T) {
	root := testRoot(t)
	skillRoot := filepath.Join(root, "skills")
	skill := filepath.Join(skillRoot, "private-skill", "SKILL.md")
	putFile(t, skill, "PRIVATE-SOURCE")
	for _, name := range []string{"credentials.json", "rollout.jsonl", "transcript.jsonl", "muse/journal.jsonl",
		"cache/data", "spool/event.json", "logs/agent.log", "history.sqlite", "history.sqlite-wal",
		"history.sqlite-shm", "bin/provider", "other.md", "skills/private-skill/docs/unknown.md"} {
		putFile(t, filepath.Join(root, name), "PRIVATE-EXCLUDED")
	}
	var opened []string
	r := newSafeReader(context.Background(), DefaultLimits())
	r.open = func(path string, dir, link bool) (*os.File, error) {
		opened = append(opened, path)
		return openCandidate(path, dir, link)
	}
	src := Sources{
		InventoryDir: filepath.Join(root, "safety"),
		Executable:   func(p provider.Name) bool { return p != provider.Muse },
		Descriptors: func(name provider.Name, _ []string) ([]ArtifactDescriptor, []string, error) {
			if name == provider.Muse {
				return nil, nil, nil
			}
			return []ArtifactDescriptor{{Path: skillRoot, Scope: "user", Label: "skills", SkillRoot: true}}, nil, nil
		},
	}
	d, err := discover(r, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.artifacts) != 1 || len(d.artifacts[0].locations) != 2 || r.bytes != int64(len("PRIVATE-SOURCE")) {
		t.Fatalf("%d artifacts, %d bytes", len(d.artifacts), r.bytes)
	}
	for _, path := range opened {
		switch path {
		case skillRoot, skill, filepath.Join(root, "safety", "inventory.json"):
		default:
			t.Errorf("unexpected open %s", path)
		}
	}
	raw, _ := json.Marshal(d.result)
	if strings.Contains(string(raw), "private-skill") || strings.Contains(string(raw), "PRIVATE-") || strings.Contains(string(raw), root) {
		t.Fatal("private content escaped")
	}
}

func TestDiscoverEvidenceAndBudgets(t *testing.T) {
	root := testRoot(t)
	config := filepath.Join(root, "settings.json")
	putFile(t, config, "{}")
	limits := DefaultLimits()
	limits.Artifacts, limits.SkipDetails = 1, 1
	src := Sources{Descriptors: func(p provider.Name, _ []string) ([]ArtifactDescriptor, []string, error) {
		if p != provider.ClaudeCode {
			return nil, nil, nil
		}
		return []ArtifactDescriptor{{Path: config, Scope: "managed", Label: "managed-settings.json", Evidence: true,
			OwnsHook: func(s string) bool { return s == "private command" },
			Parse: func([]byte) ([]Projection, error) {
				return []Projection{
					{Kind: HookCommand, Text: "private command"}, {Kind: HookCommand, Text: "other"},
					{Gap: "remote_mcp_identity"},
				}, nil
			},
		}}, []string{"managed_remote_policy"}, nil
	}}
	d, err := discover(newSafeReader(context.Background(), limits), src)
	if err != nil {
		t.Fatal(err)
	}
	p := d.result.Providers[0]
	if p.Installed || !p.Governed || p.EvidenceUnknown || p.Discovered != 2 || p.Skipped != 2 {
		t.Fatalf("provider: %+v", p)
	}
	if len(d.artifacts) != 1 || d.result.Summary.SkipsOmitted != 1 || len(d.result.NotCovered) != 1 || d.result.Skips[0].Reason != ArtifactBudget {
		t.Fatalf("discovery limits: %+v", d.result)
	}
	d.result.setOutcome()
	if d.result.Outcome != "partial" {
		t.Fatalf("outcome %s", d.result.Outcome)
	}
}

func TestDiscoverManagedConfigurationWithoutOpenBoxMarker(t *testing.T) {
	root := testRoot(t)
	config := filepath.Join(root, "managed-settings.json")
	putFile(t, config, "{}")
	project := filepath.Join(root, "project")
	instruction := filepath.Join(project, "CLAUDE.md")
	putFile(t, instruction, "Keep the code readable.")
	inventoryDir := filepath.Join(root, "safety")
	putFile(t, filepath.Join(inventoryDir, "inventory.json"), fmt.Sprintf(`{"v":1,"skills":{"observed":{"project_root":%q}}}`, project))
	src := Sources{InventoryDir: inventoryDir, Descriptors: func(p provider.Name, roots []string) ([]ArtifactDescriptor, []string, error) {
		if p != provider.ClaudeCode {
			return nil, nil, nil
		}
		return []ArtifactDescriptor{
			{Path: config, Scope: "managed", Label: "managed-settings.json", Evidence: true, OwnsHook: func(string) bool { return false },
				Parse: func([]byte) ([]Projection, error) {
					return []Projection{{Kind: HookCommand, Text: "check-format"}}, nil
				}},
			{Path: filepath.Join(roots[0], "CLAUDE.md"), Scope: "project", Label: "CLAUDE.md", Kind: Instruction},
		}, []string{"managed_remote_policy"}, nil
	}}
	d, err := discover(newSafeReader(context.Background(), DefaultLimits()), src)
	if err != nil {
		t.Fatal(err)
	}
	p := d.result.Providers[0]
	if !p.Installed || p.Governed || len(d.artifacts) != 2 || d.result.Summary.Skipped != 0 ||
		!slices.Equal(d.result.NotCovered, []Uncovered{{provider.ClaudeCode, "managed_remote_policy"}}) {
		t.Fatalf("provider %+v with %d artifacts", p, len(d.artifacts))
	}
}
