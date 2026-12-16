package gatewayemit

// Shape is the wire shape of a model completion request body: which parser
// reads it.
type Shape string

// Request shapes.
const (
	// ShapeMessages is Anthropic Messages (system, tools[], messages[]).
	ShapeMessages Shape = "messages"
	// ShapeResponses is OpenAI Responses (instructions, tools[], input).
	ShapeResponses Shape = "responses"
	// ShapeOther is any other request; its body is read only as a window.
	ShapeOther Shape = "other"
)

// RequestShape names the parser for a request to path on host. Only the
// completion paths classifyPath already recognises have a shape: Messages at
// /v1/messages on any host, Responses at /v1/responses on any host and at
// Codex's ChatGPT-sign-in path on chatgpt.com. Chat Completions, probes and
// everything else are ShapeOther.
func RequestShape(host, path string) Shape {
	p := requestPath(path)
	switch {
	case p == pathMessages:
		return ShapeMessages
	case p == pathResponses:
		return ShapeResponses
	case p == pathChatGPTCodexReply && isChatGPTHost(host):
		return ShapeResponses
	}
	return ShapeOther
}
