package systemscan

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

func noDescriptors(provider.Name, []string) ([]ArtifactDescriptor, []string, error) {
	return nil, nil, nil
}

type evaluatorProbe struct {
	checkpoint, name string
	block            atr.Block
	def              atr.ToolDefinition
}

func (p *evaluatorProbe) ScanCheckpoint(_ context.Context, checkpoint, name string, blocks []atr.Block, _ []string) []atr.Match {
	p.checkpoint, p.name, p.block = checkpoint, name, blocks[0]
	return []atr.Match{{RuleID: "safe", Text: "PRIVATE_MATCH"}}
}

func (p *evaluatorProbe) ScanToolDefinition(_ context.Context, def atr.ToolDefinition) []atr.Match {
	p.def = def
	return []atr.Match{{RuleID: "safe", Text: "PRIVATE_MATCH"}}
}

func TestEvaluationContractManifest(t *testing.T) {
	for _, tc := range []struct {
		kind      ArtifactKind
		cp, field string
	}{
		{Skill, atr.CheckpointInventory, "content"}, {Instruction, atr.CheckpointAIRequest, "user_input"},
		{HookCommand, atr.CheckpointToolCall, "tool_args"}, {MCPLaunchCommand, atr.CheckpointToolCall, "tool_args"},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			p := &evaluatorProbe{}
			m, tr, reason := evaluateArtifact(context.Background(), p, artifact{kind: tc.kind, content: "sentinel"}, DefaultLimits())
			if reason != "" || tr || len(m) != 1 || p.checkpoint != tc.cp || p.block.Field != tc.field || p.block.Text != "sentinel" || p.def.Name != "" {
				t.Fatalf("%+v %v %t %s", p, m, tr, reason)
			}
		})
	}
	t.Run("tool-schema-only", func(t *testing.T) {
		p := &evaluatorProbe{}
		const raw = `{"name":"private","description":"","input_schema":{"description":"schema-only-sentinel"}}`
		m, _, reason := evaluateArtifact(context.Background(), p, artifact{kind: MCPToolDefinition, content: raw}, DefaultLimits())
		if reason != "" || len(m) != 1 || p.checkpoint != "" || !strings.Contains(p.def.InputSchema, "schema-only-sentinel") {
			t.Fatalf("%+v %v %s", p, m, reason)
		}
	})
	t.Run("tool-definition-size", func(t *testing.T) {
		p := &evaluatorProbe{}
		_, _, reason := evaluateArtifact(context.Background(), p, artifact{kind: MCPToolDefinition, content: strings.Repeat("a", 100001)}, DefaultLimits())
		if reason != DefinitionUnavailable || p.def.Name != "" {
			t.Fatalf("%+v %s", p, reason)
		}
	})
	t.Run("tool-definition-name-size", func(t *testing.T) {
		p := &evaluatorProbe{}
		raw := `{"name":"` + strings.Repeat("a", 256) + `end-marker","description":"example"}`
		_, _, reason := evaluateArtifact(context.Background(), p, artifact{kind: MCPToolDefinition, content: raw}, DefaultLimits())
		if reason != DefinitionUnavailable || p.def.Name != "" {
			t.Fatalf("over-limit definition reached evaluator: %+v %s", p, reason)
		}
	})
	t.Run("single-build", func(t *testing.T) {
		src := Sources{Descriptors: noDescriptors}
		if _, err := generalEngine(); err != nil {
			t.Fatal(err)
		}
		before := atr.Builds()
		r, err := Run(context.Background(), src, DefaultLimits(), nil)
		if err != nil || atr.Builds() != before || r.Corpus.RuleCount <= 0 || r.Scope.Coverage != "none" {
			t.Fatalf("%+v %v", r, err)
		}
	})
	t.Run("deadline-after-coverage-gap", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		src := Sources{
			Executable: func(p provider.Name) bool { return p == provider.Codex },
			Descriptors: func(provider.Name, []string) ([]ArtifactDescriptor, []string, error) {
				return nil, []string{"codex_additional_instructions"}, nil
			},
		}
		r, err := Run(ctx, src, DefaultLimits(), func(stage string) {
			if stage == "evaluate" {
				cancel()
			}
		})
		if err != nil || r.Outcome != "partial" || !slices.ContainsFunc(r.Skips, func(s Skip) bool { return s.Reason == TimeBudget }) {
			t.Fatalf("deadline hidden by existing skip: %v %v", r.Skips, err)
		}
	})
	t.Run("engine-routing", func(t *testing.T) {
		const marker = "scan-fixture-marker"
		rule := func(id, source, field, target string) *atr.Rule {
			return &atr.Rule{ID: id, Title: id, SourceType: source, SourceTypeSet: true, Status: "experimental", Maturity: "test",
				ScanTarget: target, ConditionMode: "any", Conditions: []atr.Condition{{Field: field, Operator: "regex", Value: marker, HasValue: true}}}
		}
		e := atr.New(&atr.Corpus{Rules: []*atr.Rule{
			rule("instruction", "llm_io", "user_input", ""),
			rule("tool-call", "tool_call", "tool_args", ""),
			rule("skill", "tool_call", "tool_args", "skill"),
			rule("tool-schema", "mcp_exchange", "tool_args", ""),
		}}, atr.Options{})
		for _, tc := range []struct {
			kind              ArtifactKind
			text, want, wrong string
		}{
			{Instruction, marker, "instruction", "tool-call"}, {HookCommand, marker, "tool-call", "instruction"},
			{MCPLaunchCommand, marker, "tool-call", "instruction"}, {Skill, marker, "skill", "instruction"},
			{MCPToolDefinition, `{"name":"fixture","input_schema":{"description":"scan-fixture-marker"}}`, "tool-schema", "tool-call"},
		} {
			m, _, reason := evaluateArtifact(context.Background(), e, artifact{kind: tc.kind, content: tc.text}, DefaultLimits())
			hit := func(id string) bool {
				return slices.ContainsFunc(m, func(match atr.Match) bool { return !match.Unavailable && match.RuleID == id })
			}
			if reason != "" || !hit(tc.want) || hit(tc.wrong) {
				t.Errorf("%s got %v (%s), want %s and no %s", tc.kind, m, reason, tc.want, tc.wrong)
			}
		}
	})
	t.Run("unavailable-dedupe-and-no-match-text", func(t *testing.T) {
		limits := DefaultLimits()
		r := Result{Scope: Scope{Limits: limits}, Providers: []ProviderState{{Name: provider.Codex}}, Findings: []Finding{}}
		d := discovery{result: r}
		a := artifact{kind: Instruction, content: "some input", locations: []Location{{Provider: provider.Codex, Scope: "user", Label: "AGENTS.md"}}}
		e := matchesEvaluator{matches: []atr.Match{
			{RuleID: "R", Unavailable: true}, {RuleID: "R", Text: "PRIVATE_SENTINEL"}, {RuleID: "R"}, {RuleID: "T", Unavailable: true},
		}}
		d.evaluate(context.Background(), e, atr.NewBudget(limits.Regexp2), nil, nil, a)
		if len(d.result.Findings) != 1 || d.result.Findings[0].Title != "Safe catalogue title" ||
			!d.result.Findings[0].Unavailable || d.result.Summary.Unavailable != 1 || d.result.Summary.Scanned != 1 {
			t.Fatalf("%+v", d.result)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d.evaluate(ctx, e, atr.NewBudget(limits.Regexp2), nil, nil, a)
		if d.result.Skips[len(d.result.Skips)-1].Reason != TimeBudget || d.result.Summary.Unavailable != 2 {
			t.Fatalf("%+v", d.result)
		}
	})
}

type matchesEvaluator struct{ matches []atr.Match }

func (e matchesEvaluator) ScanCheckpoint(context.Context, string, string, []atr.Block, []string) []atr.Match {
	return e.matches
}
func (e matchesEvaluator) ScanToolDefinition(context.Context, atr.ToolDefinition) []atr.Match {
	return e.matches
}

func (e matchesEvaluator) ScanSkill(context.Context, string) []atr.Match   { return e.matches }
func (e matchesEvaluator) Evaluate(context.Context, atr.Event) []atr.Match { return e.matches }
func (e matchesEvaluator) Rule(id string) *atr.Rule {
	if id == "R" {
		return &atr.Rule{ID: id, Title: "Safe catalogue title", Severity: "high"}
	}
	return nil
}
