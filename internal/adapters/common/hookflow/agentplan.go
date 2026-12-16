package hookflow

import (
	"encoding/json"
	"log"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	obdecision "github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// planTools are the names under which a coding agent hands OpenBox its own
// task list: Claude Code's TodoWrite, Codex's update_plan and Muse's
// write_todos (an MCP tool counts by its function name). They name where the
// list is read from; nothing about the call they ride on is trusted or
// skipped because of it.
var planTools = []string{"TodoWrite", "update_plan", "write_todos"}

// planKeys are the fields that hold the list, and taskKeys the fields of one
// item that hold its text.
var (
	planKeys = []string{"todos", "plan", "tasks", "items"}
	taskKeys = []string{"content", "step", "task", "title", "text", "description"}
	// doneStatuses are the item statuses the planning tools use for an item
	// that is no longer being worked on.
	doneStatuses = []string{"completed", "complete", "done", "cancelled", "canceled"}
)

// AgentPlanOf reads the agent's own task list from the input of a planning
// tool call: each task's text, redacted and bounded. It reports false for any
// other tool, or a call with no list.
func AgentPlanOf(tool string, input json.RawMessage) ([]string, bool) {
	tasks, _, ok := agentPlanItems(tool, input)
	return tasks, ok
}

// agentPlanItems is AgentPlanOf, and also the tasks whose status says they
// are finished (each also in tasks).
func agentPlanItems(tool string, input json.RawMessage) (tasks, done []string, ok bool) {
	name := tool
	if _, fn, ok := check.SplitMCP(tool); ok {
		name = fn
	}
	if !slices.Contains(planTools, name) {
		return nil, nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return nil, nil, false
	}
	redactor := obdecision.NewRedactor()
	for _, key := range planKeys {
		var items []json.RawMessage
		if json.Unmarshal(fields[key], &items) != nil {
			continue
		}
		for _, raw := range items {
			text := taskText(raw)
			if text == "" {
				continue
			}
			task := TruncateBytes(RedactText(redactor, oneLine(text)), constraints.MaxPlanTaskBytes)
			tasks = append(tasks, task)
			if taskDone(raw) {
				done = append(done, task)
			}
			if len(tasks) == constraints.MaxPlanTasks {
				break
			}
		}
		return tasks, done, true
	}
	return nil, nil, false
}

// taskDone reports whether one task's status says it is finished.
func taskDone(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for _, key := range []string{"status", "state"} {
		var st string
		if json.Unmarshal(fields[key], &st) == nil && slices.Contains(doneStatuses, strings.ToLower(strings.TrimSpace(st))) {
			return true
		}
	}
	return false
}

// taskText is the text of one task: a string, or an object with a text field.
func taskText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	for _, key := range taskKeys {
		if json.Unmarshal(fields[key], &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// recordAgentPlan keeps the agent's own task list in the session when the
// call is a planning tool's, replacing the last one. A list that has not
// changed writes nothing.
func recordAgentPlan(logger *log.Logger, in PerCallInput) {
	tasks, done, ok := agentPlanItems(in.Tool, in.Input)
	if !ok {
		return
	}
	if _, err := constraints.Update(in.Scope, func(s *constraints.State) error {
		if !slices.Equal(s.AgentPlan, tasks) {
			s.AgentPlan = tasks
		}
		if !slices.Equal(s.AgentPlanDone, done) {
			s.AgentPlanDone = done
		}
		return nil
	}); err != nil {
		logger.Printf("local constraints: record the agent's task list: %v", err)
	}
}
