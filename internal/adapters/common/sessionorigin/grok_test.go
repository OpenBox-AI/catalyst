package sessionorigin

import (
	"encoding/json"
	"testing"
)

// Documentation exercise only. https://docs.grok.com/build/agents-window/hooks
// A subagent instance is not itself a conversation. Only bind its parent
// after a separate provider correlation to that exact child instance.
func grokExample(raw, boundAgent string) Evidence {
	var event struct {
		Name         string `json:"hook_event_name"`
		Conversation string `json:"conversation_id"`
		Agent        string `json:"subagent_id"`
		Parent       string `json:"parent_conversation_id"`
		Background   bool   `json:"is_background_agent"`
	}
	e := Evidence{Identity: Identity{Provider: "example", Profile: "profile", Ref: "session", ID: "child"}}
	if json.Unmarshal([]byte(raw), &event) != nil {
		return e
	}
	switch event.Name {
	case "subagentStart":
		if event.Agent != "" && event.Agent == boundAgent && event.Parent != "" {
			e.Add(Fact{Kind: Child, Parent: event.Parent})
		}
	case "sessionStart":
		if event.Conversation == e.ID && event.Background {
			// Execution mode alone cannot establish who requested a job.
			e.Add(Fact{Kind: Unavailable})
		}
	}
	return e
}

func TestGrokDocumentedExamples(t *testing.T) {
	parent := Evidence{Identity: Identity{Provider: "example", Profile: "profile", Ref: "parent-ref", ID: "parent"}}
	for _, tc := range []struct {
		raw, agent        string
		confirmedInternal bool
		want              string
	}{
		{`{"hook_event_name":"subagentStart","subagent_id":"a","parent_conversation_id":"parent"}`, "a", false, "subagent"},
		{`{"hook_event_name":"subagentStart","subagent_id":"a","parent_conversation_id":"parent"}`, "", false, "unknown"},
		{`{"hook_event_name":"sessionStart","conversation_id":"child","is_background_agent":true}`, "", false, "unknown"},
		{`{"hook_event_name":"sessionStart","conversation_id":"child","is_background_agent":true}`, "", true, "background"},
		{`{"hook_event_name":"sessionStart","conversation_id":"child"}`, "", false, "unknown"},
		{`{"hook_event_name":"sessionEnd","conversation_id":"child","is_background_agent":true}`, "", false, "unknown"},
	} {
		e := grokExample(tc.raw, tc.agent)
		if tc.confirmedInternal {
			e.Add(Fact{Kind: Background})
		}
		r := Resolve([]Evidence{e, parent})[0]
		if r.Origin != tc.want || (tc.want == "subagent" && r.ParentRef != "parent-ref") {
			t.Errorf("%s: %+v", tc.raw, r)
		}
	}
}
