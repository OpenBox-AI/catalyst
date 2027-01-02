package timeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A session is bounded by its row count. Each row is charged a conservative
// 1 KiB plus its kept text, so the byte bound sits at the row cap times that
// charge and only bites when rows carry unusually large kept text.
const (
	maxProjectionRows  = 250000
	maxProjectionBytes = maxProjectionRows << 10
)

var scopePattern = regexp.MustCompile(`^sref1_[a-f0-9]{64}$`)
var labelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)
var kinds = []string{"prompt", "tool", "model", "goal", "review", "lifecycle", "observation"}
var contentNames = []string{"prompt", "input", "output", "reason", "goal", "review", "files", "changed", "statement", trace.ContentQuestion, trace.ContentSessionTitle, trace.ContentCommandArgs, trace.ContentMessage}

type Options struct {
	// AdditionalScopes have already been linked by the snapshot owner.
	AdditionalScopes []string
	Query            string
	BodyLimit        int
	// ListOnly retains all list facts without keeping detail-only bodies/facts.
	ListOnly bool
}
type contentEvidence struct {
	name      string
	field     trace.ContentField
	digest    [sha256.Size]byte
	truncated bool
	// files are the files the input of an apply_patch names.
	files []string
}

func (e contentEvidence) hasText() bool {
	return e.field.Value != nil && *e.field.Value != ""
}

// WorktreeMemberStage is a window-to-tool association. It does not report
// another attempt or supply an execution outcome.
const WorktreeMemberStage = "goal.worktree_member"

// Claude can follow an explicit failure with a generic completion containing
// the same error. Compare full captured outputs before clipping UI previews.
type claudeFailureOutput struct {
	call, tool, scope, thread string
	digest                    [sha256.Size]byte
}

func completeOutput(a trace.ContentAvailability) bool {
	return a.Truncated != nil && !*a.Truncated && a.Redacted != nil && !*a.Redacted
}

func claudeFailureKey(r trace.Record, output string, digest [sha256.Size]byte) *claudeFailureOutput {
	if r.Provider != "claude-code" || r.Correlation == nil || r.Correlation.ToolCallID == "" || output == "" {
		return nil
	}
	switch r.Activity.Labels[trace.LabelHook] {
	case "PostToolUseFailure":
		if ObservedToolResult(r) != "failed" {
			return nil
		}
	case "PostToolUse":
		message, ok := strings.CutPrefix(output, "Error: ")
		if !ok || message == "" || ObservedToolResult(r) != "succeeded" {
			return nil
		}
		digest = sha256.Sum256([]byte(message))
	default:
		return nil
	}
	return &claudeFailureOutput{call: r.Correlation.ToolCallID, tool: r.Activity.Tool, scope: r.SessionRef, thread: r.Correlation.ThreadID, digest: digest}
}

func claudeFailureFieldKey(r trace.Record, field trace.ContentField) *claudeFailureOutput {
	if r.Activity == nil || field.State != "captured" || field.Value == nil ||
		r.Activity.Content["output"].State != "captured" || !completeOutput(r.Activity.Content["output"]) ||
		!completeOutput(field.Availability()) || len(*field.Value) > trace.MaxBodyBytes {
		return nil
	}
	return claudeFailureKey(r, *field.Value, sha256.Sum256([]byte(*field.Value)))
}

// ClaudeFailureIdentity links a fully captured Claude failure and its later
// error echo by native call, tool, scope and output, without retaining text.
func ClaudeFailureIdentity(r trace.Record, field trace.ContentField) string {
	key := claudeFailureFieldKey(r, field)
	if key == nil {
		return ""
	}
	// Encode variable-length identity components separately before hashing.
	parts, _ := json.Marshal([]string{key.call, key.tool, key.scope, key.thread, hex.EncodeToString(key.digest[:])})
	sum := sha256.Sum256(parts)
	return hex.EncodeToString(sum[:])
}

type compactEvidence struct {
	claudeFailure         *claudeFailureOutput
	id                    string
	record                trace.Record
	content               []contentEvidence
	matches               bool
	decisionReasonMatches bool
	oldWarning            *recordedGoalWarning
	holdRef               string
	workflowFinding       bool
	// protectionBypass marks a developer's chat answer that released a
	// protection hard block.
	protectionBypass bool
	// confirmation is how a developer's chat answer was established.
	confirmation string
	finding      *Finding
	// advisories are the warnings a Catalyst pass let the action proceed with.
	advisories  []Finding
	gapReason   string
	blockReason string
	decision    *decisionFacts
}
type Builder struct {
	scopes       map[string]bool
	scope, query string
	limit, bytes int
	listOnly     bool
	rows         []compactEvidence
	support      []compactEvidence
	holdSupport  []compactEvidence
	// judgements are the post-call goal judgement states, by tool call.
	judgements map[judgementKey]GoalCheck
	snapshots  map[judgementKey][]SnapshotRef
	// snapshotMisses are the calls a snapshot was skipped or failed for.
	snapshotMisses map[judgementKey]bool
}

func NormalizeQuery(query string) (string, error) {
	if !utf8.ValidString(query) || len(query) > 256 {
		return "", &Error{Code: "invalid_query"}
	}
	return strings.ToLower(strings.TrimSpace(query)), nil
}
func NewBuilder(scope string, options Options) (*Builder, error) {
	if !scopePattern.MatchString(scope) {
		return nil, &Error{Code: "invalid_query"}
	}
	query, err := NormalizeQuery(options.Query)
	if err != nil {
		return nil, err
	}
	limit := options.BodyLimit
	if limit == 0 {
		limit = 8192
	}
	if limit < 0 || limit > trace.MaxBodyBytes {
		return nil, &Error{Code: "invalid_query"}
	}
	scopes := map[string]bool{scope: true}
	for _, related := range options.AdditionalScopes {
		if !scopePattern.MatchString(related) {
			return nil, &Error{Code: "invalid_query"}
		}
		scopes[related] = true
	}
	return &Builder{scope: scope, scopes: scopes, query: query, limit: limit, listOnly: options.ListOnly}, nil
}

// Add searches permitted full bounded content, then retains only the requested
// representation. Callers can stream large file-backed bodies one at a time.
func (b *Builder) Add(id string, r trace.Record) error {
	return b.add(id, r, false)
}

// AddHoldSupport projects cross-action evidence into a hold's outcome. These
// records retain their own activity membership and cannot alter the hold's
// content or verdict.
func (b *Builder) AddHoldSupport(id string, r trace.Record) error {
	return b.add(id, r, true)
}

func (b *Builder) add(id string, r trace.Record, holdSupport bool) error {
	if !b.scopes[r.SessionRef] {
		return &Error{Code: "invalid_query"}
	}
	if len(id) == 0 || len(id) > 512 {
		return &Error{Code: "invalid_query"}
	}
	holdRef := HoldReference(r)
	var supportFailure *claudeFailureOutput
	if holdSupport {
		if r.Activity == nil || r.Activity.Version != 1 || (holdRef == "" && ObservedToolResult(r) == "") {
			return nil
		}
		// A matching failure echo can settle the retry. Keep only its
		// identity; the retry's output never belongs to the original hold.
		if r.Stage != trace.StageDecisionResponse {
			supportFailure = holdFailureKey(r)
			a := *r.Activity
			a.Content = nil
			r.Activity, r.Detail = &a, nil
		}
	}
	// A goal judgement is a fact about the tool call it names, never an
	// activity of its own.
	if err := b.addJudgement(r); err != nil {
		return err
	}
	if err := b.addSnapshot(r); err != nil {
		return err
	}
	member := r.Stage == WorktreeMemberStage
	if r.Activity == nil || member {
		if r.HookInvocationID == "" && (!member || r.Correlation == nil || r.Correlation.ToolCallID == "") {
			return nil
		}
		b.bytes += 1024 + len(id)
		if b.bytes > maxProjectionBytes || len(b.rows)+len(b.support)+len(b.holdSupport) >= maxProjectionRows {
			return &Error{Code: "query_budget_exceeded"}
		}
		// Supporting diagnostics contribute identity only, never historical text,
		// outcomes, timing, or search facts.
		clean := trace.Record{Provider: r.Provider, SessionRef: r.SessionRef, HookInvocationID: r.HookInvocationID}
		if member {
			clean.Stage, clean.Correlation = WorktreeMemberStage, r.Correlation
		}
		b.support = append(b.support, compactEvidence{id: id, record: clean})
		return nil
	}
	if r.Activity.Version != 1 {
		return nil
	}
	a := *r.Activity
	r.Activity = &a
	if a.Execution == "prevented" {
		g := a.Governance
		if g == nil || !g.Refused || !g.Emitted || g.WriteState != "complete" || !slices.Contains([]string{"deny", "block", "halt"}, g.Applied) {
			a.Execution = "unreported"
		}
	}
	if !slices.Contains(kinds, a.Kind) {
		a.Kind = "observation"
	}
	a.Source = Source(r)
	if !labelPattern.MatchString(a.Tool) {
		a.Tool = ""
	}
	if !labelPattern.MatchString(a.Model) {
		a.Model = ""
	}
	a.Labels = cleanLabels(a.Labels)
	for k, v := range a.Labels {
		b.bytes += len(k) + len(v)
	}
	c := compactEvidence{id: id, record: r, matches: b.query == "", claudeFailure: supportFailure}
	c.oldWarning = readRecordedGoalWarning(r)
	c.decision = readDecisionFacts(r)
	c.holdRef = holdRef
	c.workflowFinding = CatalystHoldFinding(r)
	if r.Stage == trace.StageDecisionResponse && DeveloperChatAnswer(r.Outcome) {
		c.protectionBypass, _ = r.Detail["protection_bypass"].(bool)
		if how, _ := r.Detail["confirmation"].(string); how == "system_prompt" || how == "unverified_chat" {
			c.confirmation = how
		}
	}
	c.finding = recordedFinding(r)
	if c.finding != nil {
		b.bytes += len(c.finding.RuleID) + len(c.finding.Category)
		if b.query != "" && strings.Contains(strings.ToLower(c.finding.RuleID), b.query) {
			c.matches = true
		}
	}
	c.advisories, c.gapReason, c.blockReason = catalystRowReasons(r)
	for _, f := range c.advisories {
		b.bytes += len(f.RuleID) + len(f.Category)
		if b.query != "" && strings.Contains(strings.ToLower(f.RuleID), b.query) {
			c.matches = true
		}
	}
	if c.oldWarning != nil {
		b.bytes += len(c.oldWarning.reason)
	}
	if b.query != "" && strings.Contains(strings.ToLower(title(r)), b.query) {
		c.matches = true
	}
	var fields map[string]trace.ContentField
	if raw, err := json.Marshal(r.Detail["content"]); err == nil {
		_ = json.Unmarshal(raw, &fields)
	}
	for _, name := range contentNames {
		availability, known := a.Content[name]
		field, reported := fields[name]
		if !known && !reported {
			continue
		}
		if !known {
			availability.State = "not_recorded"
		}
		if !slices.Contains([]string{"captured", "capture_disabled", "provider_unreported", "not_recorded", "unreadable"}, availability.State) {
			availability.State = "not_recorded"
		}
		safe := trace.ContentField{State: availability.State, Bytes: availability.Bytes}
		if name == "input" && known && a.Content[name].State == "not_recorded" {
			// Never project arbitrary trace text as an explanation.
			switch availability.WithheldReason {
			case "safety_check_incomplete", "private_session", "private_response", "redaction_failed", "command_unavailable":
				safe.WithheldReason = availability.WithheldReason
			}
		}
		entry := contentEvidence{name: name}
		if availability.State == "captured" && field.State == "captured" && field.Value != nil {
			value := clip(*field.Value, trace.MaxBodyBytes)
			entry.digest = sha256.Sum256([]byte(value))
			if name == "output" && completeOutput(availability) && completeOutput(field.Availability()) && len(value) == len(*field.Value) {
				c.claudeFailure = claudeFailureKey(r, value, entry.digest)
			}
			if b.query != "" && strings.Contains(strings.ToLower(value), b.query) {
				c.matches = true
				if name == "reason" && r.Stage == trace.StageDecisionResponse {
					c.decisionReasonMatches = true
				}
			}
			if name == "input" && a.Tool == "apply_patch" {
				entry.files = patchedFiles(value)
				for _, file := range entry.files {
					b.bytes += len(file)
				}
			}
			keep := b.limit
			if limit := textCaps[name]; b.listOnly && limit > keep {
				// The list shows these as conversation text, beyond its preview.
				keep = limit
			}
			preview := clip(value, keep)
			if len(preview) < len(*field.Value) {
				preview = strings.Clone(preview)
			}
			safe.Value = &preview
			safe.Redacted = availability.Redacted
			safe.Truncated = availability.Truncated
			entry.truncated = len(preview) < len(*field.Value)
		} else if availability.State == "captured" {
			safe.State = "unreadable"
		}
		entry.field = safe
		c.content = append(c.content, entry)
		b.bytes += len(name) + 128
		if safe.Value != nil {
			b.bytes += len(*safe.Value)
		}
	}
	// No arbitrary metadata, Summary, Err, headers, or unchecked text survives.
	a.Content = nil
	c.record.Detail = nil
	c.record.Summary = ""
	c.record.Err = ""
	b.bytes += 1024 + len(id)
	if b.bytes > maxProjectionBytes || len(b.rows)+len(b.support)+len(b.holdSupport) >= maxProjectionRows {
		return &Error{Code: "query_budget_exceeded"}
	}
	if holdSupport {
		b.holdSupport = append(b.holdSupport, c)
	} else {
		b.rows = append(b.rows, c)
	}
	return nil
}

// maxChangedFiles bounds the files listed for one patch.
const maxChangedFiles = 500

// patchedFiles are the files an apply_patch input names, each once and as the
// patch wrote it, a moved file by its new name. It reads the whole input: the
// preview usually ends before the second file.
func patchedFiles(input string) []string {
	body, ok := constraints.PatchBody(json.RawMessage(input))
	if !ok {
		return nil
	}
	var files []string
	for line := range constraints.PatchLines(body) {
		switch line.Header {
		case constraints.PatchAdd, constraints.PatchUpdate, constraints.PatchDelete:
			files = append(files, clip(line.Path, 512))
		case constraints.PatchMove:
			if len(files) > 0 {
				files[len(files)-1] = clip(line.Path, 512)
			}
		}
	}
	seen := map[string]bool{}
	files = slices.DeleteFunc(files, func(file string) bool {
		again := file == "" || seen[file]
		seen[file] = true
		return again
	})
	files = files[:min(len(files), maxChangedFiles)]
	for i := range files {
		files[i] = strings.Clone(files[i]) // not the whole patch
	}
	return files
}

func clip(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

// Source honors the explicit activity source. Known stage semantics are only a
// classification fallback and never establish identity or execution outcomes.
func Source(r trace.Record) string {
	if r.Activity != nil && slices.Contains([]string{"hook", "model", "inference", "openbox"}, r.Activity.Source) {
		return r.Activity.Source
	}
	if strings.HasPrefix(r.Stage, "lms") || strings.Contains(r.Proc, "lms") {
		return "inference"
	}
	if r.Lane == "hook" || strings.HasPrefix(r.Stage, "hook.") {
		return "hook"
	}
	if slices.Contains([]string{"otel", "proxy", "gateway"}, r.Lane) {
		return "model"
	}
	return "openbox"
}

func title(r trace.Record) string {
	a := r.Activity
	switch a.Kind {
	case "prompt":
		return "Prompt submitted"
	case "tool":
		if a.Tool != "" {
			return "Tool: " + a.Tool
		}
		return "Tool activity"
	case "model":
		if a.Model != "" {
			return "Model: " + a.Model
		}
		return "Model activity"
	case "goal":
		return "Goal updated"
	case "review":
		return "OpenBox review"
	case "lifecycle":
		return "Session lifecycle"
	default:
		return "Recorded observation"
	}
}

func key(parts ...string) string { b, _ := json.Marshal(parts); return string(b) }
func identityParts(r trace.Record) (native string, aliases []string) {
	a := r.Activity
	c := trace.Correlation{}
	if r.Correlation != nil {
		c = *r.Correlation
	}
	ns := []string{r.Provider, r.SessionRef, a.Kind, c.ThreadID}
	semantic := "action"
	if a.Kind == "model" {
		semantic = "turn"
		if r.RequestID != "" {
			semantic = "request"
		}
		if c.RequestIdentity == "synthetic_observation" {
			semantic = "observation:" + r.Lane
		}
	}
	ns = append(ns, semantic)
	if a.Kind == "tool" && c.ToolCallID != "" {
		native = key(append(ns, "tool", c.ToolCallID)...)
	}
	if a.Kind == "model" && r.RequestID != "" {
		native = key(append(ns, "request", r.RequestID)...)
	}
	if native == "" && a.Kind == "model" && semantic == "turn" && c.TurnID != "" {
		native = key(append(ns, "turn", c.TurnID)...)
		if a.Source == "hook" && r.HookInvocationID != "" {
			// A turn record is written by each Stop: every reply is its own
			// activity, so a turn with two Stops holds two replies, not a conflict.
			native = key(append(ns, "turn", c.TurnID, "invocation", r.HookInvocationID)...)
		}
	}
	if r.HookInvocationID != "" {
		aliases = append(aliases, key(r.Provider, r.SessionRef, a.Kind, semantic, "invocation", r.HookInvocationID))
	}
	if c.WireActivityID != "" {
		lane := r.Lane
		if lane == "" {
			lane = Source(r)
		}
		aliases = append(aliases, key(append(ns, "wire", lane, c.WireActivityID)...))
	}
	if r.EventID != "" {
		lane := r.Lane
		if lane == "" {
			lane = Source(r)
		}
		aliases = append(aliases, key(append(ns, "event", lane, r.EventID)...))
	}
	return native, aliases
}

func (b *Builder) groups(ctx context.Context) (map[string][]*compactEvidence, error) {
	// Resolve complete components before choosing identity. Incompatible native
	// operations sharing a weaker alias remain separate and expose no guessed join.
	parent := make([]int, len(b.rows))
	for i := range parent {
		parent[i] = i
	}
	root := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	keys := map[string]int{}
	natives := make([]string, len(b.rows))
	aliases := make([][]string, len(b.rows))
	for i, row := range b.rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		natives[i], aliases[i] = identityParts(row.record)
		all := append([]string{}, aliases[i]...)
		if natives[i] != "" {
			all = append(all, natives[i])
		}
		for _, k := range all {
			if j, ok := keys[k]; ok {
				parent[root(i)] = root(j)
			} else {
				keys[k] = i
			}
		}
	}
	type component struct {
		native, alias string
		conflict      bool
		thread        string
	}
	components := map[int]component{}
	for i, row := range b.rows {
		k := root(i)
		c := components[k]
		if natives[i] != "" {
			if c.native != "" && c.native != natives[i] {
				c.conflict = true
			}
			c.native = natives[i]
		}
		if row.record.Correlation != nil && row.record.Correlation.ThreadID != "" {
			thread := row.record.Correlation.ThreadID
			if c.thread != "" && c.thread != thread {
				c.conflict = true
			}
			c.thread = thread
		}
		for _, alias := range aliases[i] {
			if c.alias == "" || alias < c.alias {
				c.alias = alias
			}
		}
		components[k] = c
	}
	groups := map[string][]*compactEvidence{}
	for i, row := range b.rows {
		c := components[root(i)]
		identity := c.native
		if c.conflict {
			identity = natives[i]
		}
		if identity == "" && !c.conflict {
			identity = c.alias
		}
		if identity == "" {
			identity = key(row.record.SessionRef, "evidence", row.id)
		}
		groups[identity] = append(groups[identity], &b.rows[i])
	}
	// A session binding alone does not identify an action. Only an invocation
	// that names one projected activity can attach non-versioned diagnostics.
	byInvocation := map[string]map[string]bool{}
	type memberKey struct{ provider, scope, invocation, call string }
	// Only index identities requested by a window member. All supplied keys
	// must agree; a bare session or a tool name never establishes a match.
	toolOwners := map[memberKey]map[string]bool{}
	for _, support := range b.support {
		r := support.record
		if r.Stage == WorktreeMemberStage {
			call := ""
			if r.Correlation != nil {
				call = r.Correlation.ToolCallID
			}
			toolOwners[memberKey{r.Provider, r.SessionRef, r.HookInvocationID, call}] = map[string]bool{}
		}
	}
	addOwner := func(k memberKey, identity string) {
		if candidates := toolOwners[k]; candidates != nil {
			candidates[identity] = true
		}
	}
	for identity, rows := range groups {
		for _, row := range rows {
			r := row.record
			inv := r.HookInvocationID
			if len(toolOwners) > 0 && r.Activity.Kind == "tool" {
				if inv != "" {
					addOwner(memberKey{r.Provider, r.SessionRef, inv, ""}, identity)
				}
				if r.Correlation != nil && r.Correlation.ToolCallID != "" {
					k := memberKey{r.Provider, r.SessionRef, inv, r.Correlation.ToolCallID}
					addOwner(k, identity)
					k.invocation = ""
					addOwner(k, identity)
				}
			}
			if inv == "" {
				continue
			}
			if byInvocation[inv] == nil {
				byInvocation[inv] = map[string]bool{}
			}
			byInvocation[inv][identity] = true
		}
	}
	for i := range b.support {
		support := &b.support[i]
		r := support.record
		candidates := byInvocation[r.HookInvocationID]
		if r.Stage == WorktreeMemberStage {
			call := ""
			if r.Correlation != nil {
				call = r.Correlation.ToolCallID
			}
			candidates = toolOwners[memberKey{r.Provider, r.SessionRef, r.HookInvocationID, call}]
		}
		if len(candidates) != 1 {
			continue
		}
		for identity := range candidates {
			if support.record.Provider != "" && support.record.Provider != groups[identity][0].record.Provider {
				continue
			}
			groups[identity] = append(groups[identity], support)
		}
	}
	return groups, nil
}

func (b *Builder) Build(ctx context.Context) ([]Activity, error) {
	groups, err := b.groups(ctx)
	if err != nil {
		return nil, err
	}
	holds, err := indexHoldEvidence(ctx, groups, b.holdSupport)
	if err != nil {
		return nil, err
	}
	result := make([]Activity, 0, len(groups))
	for identity, rows := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sort.Slice(rows, func(i, j int) bool {
			if !rows[i].record.TS.Equal(rows[j].record.TS) {
				return rows[i].record.TS.Before(rows[j].record.TS)
			}
			return rows[i].id < rows[j].id
		})
		b.restoreGoalWarnings(rows)
		if holds.consumed[identity] {
			continue
		}
		activity := projectActivity(identity, rows, b.listOnly)
		holds.applyOutcome(&activity, rows, b.listOnly)
		activity.Item.GoalCheck = b.goalCheck(rows)
		if refs := b.snapshotOf(rows); len(refs) > 0 {
			activity.Item.Snapshot = &refs[0]
			activity.Item.MoreSnapshots = refs[1:]
			if b.snapshotMissed(rows) {
				activity.Item.SnapshotPartial = true
			} else {
				activity.Item.Status = snapshotStatus(activity.Item.Status)
			}
		}
		activity.searchQuery = b.query
		result = append(result, activity)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Item.ID < result[j].Item.ID })
	return result, nil
}

func projectActivity(identity string, rows []*compactEvidence, listOnly bool) Activity {
	first := rows[0].record
	for _, row := range rows {
		if row.record.Activity != nil {
			first = row.record
			break
		}
	}
	a := Activity{Item: Item{ID: fmtID(identity), Kind: first.Activity.Kind, Source: first.Activity.Source, Title: title(first), RecordedAt: first.TS, Execution: "unreported", Governance: []trace.GovernanceEvidence{}, Delivery: []string{}, ContentAvailability: map[string]trace.ContentAvailability{}, Provenance: map[string][]string{}}, Content: map[string]trace.ContentField{}, Facts: []Fact{}, Evidence: []string{}, Usage: []trace.UsageEvidence{}, Timing: []trace.TimingEvidence{}, Completeness: "unknown"}
	executions := map[string]bool{}
	a.RepresentationTruncated = map[string]bool{}
	labels := map[string]string{}
	contentDigests := map[string][sha256.Size]byte{}
	a.telemetryOnly = true
	a.bookkeepingOnly = true
	deniedByAgent := false
	legacyHook := ""
	var gapReason, blockReason string
	var reminded bool
	var warningReason, notCheckedReason *contentEvidence
	var failures map[claudeFailureOutput]*compactEvidence
	for _, row := range rows {
		r := row.record
		if r.Activity == nil {
			if !listOnly {
				a.Evidence = append(a.Evidence, row.id)
			}
			proof(&a, "supporting", row.id)
			continue
		}
		a.decision.merge(row.decision)
		facts := r.Activity
		failureEcho := false
		if key := row.claudeFailure; key != nil {
			if facts.Execution == "failed" {
				if failures == nil {
					failures = make(map[claudeFailureOutput]*compactEvidence)
				}
				failures[*key] = row
			} else if previous := failures[*key]; previous != nil {
				failureEcho = previous.record.TS.Before(r.TS)
			}
		}
		if row.blockReason != "" {
			blockReason = row.blockReason
		}
		if gapReason == "" {
			gapReason = row.gapReason
		}
		reminded = reminded || (r.Stage == trace.StageCatalystReminder && r.Outcome == "held_for_reminder" && facts.Source == "hook" && facts.Kind == "tool")
		if row.finding != nil && len(a.Item.Findings) < 16 {
			a.Item.Findings = uniqueValue(a.Item.Findings, *row.finding)
			proof(&a, "finding", row.id)
		}
		for _, f := range row.advisories {
			if len(a.Item.Findings) < 16 {
				a.Item.Findings = uniqueValue(a.Item.Findings, f)
				proof(&a, "finding", row.id)
			}
		}
		if r.TS.After(a.latestAt) {
			a.latestAt = r.TS
		}
		for k, v := range facts.Labels {
			if a.labels == nil {
				a.labels = map[string]string{}
			}
			if a.labels[k] == "" {
				a.labels[k] = v
			}
		}
		// Records written before activities carried labels name their hook only on
		// the invocation's own hook.in/hook.out record, as its event type.
		if legacyHook == "" && (r.Stage == "hook.in" || r.Stage == "hook.out") && labelPattern.MatchString(r.EventType) {
			legacyHook = r.EventType
		}
		deniedByAgent = deniedByAgent || facts.Labels[trace.LabelHook] == "PermissionDenied"
		if a.invocation == "" {
			a.invocation = r.HookInvocationID
		}
		a.cloud = a.cloud || r.Proc == trace.ProcCloud
		a.telemetryOnly = a.telemetryOnly && r.Lane == "otel" && facts.Source == "model"
		a.bookkeepingOnly = a.bookkeepingOnly && slices.Contains(bookkeepingStages, r.Stage)
		a.turnEvent = a.turnEvent || r.EventType == "TurnStarted" || r.EventType == "TurnCompleted"
		a.Matches = a.Matches || row.matches
		if !listOnly {
			a.Evidence = append(a.Evidence, row.id)
		}
		if !r.OccurredAt.IsZero() && (a.Item.OccurredAt.IsZero() || r.OccurredAt.Before(a.Item.OccurredAt)) {
			a.Item.OccurredAt = r.OccurredAt
		}
		if r.Correlation != nil {
			if r.Correlation.ThreadID != "" {
				a.Item.ThreadID = r.Correlation.ThreadID
			}
			if r.Correlation.TurnID != "" {
				if a.Item.TurnID != "" && a.Item.TurnID != r.Correlation.TurnID {
					a.Item.Conflicts = appendUnique(a.Item.Conflicts, "turn identity")
				}
				a.Item.TurnID = r.Correlation.TurnID
			}
		}
		if r.Activity.Tool != "" || r.Activity.Model != "" {
			a.Item.Title = title(r)
		}
		for name, label := range map[string]string{"tool": facts.Tool, "model": facts.Model} {
			if label == "" {
				continue
			}
			if old := labels[name]; old != "" && old != label {
				a.Item.Conflicts = appendUnique(a.Item.Conflicts, name+" labels")
			}
			labels[name] = label
			proof(&a, name+":"+label, row.id)
		}
		if !listOnly {
			content := make(map[string]trace.ContentField, len(row.content))
			truncated := map[string]bool{}
			for _, entry := range row.content {
				content[entry.name] = entry.field
				if entry.field.Value != nil {
					truncated[entry.name] = entry.truncated
				}
			}
			a.Facts = append(a.Facts, Fact{EvidenceID: row.id, Tool: facts.Tool, Model: facts.Model, Governance: facts.Governance, Execution: facts.Execution, Delivery: facts.Delivery, Usage: facts.Usage, Timing: facts.Timing, Content: content, RepresentationTruncated: truncated})
		}
		if facts.Governance != nil {
			a.Item.Governance = append(a.Item.Governance, *facts.Governance)
			proof(&a, "governance", row.id)
		}
		if facts.Delivery != "" {
			a.Item.Delivery = appendUnique(a.Item.Delivery, facts.Delivery)
			proof(&a, "delivery", row.id)
		}
		if facts.Execution != "" {
			if !failureEcho {
				executions[facts.Execution] = true
			}
			proof(&a, "execution:"+facts.Execution, row.id)
		}
		if facts.Usage != nil {
			a.Usage = uniqueValue(a.Usage, *facts.Usage)
			proof(&a, "usage", row.id)
		}
		if facts.Timing != nil {
			a.Timing = uniqueValue(a.Timing, *facts.Timing)
			proof(&a, "timing", row.id)
		}
		g := facts.Governance
		goalWarning := row.oldWarning != nil ||
			g != nil && decisionKind(g.Verdict) == "warn"
		// A silent note's reason says why its check could not decide.
		var checkReason **contentEvidence
		switch {
		case goalWarning:
			checkReason = &warningReason
		case g != nil && decisionKind(g.Verdict) == notChecked:
			checkReason = &notCheckedReason
		}
		for i := range row.content {
			entry := &row.content[i]
			name, field := entry.name, entry.field
			proof(&a, "content:"+name, row.id)
			if failureEcho && name == "output" {
				continue // the explicit failure already supplies this output
			}
			if name == "reason" && checkReason != nil {
				if *checkReason == nil || !(*checkReason).hasText() && entry.hasText() {
					*checkReason = entry
				}
				continue // this check's reason only explains its own status
			}
			old, have := a.Content[name]
			// An ALLOW with no explanation of its own leaves the preceding
			// check's capture-disabled reason and byte count available.
			if name == "reason" && g != nil && decisionKind(g.Verdict) == "allow" && field.State == "not_recorded" && old.State == "capture_disabled" {
				continue
			}
			// The result hook normally reports only output. Its empty input
			// must not erase the reason recorded before execution.
			if name == "input" && (old.WithheldReason != "" || old.State == "capture_disabled") &&
				(field.State == "provider_unreported" || field.State == "not_recorded" && field.WithheldReason == "") {
				continue
			}
			if have && old.Value != nil && field.Value != nil && contentDigests[name] != entry.digest {
				a.Item.Conflicts = appendUnique(a.Item.Conflicts, "content:"+name)
			}
			if !have || field.State == "captured" || old.State != "captured" {
				a.Content[name] = field
				contentDigests[name] = entry.digest
				a.RepresentationTruncated[name] = entry.truncated
				if name == "input" {
					a.Item.ChangedFiles = entry.files
				}
				a.Item.ContentAvailability[name] = field.Availability()
			}
		}
		proof(&a, "source:"+facts.Source, row.id)
	}
	terminal := []string{}
	for _, state := range []string{"succeeded", "failed", "cancelled", "prevented"} {
		if executions[state] {
			terminal = append(terminal, state)
		}
	}
	if len(terminal) > 1 {
		a.Item.Conflicts = appendUnique(a.Item.Conflicts, "execution outcomes")
	} else if len(terminal) == 1 {
		a.Item.Execution = terminal[0]
	} else {
		for _, state := range []string{"result_received", "started", "not_observed"} {
			if executions[state] {
				a.Item.Execution = state
				break
			}
		}
	}
	if len(terminal) == 1 {
		a.Completeness = "complete"
	} else if len(rows) > 0 {
		a.Completeness = "partial"
	}
	if len(a.Item.Conflicts) > 0 {
		a.Completeness = "partial"
	}
	a.Item.EvidenceCount = len(rows)
	if legacyHook != "" && a.labels[trace.LabelHook] == "" {
		if a.labels == nil {
			a.labels = map[string]string{}
		}
		a.labels[trace.LabelHook] = legacyHook
		deniedByAgent = deniedByAgent || legacyHook == "PermissionDenied"
		// Before labels, the main record named no hook, so the bookkeeping is
		// all that names the invocation; it is not a duplicate of anything.
		a.bookkeepingOnly = false
	}
	a.tool = labels["tool"]
	a.Item.Status = status(a.Item, deniedByAgent)
	if a.Item.Status == "blocked" {
		a.Item.CheckReason = blockReason
	}
	if a.Item.Status == "" || a.Item.Status == "ok" || a.Item.Status == notChecked {
		switch {
		case len(a.Item.Findings) > 0:
			a.Item.Status = "warning"
		case reminded:
			a.Item.Status = "reminded"
		case gapReason != "":
			a.Item.Status, a.Item.CheckReason = notChecked, gapReason
		}
	}
	// A later policy allow can have its own reason. A warning row explains
	// the check that warned, and a not-checked row the check that could not
	// decide; the individual facts retain every reason.
	var shown *contentEvidence
	switch a.Item.Status {
	case "warning":
		shown = warningReason
	case "blocked":
		if a.Item.Execution == "prevented" && a.Content["reason"].Value == nil &&
			slices.ContainsFunc(a.Item.Governance, func(g trace.GovernanceEvidence) bool {
				return g.Source == "personal_warn" && g.Refused && g.Emitted && g.WriteState == "complete"
			}) {
			// A Personal Warn refusal holds the action for the recorded warning.
			shown = warningReason
		}
	case notChecked:
		shown = notCheckedReason
	}
	if shown != nil {
		a.Content["reason"] = shown.field
		a.Item.ContentAvailability["reason"] = shown.field.Availability()
		a.RepresentationTruncated["reason"] = shown.truncated
	}
	for _, name := range []string{"prompt", "input", "goal", "statement", "reason", "output"} {
		if field, ok := a.Content[name]; ok && field.Value != nil {
			a.Item.Preview = clip(*field.Value, 512)
			a.previewField = name
			a.Item.PreviewTruncated = a.RepresentationTruncated[name] || len(a.Item.Preview) < len(*field.Value)
			break
		}
	}
	slices.Sort(a.Item.Conflicts)
	if a.Item.TurnID == "" {
		if turn := a.labels[trace.LabelPromptID]; len(turn) <= 512 {
			a.Item.TurnID = turn
		}
	}
	for name, limit := range textCaps {
		if field, ok := a.Content[name]; ok && field.State == "captured" && field.Value != nil {
			if a.text == nil {
				a.text = map[string]string{}
			}
			var cut bool
			if proseNames[name] {
				a.text[name], cut = cleanProse(*field.Value, limit)
			} else {
				a.text[name], cut = cleanTextCut(*field.Value, limit)
			}
			// Cut here, or already when the builder kept the value (a body
			// longer than the list keeps is clipped before it is cleaned).
			if cut || a.RepresentationTruncated[name] {
				if a.textCut == nil {
					a.textCut = map[string]bool{}
				}
				a.textCut[name] = true
			}
		}
	}
	if digest, ok := contentDigests["prompt"]; ok && a.Content["prompt"].Value != nil {
		a.promptDigest = hex.EncodeToString(digest[:])
	}
	a.model = labels["model"]
	a.Item.Tool = a.tool
	a.role, a.Item.Marker = classify(&a)
	switch {
	case a.Item.Marker != nil:
		a.Item.Title = markerTitles[a.Item.Marker.Kind]
	case a.role == roleItem && a.Item.Kind == "observation" && a.tool != "":
		// A tool line recorded only as an observation (the agent's own denial).
		a.Item.Title = a.tool
	}
	if listOnly {
		a.Content, a.RepresentationTruncated, a.Facts, a.Evidence, a.Timing = nil, nil, nil, nil, nil
	}
	return a
}

func fmtID(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return "a1_" + hex.EncodeToString(sum[:])
}
func proof(a *Activity, field, id string) {
	a.Item.Provenance[field] = appendUnique(a.Item.Provenance[field], id)
}
func appendUnique(list []string, value string) []string {
	if !slices.Contains(list, value) {
		return append(list, value)
	}
	return list
}
func uniqueValue[T any](values []T, value T) []T {
	encoded, _ := json.Marshal(value)
	for _, old := range values {
		raw, _ := json.Marshal(old)
		if string(raw) == string(encoded) {
			return values
		}
	}
	return append(values, value)
}

// Evidence carries a record already attributed to its exact snapshot scope.
type Evidence struct {
	ID     string
	Record trace.Record
}

// Membership uses the same grouping rules as full projection without building
// presentation facts or needing content. It selects exact detail readback rows.
func Membership(ctx context.Context, scope string, evidence []Evidence, additionalScopes ...string) (map[string][]string, error) {
	builder, err := NewBuilder(scope, Options{AdditionalScopes: additionalScopes})
	if err != nil {
		return nil, err
	}
	for _, row := range evidence {
		if err = builder.Add(row.ID, row.Record); err != nil {
			return nil, err
		}
	}
	groups, err := builder.groups(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(groups))
	for identity, rows := range groups {
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.id)
		}
		sort.Strings(ids)
		out[fmtID(identity)] = ids
	}
	return out, nil
}
