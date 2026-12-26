package gatewayemit

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type pendingAction struct {
	request   gateway.RequestCapture
	assistant string
	expires   time.Time
}

// NormalizeClaudeRPC keeps only the redacted prompt while waiting for a
// matching assistant update. Neither the RPC ACK nor a history read is a turn.
func (e *Emitter) NormalizeClaudeRPC(c gateway.Captured, rawRequest, rawResponse string) (gateway.Captured, bool) {
	host, path := requestHost(c.HTTPURL), requestPath(c.HTTPURL)
	if c.HTTPMethod != "POST" || c.HTTPStatus != 200 || !sessionkey.IsClaudeRPC(host, path) {
		return gateway.Captured{}, false
	}
	skip := func(reason string) (gateway.Captured, bool) {
		trace.Emit(trace.Record{Provider: claudeCodeName, Stage: trace.StageCapture, Outcome: "skipped", Detail: map[string]any{"reason": "claude_rpc_" + reason, "request_bytes": len(rawRequest), "response_bytes": len(rawResponse)}})
		return gateway.Captured{}, false
	}
	now := e.now()
	if sessionkey.IsClaudeAction(host, path) {
		id, assistant, prompt, ok := sessionkey.ClaudeTurn(rawRequest)
		if !ok || len(prompt) > 128<<10 {
			return skip("invalid_action")
		}
		body, _ := json.Marshal(map[string]string{"prompt": prompt})
		req := gateway.CaptureRequest("POST", c.HTTPURL, http.Header{"User-Agent": {c.RequestHeaders["User-Agent"]}}, string(body), c.StartedAt)
		req.ConversationKey = "chat:claude-ai:" + id
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.pendingClaude == nil {
			e.pendingClaude = make(map[string]pendingAction)
		}
		for key, p := range e.pendingClaude {
			if !now.Before(p.expires) {
				delete(e.pendingClaude, key)
			}
		}
		if len(e.pendingClaude) >= 128 {
			return skip("pending_limit")
		} else {
			e.pendingClaude[id] = pendingAction{req, assistant, now.Add(10 * time.Minute)}
		}
		return gateway.Captured{}, false
	}
	id := sessionkey.ClaudeTimelineID(rawRequest)
	if id == "" {
		return skip("invalid_timeline_request")
	}
	e.mu.Lock()
	p, ok := e.pendingClaude[id]
	e.mu.Unlock()
	if !ok {
		return skip("missing_action")
	}
	if !now.Before(p.expires) {
		return skip("expired_action")
	}
	reply, reason := sessionkey.ClaudeReply(rawResponse, p.assistant)
	if reply == "" {
		return skip(reason)
	}
	e.mu.Lock()
	if e.pendingClaude[id].assistant != p.assistant {
		e.mu.Unlock()
		return skip("superseded_action")
	}
	delete(e.pendingClaude, id)
	e.mu.Unlock()
	body, _ := json.Marshal(map[string]string{"completion": reply})
	out := p.request.Complete(200, nil, string(body), c.EndedAt)
	out.ResponseBytesSeen = len(body)
	return out, true
}
