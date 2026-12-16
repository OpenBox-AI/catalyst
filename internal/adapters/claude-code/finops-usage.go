package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// This projection deliberately has no content or reasoning field. Native
// message identity survives transcript compaction, unlike a turn index.
type finopsTranscriptLine struct {
	Timestamp   string       `json:"timestamp"`
	SessionID   string       `json:"sessionId"`
	CostUSD     *json.Number `json:"costUSD,omitempty"`
	IsSidechain bool         `json:"isSidechain"`
	Message     *struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input      *int64 `json:"input_tokens"`
			Output     *int64 `json:"output_tokens"`
			CacheRead  *int64 `json:"cache_read_input_tokens"`
			CacheWrite *int64 `json:"cache_creation_input_tokens"`
			// CacheSplit is how the cache writes divide between the 5-minute
			// and the 1-hour cache, which are priced differently.
			CacheSplit *struct {
				FiveMinute *int64 `json:"ephemeral_5m_input_tokens"`
				OneHour    *int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
}

func parseFinopsTranscript(sidechain bool) hookflow.FinopsSourceParser {
	return parseFinopsSessionTranscript(sidechain, "")
}

// parseFinopsSessionTranscript also skips a line naming another session:
// Claude Code copies a session's child transcripts into a forked or continued
// session's folder, and a copied call belongs to the session it names.
func parseFinopsSessionTranscript(sidechain bool, session string) hookflow.FinopsSourceParser {
	return func(raw []byte, cursor hookflow.FinopsSourceCursor) ([]finops.Observation, hookflow.FinopsSourceCursor) {
		var observations []finops.Observation
		next := cursor
		for offset := cursor.Offset; offset < int64(len(raw)); {
			end := bytes.IndexByte(raw[offset:], '\n')
			if end < 0 {
				break
			}
			lineEnd := offset + int64(end) + 1
			var line finopsTranscriptLine
			err := json.Unmarshal(raw[offset:lineEnd], &line)
			offset = lineEnd
			next.Offset = lineEnd
			if err != nil || line.IsSidechain != sidechain || line.Message == nil || line.Message.Usage == nil || cursor.Anchor || session != "" && line.SessionID != "" && line.SessionID != session {
				continue
			}
			m := line.Message
			u := m.Usage
			occurred, _ := time.Parse(time.RFC3339Nano, line.Timestamp)
			o := finops.Observation{SourceID: strconv.FormatInt(lineEnd, 10), NativeID: m.ID, TurnID: cursor.TurnID, Granularity: "call", Model: m.Model, SourceTime: occurred, Raw: finops.Tokens{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}, CacheSemantics: "separate", Evidence: "metadata_only", MeasurementRevision: uint64(lineEnd)}
			// The split is kept only when it accounts for every cache write.
			if c := u.CacheSplit; c != nil && c.FiveMinute != nil && c.OneHour != nil && u.CacheWrite != nil && *c.FiveMinute >= 0 && *c.OneHour >= 0 && *c.FiveMinute+*c.OneHour == *u.CacheWrite {
				o.CacheWrite1h = c.OneHour
			}
			if line.CostUSD != nil {
				o.Reported = hookflow.FinopsReportedMoney(string(*line.CostUSD), "USD")
				if o.Reported == nil {
					o.Issues = append(o.Issues, "reported_cost_not_representable")
				}
			}
			if m.ID == "" {
				o.Overlap = "native_identity_unavailable"
				o.Granularity = "observation"
			}
			observations = append(observations, o)
			if len(observations) >= hookflow.FinopsSourceBatch {
				break
			}
		}
		return observations, next
	}
}

func collectFinopsHook(hook HookName, ev *HookEvent, project, run string) hookflow.FinopsCaptureResult {
	switch hook {
	case HookSessionStart, HookSubagentStart, HookUserPromptSubmit, HookStop, HookSubagentStop, HookSessionEnd:
	default:
		return hookflow.FinopsCaptureResult{Outcome: "not_applicable"}
	}
	if (hook == HookSubagentStart || hook == HookSubagentStop) && ev.AgentID == "" {
		return hookflow.FinopsCaptureResult{Outcome: "not_applicable"}
	}
	path := ev.TranscriptPath
	newSession := hook == HookSessionStart && (ev.Source == "startup" || ev.Source == "clear")
	switch hook {
	case HookSubagentStart:
		path = finopsChildStartPath(ev)
		// The collector establishes an empty origin only if this candidate
		// is actually absent. Existing transcripts are anchored on resume.
		newSession = path != ""
	case HookSubagentStop:
		// Never substitute the parent's file when the child path is absent.
		path = ev.AgentTranscriptPath
	}
	return hookflow.CollectFinopsSource(hookflow.FinopsSource{StartTurn: hook == HookUserPromptSubmit, NewSession: newSession, Provider: provider, SessionID: ev.SessionID, RunID: run, AgentID: ev.AgentID, TurnID: ev.PromptID, Checkout: project, Path: path}, parseFinopsTranscript(hook == HookSubagentStop || ev.AgentID != ""))
}

// finopsPathID is a session or agent id that is safe as one path element.
func finopsPathID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func finopsChildStartPath(ev *HookEvent) string {
	if !finopsPathID(ev.SessionID) || !finopsPathID(ev.AgentID) || !filepath.IsAbs(ev.TranscriptPath) || filepath.Base(ev.TranscriptPath) != ev.SessionID+".jsonl" {
		return ""
	}
	// This documented layout is only a start-time candidate. Completion
	// uses the supplied child path; a different path cannot reuse the origin.
	return finopsChildPath(ev.TranscriptPath, ev.AgentID)
}

func finopsChildPath(parent, agentID string) string {
	return filepath.Join(strings.TrimSuffix(parent, ".jsonl"), "subagents", "agent-"+agentID+".jsonl")
}

// FinopsTranscripts finds a session's transcript after the hook that named it
// is gone. The collector's record keeps no path, so it uses Claude Code's
// projects layout: <config>/projects/<launch directory>/<session>.jsonl, a
// subagent's beside it under <session>/subagents. Session ids are unique, so
// the launch directory is looked up rather than derived. A path found here is
// only a candidate: what is read from it must match the recorded call exactly.
type FinopsTranscripts struct {
	configDirs []string
	sessions   map[string]string // session id -> its project directory
}

// NewFinopsTranscripts searches each Claude Code config directory given.
func NewFinopsTranscripts(configDirs ...string) *FinopsTranscripts {
	return &FinopsTranscripts{configDirs: configDirs}
}

// Path is the transcript of sessionID, or of its subagent agentID, or "".
func (t *FinopsTranscripts) Path(sessionID, agentID string) string {
	if !finopsPathID(sessionID) || agentID != "" && !finopsPathID(agentID) {
		return ""
	}
	if t.sessions == nil {
		t.index()
	}
	dir, ok := t.sessions[sessionID]
	if !ok {
		return ""
	}
	parent := filepath.Join(dir, sessionID+".jsonl")
	if agentID == "" {
		return parent
	}
	return finopsChildPath(parent, agentID)
}

// index lists each project directory once. The first config directory, and
// within it the first project directory by name, wins a repeated session id.
func (t *FinopsTranscripts) index() {
	t.sessions = map[string]string{}
	for _, config := range t.configDirs {
		projects := filepath.Join(config, "projects")
		entries, err := os.ReadDir(projects)
		if err != nil {
			continue
		}
		for _, project := range entries {
			if !project.IsDir() {
				continue
			}
			dir := filepath.Join(projects, project.Name())
			files, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, f := range files {
				id, ok := strings.CutSuffix(f.Name(), ".jsonl")
				if !ok || !f.Type().IsRegular() || !finopsPathID(id) {
					continue
				}
				if _, seen := t.sessions[id]; !seen {
					t.sessions[id] = dir
				}
			}
		}
	}
}

// ReadFinopsTranscriptCalls reads every call a transcript reports, through
// the collector's file guards and with the collector's own parser, so a call
// read back carries exactly what collection would have recorded.
func ReadFinopsTranscriptCalls(path string, sidechain bool) ([]finops.Observation, error) {
	raw, _, err := hookflow.ReadFinopsSource(path)
	if err != nil {
		return nil, err
	}
	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	parse := parseFinopsTranscript(sidechain)
	var calls []finops.Observation
	for cursor := (hookflow.FinopsSourceCursor{}); cursor.Offset < int64(len(raw)); {
		batch, next := parse(raw, cursor)
		calls = append(calls, batch...)
		if next.Offset <= cursor.Offset {
			break
		}
		cursor = next
	}
	return calls, nil
}

// ProcessFinopsCollection parses queued native metadata outside the hook.
// A session's own collection outside a turn start also reads its child
// transcripts, which Claude Code writes without always running a child hook.
func ProcessFinopsCollection(ctx context.Context, req finops.CollectionRequest) error {
	if err := hookflow.ProcessFinopsCollection(ctx, req, parseFinopsTranscript(req.AgentID != "")); err != nil {
		return err
	}
	if req.Kind != "source" || req.AgentID != "" || req.StartTurn || req.NewSession || req.Path == "" {
		return nil
	}
	return sweepFinopsChildren(ctx, req)
}

// maxSweptChildren bounds one sweep. The most recently written children are
// read first, so a session past the bound still has its active ones read.
const maxSweptChildren = 256

// sweepFinopsChildren reads every child transcript beside a session's own:
// <session>/subagents/agent-<id>.jsonl, and a workflow's agents under
// <session>/subagents/workflows/<run>/.
func sweepFinopsChildren(ctx context.Context, req finops.CollectionRequest) error {
	if !finopsPathID(req.SessionID) || filepath.Base(req.Path) != req.SessionID+".jsonl" {
		return nil
	}
	dir := filepath.Join(strings.TrimSuffix(req.Path, ".jsonl"), "subagents")
	direct, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	workflows, _ := filepath.Glob(filepath.Join(dir, "workflows", "*", "agent-*.jsonl"))
	type found struct {
		child    hookflow.FinopsChild
		modified time.Time
	}
	var children []found
	for _, path := range append(direct, workflows...) {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "agent-"), ".jsonl")
		info, err := os.Lstat(path)
		if !finopsPathID(id) || err != nil || !info.Mode().IsRegular() {
			continue
		}
		children = append(children, found{hookflow.FinopsChild{AgentID: id, Path: path}, info.ModTime()})
	}
	sort.Slice(children, func(i, j int) bool {
		if !children[i].modified.Equal(children[j].modified) {
			return children[i].modified.After(children[j].modified)
		}
		return children[i].child.Path < children[j].child.Path
	})
	list := make([]hookflow.FinopsChild, 0, min(len(children), maxSweptChildren))
	for _, c := range children[:min(len(children), maxSweptChildren)] {
		list = append(list, c.child)
	}
	return hookflow.ProcessFinopsChildren(ctx, req, list, parseFinopsSessionTranscript(true, req.SessionID))
}
