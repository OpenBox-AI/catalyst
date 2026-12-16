package client

// EventProvenance contains only producer-established structural identity.
// It is not part of the remote event or signing contract.
type EventProvenance struct {
	Version          int    `json:"version"`
	Provider         string `json:"provider"`
	SessionID        string `json:"session_id"`
	SessionRef       string `json:"session_ref"`
	HookInvocationID string `json:"hook_invocation_id,omitempty"`
	EventID          string `json:"event_id"`
	WireActivityID   string `json:"wire_activity_id,omitempty"`
	Kind             string `json:"kind"`
	Source           string `json:"source"`
	Tool             string `json:"tool,omitempty"`
	RequestID        string `json:"request_id,omitempty"`
	ToolCallID       string `json:"tool_call_id,omitempty"`
	TurnID           string `json:"turn_id,omitempty"`
	ThreadID         string `json:"thread_id,omitempty"`
	ParentID         string `json:"parent_id,omitempty"`
	LaunchID         string `json:"launch_id,omitempty"`
	RequestIdentity  string `json:"request_identity,omitempty"`
}
