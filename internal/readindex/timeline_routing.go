package readindex

import (
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var timelineSessionRef = regexp.MustCompile(`^sref1_[0-9a-f]{64}$`)

// Routing is deliberately allowlisted. Even oversized records must be scoped
// before their content is read; summary, errors and detail never enter this
// envelope. It is derived metadata, not another authoritative event store.
type timelineRouting struct {
	// A missing tag on an old member-shaped row requires its stored stage.
	WorktreeMember *bool                   `json:"worktree_member,omitempty"`
	SessionContext string                  `json:"session_context,omitempty"`
	Version        int                     `json:"version,omitempty"`
	Provider       string                  `json:"provider,omitempty"`
	SessionRef     string                  `json:"session_ref,omitempty"`
	Invocation     string                  `json:"invocation,omitempty"`
	Launch         string                  `json:"launch,omitempty"`
	NativeSession  string                  `json:"native_session,omitempty"`
	Unsupported    bool                    `json:"unsupported,omitempty"`
	Action         *timelineActionIdentity `json:"action,omitempty"`
}

// These fields select activity membership only after exact ownership is known.
// In particular, event/wire aliases never participate in scope acquisition.
type timelineActionIdentity struct {
	Kind            string `json:"kind"`
	Source          string `json:"source"`
	Lane            string `json:"lane,omitempty"`
	Request         string `json:"request,omitempty"`
	Event           string `json:"event,omitempty"`
	ToolCall        string `json:"tool_call,omitempty"`
	Turn            string `json:"turn,omitempty"`
	Thread          string `json:"thread,omitempty"`
	Wire            string `json:"wire,omitempty"`
	RequestIdentity string `json:"request_identity,omitempty"`
	// Hook is the provider hook that wrote the row. It never joins identity;
	// it lets a snapshot check skip rows the list never shows.
	Hook string `json:"hook,omitempty"`
	// Governed says the row carries an OpenBox decision, which keeps an
	// otherwise hidden row on the list.
	Governed bool `json:"governed,omitempty"`
}

// listShownHooks are the lifecycle and observation hooks the list shows in
// some form (a marker, an entry, a prompt field, a session field, a line).
var listShownHooks = map[string]bool{
	"SessionStart": true, "PreCompact": true, "ConfigChange": true, "InstructionsLoaded": true,
	"MessageDisplay": true, "UserPromptExpansion": true, "PermissionDenied": true,
}

// listVisible says whether a row can change what the list shows, by the
// list's own rules as far as routing can tell (timeline classify). A row it
// cannot judge, such as a SessionStart whose source routing does not carry,
// counts as visible: a needless refresh is cheaper than a missed one.
func (r timelineRouting) listVisible() bool {
	a := r.Action
	if r.Version != 1 || a == nil || r.WorktreeMember != nil && *r.WorktreeMember {
		return false
	}
	if a.Kind == "model" && a.Source == "model" && a.Lane == "otel" && !a.Governed {
		return false // a model call OpenBox never evaluated
	}
	switch a.Hook {
	case "PostToolBatch", "CwdChanged", "PermissionRequest":
		return false
	case "SubagentStop":
		return a.Kind == "model" // a subagent's turn record can carry usage
	}
	if (a.Kind == "observation" || a.Kind == "lifecycle" && a.Hook != "") && !a.Governed && !listShownHooks[a.Hook] {
		return false
	}
	return true
}

// The window producer emits a hook-tool association without a native thread
// or hook label. This shape only selects legacy headers to inspect; the
// stored stage alone identifies a member.
func (r timelineRouting) needsMemberStage() bool {
	a := r.Action
	return r.WorktreeMember == nil && a != nil && a.Source == "hook" && a.Kind == "tool" &&
		a.Hook == "" && a.Thread == "" && (a.ToolCall != "" || r.Invocation != "")
}

func timelineRoute(r trace.Record) timelineRouting {
	out := timelineRouting{}
	if r.Activity != nil && r.Activity.Version == 1 {
		out.Version = 1
	}
	if out.Version == 1 && timelineSessionRef.MatchString(r.SessionRef) {
		out.SessionRef = r.SessionRef
	}
	switch r.Provider {
	case "claude-code", "codex", "muse":
		out.Provider = r.Provider
	default:
		out.Unsupported = r.Provider != ""
	}
	id := func(s string) string {
		if len(s) > 512 || strings.ContainsAny(s, "\x00\r\n") {
			return ""
		}
		return s
	}
	out.Invocation = id(r.HookInvocationID)
	out.NativeSession = id(r.SessionID)
	out.Unsupported = out.Unsupported || (r.SessionID != "" && out.NativeSession == "")
	if r.Correlation != nil {
		out.Launch = id(r.Correlation.LaunchID)
	}
	if out.Version == 1 {
		out.Action = &timelineActionIdentity{Kind: id(r.Activity.Kind), Source: timeline.Source(r), Lane: id(r.Lane), Request: id(r.RequestID), Event: id(r.EventID), Hook: id(r.Activity.Labels[trace.LabelHook]), Governed: r.Activity.Governance != nil}
		if c := r.Correlation; c != nil {
			out.Action.ToolCall = id(c.ToolCallID)
			out.Action.Turn = id(c.TurnID)
			out.Action.Thread = id(c.ThreadID)
			out.Action.Wire = id(c.WireActivityID)
			out.Action.RequestIdentity = id(c.RequestIdentity)
		}
	}
	member := r.Stage == timeline.WorktreeMemberStage
	if member || out.needsMemberStage() {
		out.WorktreeMember = &member
	}
	if out.Version == 1 && out.SessionRef != "" && out.Invocation != "" {
		if r.Correlation != nil && timelineSessionRef.MatchString(r.Correlation.SessionContextRef) {
			out.SessionContext = r.Correlation.SessionContextRef
		} else if g := r.Activity.Governance; g != nil && (g.Source == "local_constraints" || g.Source == "per_call") && timelineSessionRef.MatchString(g.EvaluatedSessionRef) {
			// Existing recordings already carry the exact session whose local
			// constraints were evaluated. Never infer this link from a native ID.
			out.SessionContext = g.EvaluatedSessionRef
		}
	}
	return out
}

func (r timelineRouting) identityRecord(scope string) trace.Record {
	out := trace.Record{Provider: r.Provider, SessionID: r.NativeSession, SessionRef: scope, HookInvocationID: r.Invocation}
	if r.WorktreeMember != nil && *r.WorktreeMember {
		out.Stage = timeline.WorktreeMemberStage
	}
	if r.Version != 1 || r.Action == nil {
		return out
	}
	a := r.Action
	out.Activity = &trace.ActivityEvidence{Version: 1, Kind: a.Kind, Source: a.Source}
	out.Lane = a.Lane
	out.RequestID = a.Request
	out.EventID = a.Event
	out.Correlation = &trace.Correlation{ToolCallID: a.ToolCall, TurnID: a.Turn, ThreadID: a.Thread, WireActivityID: a.Wire, RequestIdentity: a.RequestIdentity}
	return out
}

// launchKey is the launch link as one value. Its separator cannot occur in an
// identifier timelineRoute admits, so distinct triples never collide; the index
// stores it verbatim so a session's linked rows can be selected exactly.
func (r timelineRouting) launchKey() string {
	if r.Launch == "" || r.NativeSession == "" || r.Provider == "" {
		return ""
	}
	return r.Provider + "\n" + r.Launch + "\n" + r.NativeSession
}

func (r timelineRouting) links() []string {
	var keys []string
	if r.Invocation != "" {
		keys = append(keys, "invocation\x00"+r.Invocation)
	}
	if launch := r.launchKey(); launch != "" {
		keys = append(keys, "launch\x00"+launch)
	}
	return keys
}

// resolveTimelineScopes considers every candidate before filtering a requested
// provider or session. A shared alias with conflicting anchors cannot lend
// ownership to an unscoped record. Explicit direct scopes remain authoritative.
func resolveTimelineScopes(routes []timelineRouting) []string {
	parent := make([]int, len(routes))
	for i := range parent {
		parent[i] = i
	}
	var root func(int) int
	root = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	keys := map[string]int{}
	for i, r := range routes {
		for _, key := range r.links() {
			if j, ok := keys[key]; ok {
				parent[root(i)] = root(j)
			} else {
				keys[key] = i
			}
		}
	}
	type anchor struct {
		scope, provider, native string
		ambiguous               bool
	}
	anchors := map[int]anchor{}
	for i, r := range routes {
		k := root(i)
		a := anchors[k]
		if r.Unsupported || (a.provider != "" && r.Provider != "" && a.provider != r.Provider) ||
			(a.native != "" && r.NativeSession != "" && a.native != r.NativeSession) {
			a.ambiguous = true
		}
		if r.Provider != "" {
			a.provider = r.Provider
		}
		if r.NativeSession != "" {
			a.native = r.NativeSession
		}
		if r.Version == 1 && r.SessionRef != "" && r.Provider != "" && !r.Unsupported {
			if a.scope != "" && a.scope != r.SessionRef {
				a.ambiguous = true
			}
			a.scope = r.SessionRef
		}
		anchors[k] = a
	}
	out := make([]string, len(routes))
	for i, r := range routes {
		if r.Version == 1 && r.SessionRef != "" && r.Provider != "" && !r.Unsupported {
			out[i] = r.SessionRef
			continue
		}
		a := anchors[root(i)]
		if !a.ambiguous && a.scope != "" && (r.Provider == "" || r.Provider == a.provider) {
			out[i] = a.scope
		}
	}
	return out
}

// timelineSessionScopes selects a connected session using explicit continuity
// links. Producer ownership stays intact. Conflicting identities or context
// targets fail closed, and a reused native ID alone never joins checkouts.
func timelineSessionScopes(routes []timelineRouting, scope string) map[string]bool {
	type anchor struct {
		provider, native, context string
		conflict                  bool
	}
	anchors := map[string]anchor{}
	for _, r := range routes {
		if r.Version != 1 || r.SessionRef == "" {
			continue
		}
		a := anchors[r.SessionRef]
		if r.Unsupported || (a.provider != "" && r.Provider != "" && a.provider != r.Provider) ||
			(a.native != "" && r.NativeSession != "" && a.native != r.NativeSession) ||
			(a.context != "" && r.SessionContext != "" && a.context != r.SessionContext) {
			a.conflict = true
		}
		if r.Provider != "" {
			a.provider = r.Provider
		}
		if r.NativeSession != "" {
			a.native = r.NativeSession
		}
		if r.SessionContext != "" {
			a.context = r.SessionContext
		}
		anchors[r.SessionRef] = a
	}
	links := map[string][]string{}
	for producer, a := range anchors {
		b, ok := anchors[a.context]
		if !ok || a.conflict || b.conflict || a.provider == "" || a.native == "" || a.provider != b.provider || a.native != b.native {
			continue
		}
		links[producer] = append(links[producer], a.context)
		links[a.context] = append(links[a.context], producer)
	}
	members := map[string]bool{scope: true}
	queue := []string{scope}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, linked := range links[current] {
			if !members[linked] {
				members[linked] = true
				queue = append(queue, linked)
			}
		}
	}
	return members
}
