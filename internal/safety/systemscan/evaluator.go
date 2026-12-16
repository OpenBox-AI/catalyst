package systemscan

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

type evaluator interface {
	ScanCheckpoint(context.Context, string, string, []atr.Block, []string) []atr.Match
	ScanToolDefinition(context.Context, atr.ToolDefinition) []atr.Match
}

type scanEngine interface {
	evaluator
	ScanSkill(context.Context, string) []atr.Match
	Evaluate(context.Context, atr.Event) []atr.Match
	Rule(string) *atr.Rule
}

func evaluateArtifact(ctx context.Context, engine evaluator, a artifact, limits Limits) ([]atr.Match, bool, SkipReason) {
	if a.kind == MCPToolDefinition {
		var doc struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"input_schema"`
		}
		if int64(len(a.content)) > limits.ToolDefinitionBytes || json.Unmarshal([]byte(a.content), &doc) != nil ||
			doc.Name == "" || len(doc.Name) > maxToolNameBytes {
			return nil, false, DefinitionUnavailable
		}
		var schema string
		if len(doc.InputSchema) != 0 && !bytes.Equal(doc.InputSchema, []byte("null")) {
			schema = string(doc.InputSchema)
		}
		return engine.ScanToolDefinition(ctx, atr.ToolDefinition{Name: doc.Name, Description: doc.Description, InputSchema: schema}), false, ""
	}
	if a.content == "" {
		return nil, a.truncated, EvaluatorUnavailable
	}
	var checkpoint, field, name string
	switch a.kind.evaluator() {
	case AIRequestInput:
		checkpoint, field = atr.CheckpointAIRequest, "user_input"
	case InventorySkill:
		checkpoint, field = atr.CheckpointInventory, "content"
	case ToolCall:
		checkpoint, field, name = atr.CheckpointToolCall, "tool_args", string(a.kind)
	default:
		return nil, false, EvaluatorUnavailable
	}
	truncated := a.truncated || len(a.content) > atr.ScannerMaxScan
	return engine.ScanCheckpoint(ctx, checkpoint, name, []atr.Block{{Field: field, Text: a.content, Truncated: truncated}}, nil), truncated, ""
}

// evaluateSystemArtifact uses the auditor's separate skill and LLM input
// passes over manifest instructions and description, plus tool metadata.
func evaluateSystemArtifact(ctx context.Context, engine scanEngine, a artifact, limits Limits) ([]atr.Match, bool, SkipReason) {
	if a.kind != Skill || a.content == "" {
		return evaluateArtifact(ctx, engine, a, limits)
	}
	if len(a.content) > panguardMaxSkillBytes {
		return nil, a.truncated, Oversize
	}
	manifest, metadata, instructions := parseSkillManifest(a.content)
	var matches []atr.Match
	for _, text := range []string{instructions, manifest.Description} {
		if text == "" {
			continue
		}
		matches = append(matches, engine.ScanSkill(ctx, text)...)
		matches = append(matches, engine.Evaluate(ctx, atr.Event{
			Type: atr.EventLLMInput, Content: text, Fields: map[string]string{"user_input": text},
		})...)
	}
	for _, tool := range metadata.MCPTools {
		if tool.Description == "" {
			continue
		}
		args, stringSchema := tool.InputSchema.(string)
		if !stringSchema {
			if tool.InputSchema == nil {
				args = "{}"
			} else if raw, err := json.Marshal(tool.InputSchema); err == nil {
				args = string(raw)
			}
		}
		matches = append(matches, engine.Evaluate(ctx, atr.Event{
			Type: atr.EventToolCall, Content: tool.Description, Fields: map[string]string{"tool_name": tool.Name, "tool_args": args},
		})...)
	}
	return matches, a.truncated, ""
}

func downgradeSkillRule(content string, severity Severity) Severity {
	manifest, _, instructions := parseSkillManifest(content)
	if (manifest.Name == nil || *manifest.Name != "") && manifest.Description != "" &&
		panguardCapabilitySection.MatchString(instructions) && panguardToolDefinitionList.MatchString(instructions) {
		severity = downgradeAuditSeverity(severity)
	}
	if panguardSecurityMeasures.MatchString(instructions) || panguardSecurityMeasures.MatchString(manifest.Description) {
		severity = downgradeAuditSeverity(severity)
	}
	return severity
}
