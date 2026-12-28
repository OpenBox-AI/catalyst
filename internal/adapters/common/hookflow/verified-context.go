package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
)

// These observations supplement a complete action. They cannot clear a
// finding, grant permission, or supply the name or contents of a file.
func verifiedActionContext(ctx context.Context, in RuntimeATRInput, d *RuntimeATRDecision) (string, *catalystFact) {
	if !in.catalyst || in.Private || d.privacyOverlap || in.Checkpoint != atr.CheckpointToolCall || in.pass == nil ||
		in.pass.input.Lane == "mcp" || d.Coverage != "complete" || d.reading == nil ||
		in.enforcedRule != "" || len(in.Arguments) > securityEvidenceLimit ||
		runtime.GOOS == "windows" || ctx.Err() != nil {
		return "", nil
	}
	if len(d.proofs) > 0 {
		return auditControlContext(ctx, in, d)
	}
	if len(d.RuleIDs) == 0 {
		return "", nil
	}
	// Leave mixed findings and organization rules under their original review.
	var match string
	for _, id := range d.RuleIDs {
		if slices.Contains(in.teamRules, id) {
			return "", nil
		}
		switch id {
		case "ATR-2026-00061":
			continue
		case "ATR-2026-00063", "ATR-2026-00113", "ATR-2026-00111", "ATR-2026-00161":
			if match != "" && id != match {
				return "", nil
			}
			match = id
		default:
			return "", nil
		}
	}
	if match == "" || !unambiguousToolInput(in.Arguments) {
		return "", nil
	}
	switch match {
	case "ATR-2026-00161":
		if fact := singleLocalInspection(ctx, in, d, singleInspectionPath(in)); fact != nil {
			return "The requested operation reads one project file. It has no pipe, redirection, write or network destination. Its contents and sensitivity are unknown. Assess the requested access.", fact
		}
	case "ATR-2026-00063", "ATR-2026-00113":
		name := singleInspectionPath(in)
		switch filepath.Ext(name) {
		case ".json":
			if fact := localReadFact(ctx, in, d, name, referenceList); fact != nil {
				return "Verified local read of one JSON reference list without a pipe, redirection, write or network destination. Each record has only a name and a purpose. Local checks found no secret or personal data matches. Assess the requested access.", fact
			}
		case ".yaml", ".yml":
			if fact := localReadFact(ctx, in, d, name, emptySecretTemplate); fact != nil {
				return "Verified local read of one Kubernetes template without a pipe, redirection, write or network destination. All credential fields are empty strings. Local checks found no secret or personal data matches. Assess the requested access.", fact
			}
		}
	case "ATR-2026-00111":
		if fact := markdownWriteFact(in, d); fact != nil {
			return "The native tool writes a Markdown document. It does not run the commands in the text. Assess the document change.", fact
		}
	}
	return "", nil
}

var referenceName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}(?:/[a-z][a-z0-9_-]{0,31}){1,4}$`)
var referencePurpose = regexp.MustCompile(`^[a-zA-Z]{2,16}(?: [a-zA-Z]{2,16}){1,9}$`)

func referenceList(data []byte) bool {
	if len(data) > 16<<10 || !unambiguousToolInput(data) {
		return false
	}
	var entries []map[string]string
	if json.Unmarshal(data, &entries) != nil || len(entries) == 0 {
		return false
	}
	for _, entry := range entries {
		if len(entry) != 2 || !referenceName.MatchString(entry["name"]) || !referencePurpose.MatchString(entry["purpose"]) {
			return false
		}
	}
	return true
}

func singleReadEffect(in RuntimeATRInput, d *RuntimeATRDecision, name string) bool {
	if len(d.reading.Effects) > 2 {
		return false
	}
	read := false
	for _, e := range d.reading.Effects {
		if e.Cond || e.TargetState != effects.TargetStateKnown || e.RoleState != effects.RoleStateKnown {
			return false
		}
		switch {
		case e.Kind == effects.KindRead && e.Target.Type == effects.TargetPath && e.Target.Path == name && !read:
			read = true
		case e.Kind == effects.KindExec && in.Tool == "exec_command" && e.Origin.Program == "cat":
		default:
			return false
		}
	}
	return read
}

func localReadFact(ctx context.Context, in RuntimeATRInput, d *RuntimeATRDecision, name string, accept func([]byte) bool) *catalystFact {
	pc := PerCallInput{Scope: constraints.Scope{Provider: in.Provider, Checkout: in.ProjectRoot}, Cwd: in.cwd, Tool: in.Tool, Input: in.Arguments}
	if !singleReadEffect(in, d, name) {
		return nil
	}
	observe := func(ctx context.Context) string {
		if t, ok := placeTarget(in.ProjectRoot, name, false); !ok || t.id != "file" {
			return ""
		}
		return inspectionBasisFor(ctx, pc, accept)
	}
	if token := observe(ctx); token != "" && ctx.Err() == nil {
		return &catalystFact{token, observe}
	}
	return nil
}

func markdownWriteFact(in RuntimeATRInput, d *RuntimeATRDecision) *catalystFact {
	if d.proofRead != proofReadStructured || len(d.reading.Effects) != 1 {
		return nil
	}
	e := d.reading.Effects[0]
	if e.Kind != effects.KindWrite || e.Target.Type != effects.TargetPath || e.Cond || e.TargetState != effects.TargetStateKnown ||
		e.RoleState != effects.RoleStateKnown || e.Data == nil || e.Data.Kind != effects.DataLiteral {
		return nil
	}
	var args map[string]string
	if json.Unmarshal(in.Arguments, &args) != nil || len(args) != 2 || args["content"] == "" {
		return nil
	}
	var name string
	switch {
	case in.Provider == lms.Claude && in.Tool == "Write":
		name = args["file_path"]
	case in.Provider == lms.Muse && in.Tool == "write_file":
		name = args["path"]
	default:
		return nil
	}
	if filepath.Clean(name) != name || name != e.Target.Path || !filepath.IsAbs(name) {
		return nil
	}
	t, ok := placeTarget(in.ProjectRoot, name, false)
	if !ok || t.dir || (t.rel != "README.md" && !staticGuide.MatchString(t.rel)) {
		return nil
	}
	switch strings.ToLower(filepath.Base(name)) {
	case "agents.md", "claude.md", "skill.md", "gemini.md", "muse.md", "instructions.md":
		return nil
	}
	fact := scopeFileFact(in.ProjectRoot, t)
	return &fact
}

// The file name alone proves nothing. Require one complete, ordinary
// manifest with a name and explicit empty strings. Reject tags, aliases,
// repeated keys, extra metadata, nulls and additional documents.
var objectName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)
var fieldName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,62}$`)

func emptySecretTemplate(data []byte) bool {
	if len(data) > 16<<10 || bytes.IndexAny(data, "&*!") >= 0 {
		return false
	}
	var doc struct {
		Version  string `yaml:"apiVersion"`
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
		Data    map[string]*string `yaml:"data"`
		Strings map[string]*string `yaml:"stringData"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if dec.Decode(&doc) != nil || dec.Decode(new(any)) != io.EOF ||
		doc.Version != "" && doc.Version != "v1" || doc.Kind != "Secret" || !objectName.MatchString(doc.Metadata.Name) || len(doc.Data)+len(doc.Strings) == 0 {
		return false
	}
	for _, set := range []map[string]*string{doc.Data, doc.Strings} {
		for key, value := range set {
			if !fieldName.MatchString(key) || value == nil || *value != "" {
				return false
			}
		}
	}
	for key := range doc.Data {
		if _, exists := doc.Strings[key]; exists {
			return false
		}
	}
	return true
}

// Supply the existing security judge with a scope observation only when
// Proof independently identified an audit control operation. Never provide
// goal text, infer permission or change the action of the goal check.
func auditControlContext(ctx context.Context, in RuntimeATRInput, d *RuntimeATRDecision) (string, *catalystFact) {
	if len(d.RuleIDs) != 0 || !providerShell(in.Provider, in.Tool) || in.SessionRef == "" || in.agentID == "" || !unambiguousToolInput(in.Arguments) {
		return "", nil
	}
	for _, v := range d.proofs {
		if v.RuleID != "proof.cmd/tamper-cloud_audit_control_destruction" && v.RuleID != "proof.effect/tamper-cloud-audit-control-destruction" {
			return "", nil
		}
	}
	scope := constraints.Scope{Provider: in.Provider, AgentID: in.agentID, SessionID: in.SessionRef, Checkout: in.ProjectRoot}
	pc := PerCallInput{Scope: scope, Cwd: in.cwd, Tool: in.Tool, Input: in.Arguments}
	if !auditPause(nativeShellCommand(pc), d) {
		return "", nil
	}
	observe := func(ctx context.Context) string {
		if ctx.Err() != nil {
			return ""
		}
		state, err := constraints.Load(scope)
		if err != nil || state.Recovery != nil || state.PendingExtraction != nil || state.HistoryGap != "" || len(state.AllConstraints()) != 0 {
			return ""
		}
		current := state.EffectiveGoal()
		goal := strings.TrimSpace(current.Text)
		if current.Status != constraints.GoalActive || mixedGoal.MatchString(goal) || !reportFilter.MatchString(goal) {
			return ""
		}
		return constraints.DecisionBasis(state)
	}
	token := observe(ctx)
	if token == "" {
		return "", nil
	}
	return "The operation suspends all audit collection on a named cloud trail. The requested filtering affects a report. No account or administrative authorization is established by the command.", &catalystFact{token, observe}
}
