package timeline

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxTurnIDs bounds one turns request: a receipt page holds at most 100 units.
const MaxTurnIDs = 100

// TurnPromptRunes is the prompt excerpt length. The list projection's preview
// is already clipped and redacted at capture; this only shortens it further.
const TurnPromptRunes = 120

type TurnPrompt struct {
	State     string `json:"state"`
	Value     string `json:"value,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

type ToolCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// TurnSummary says what happened in one turn, for labelling usage measured
// against the same native turn id. It carries no content the list view lacks.
type TurnSummary struct {
	TurnID      string      `json:"turn_id"`
	StartedAt   time.Time   `json:"started_at,omitzero"`
	Prompt      TurnPrompt  `json:"prompt"`
	Tools       []ToolCount `json:"tools"`
	ActivityIDs []string    `json:"activity_ids"`
}

// Turns summarizes the requested turns from list-only activities, in request
// order. Ids with no retained activity are returned in missing.
func Turns(ctx context.Context, activities []Activity, ids []string) ([]TurnSummary, []string, error) {
	if len(ids) == 0 || len(ids) > MaxTurnIDs {
		return nil, nil, &Error{Code: "invalid_query"}
	}
	wanted := make(map[string]bool, len(ids))
	order := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || len(id) > 512 || strings.ContainsAny(id, "\x00\r\n") || !utf8.ValidString(id) {
			return nil, nil, &Error{Code: "invalid_query"}
		}
		if !wanted[id] {
			wanted[id] = true
			order = append(order, id)
		}
	}
	byTurn := map[string][]Activity{}
	for _, a := range activities {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if wanted[a.Item.TurnID] {
			byTurn[a.Item.TurnID] = append(byTurn[a.Item.TurnID], a)
		}
	}
	turns := []TurnSummary{}
	missing := []string{}
	for _, id := range order {
		group := byTurn[id]
		if len(group) == 0 {
			missing = append(missing, id)
			continue
		}
		turns = append(turns, summarizeTurn(id, group))
	}
	return turns, missing, nil
}

func summarizeTurn(id string, group []Activity) TurnSummary {
	sort.Slice(group, func(i, j int) bool {
		at, bt := activityTime(group[i]), activityTime(group[j])
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		return group[i].Item.ID < group[j].Item.ID
	})
	out := TurnSummary{TurnID: id, StartedAt: activityTime(group[0]), Prompt: TurnPrompt{State: "not_recorded"}, Tools: []ToolCount{}, ActivityIDs: make([]string, 0, len(group))}
	tools := map[string]int{}
	promptSeen := false
	for _, a := range group {
		out.ActivityIDs = append(out.ActivityIDs, a.Item.ID)
		switch a.Item.Kind {
		case "tool":
			name := a.tool
			if name == "" {
				name = "Tool"
			}
			if tools[name] == 0 {
				out.Tools = append(out.Tools, ToolCount{Name: name})
			}
			tools[name]++
		case "prompt":
			if promptSeen {
				continue
			}
			promptSeen = true
			out.Prompt = turnPrompt(a)
		}
	}
	for i := range out.Tools {
		out.Tools[i].Count = tools[out.Tools[i].Name]
	}
	// Most-used first; ties keep first-seen order so the list is stable.
	sort.SliceStable(out.Tools, func(i, j int) bool { return out.Tools[i].Count > out.Tools[j].Count })
	return out
}

func turnPrompt(a Activity) TurnPrompt {
	availability, ok := a.Item.ContentAvailability["prompt"]
	if !ok || availability.State == "" {
		return TurnPrompt{State: "not_recorded"}
	}
	if availability.State != "captured" || a.previewField != "prompt" || a.Item.Preview == "" {
		// A captured field with no readable preview is not shown as captured.
		if availability.State == "captured" {
			return TurnPrompt{State: "unreadable"}
		}
		return TurnPrompt{State: availability.State}
	}
	value, truncated := a.Item.Preview, a.Item.PreviewTruncated
	if utf8.RuneCountInString(value) > TurnPromptRunes {
		value, truncated = string([]rune(value)[:TurnPromptRunes]), true
	}
	return TurnPrompt{State: "captured", Value: value, Truncated: truncated}
}
