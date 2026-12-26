package gatewayemit

import (
	"net"
	"net/url"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

// PathClass is what a relayed request actually was. Classifying on the HTTP
// method alone files every POST as a completion, token-count probes included,
// and probes are a large share of relayed POSTs. docs/mapping.md §2.
type PathClass int

const (
	// ClassCompletion is a real model completion request.
	ClassCompletion PathClass = iota
	// ClassTokenCount is a probe: the conversation minus the reply, and no usage.
	ClassTokenCount
	// ClassToolTelemetry is the tool reporting on itself. Headerless by design.
	ClassToolTelemetry
	// ClassUnknown is an unrecognized path. Still emitted, never mislabelled.
	ClassUnknown
	// ClassChatCompletion is a consumer chat endpoint: a model call from a
	// consumer chat surface, keyed on its conversation rather than a tool
	// session. ChatGPT additionally requires validated request fields.
	ClassChatCompletion
	// ClassToolService is a tool's own service call on a model host that is
	// not a model call: Muse's key, model list and telemetry upload under
	// /muse-code/ on api.meta.ai. It is passed through and never recorded:
	// no body is kept for it and no event is emitted, whoever's carrier it
	// carries.
	ClassToolService
)

const (
	pathMessages   = "/v1/messages"
	pathCountToken = "/v1/messages/count_tokens"
	prefixToolAPI  = "/api/"

	// Completion paths of the OpenAI wire shapes, valid on any host: Codex's
	// API-key route and the other tools that speak Responses or Chat
	// Completions. Host-independent for the same reason /v1/messages is.
	pathResponses       = "/v1/responses"
	pathChatCompletions = "/v1/chat/completions"

	// Codex's ChatGPT-sign-in completion path. UNVERIFIED: the path is taken
	// from the client's source, not from a captured call. It is honoured on
	// chatgpt.com only, because the path is meaningless on any other host.
	hostChatGPT           = "chatgpt.com"
	pathChatGPTCodexReply = "/backend-api/codex/responses"

	// Muse's own service paths on its model host, measured on Muse 1.4.15:
	// /muse-code/key, /muse-code/models and /muse-code/telemetry/{logs,traces}.
	// Its model calls are POST /v1/responses on the same host. Honoured on
	// api.meta.ai only.
	hostMetaAI        = "api.meta.ai"
	prefixMuseService = "/muse-code/"
)

func (c PathClass) ActivityType() string {
	switch c {
	case ClassTokenCount:
		return client.ActivityTypeTokenCount
	case ClassToolTelemetry, ClassToolService:
		return client.ActivityTypeToolTelemetry
	case ClassUnknown:
		return client.ActivityTypeProviderRequest
	}
	return client.ActivityTypeLLMCompletion
}

// CarriesContent reports whether this class may egress bodies; a probe may not.
func (c PathClass) CarriesContent() bool {
	return c == ClassCompletion || c == ClassUnknown || c == ClassChatCompletion
}

// WarnsOnMissingSession reports whether a headerless request is worth a warning.
func (c PathClass) WarnsOnMissingSession() bool {
	return c != ClassToolTelemetry && c != ClassTokenCount && c != ClassToolService
}

// Emits reports whether this class produces governance events at all. A probe
// is classified so it can never again be miscounted as a turn, and then not
// sent: core drops it unread (isRelayedNonToolActivity), so the row is pure
// egress. Classification and emission are separate points on purpose.
func (c PathClass) Emits() bool { return c != ClassTokenCount && c != ClassToolService }

func (c PathClass) Subject(rawURL string) string {
	switch c {
	case ClassCompletion:
		return "relayed model calls"
	case ClassChatCompletion:
		if sessionkey.IsChatGPTTurn(requestHost(rawURL), requestPath(rawURL)) {
			return "relayed ChatGPT chat completions"
		}
		return "relayed claude.ai chat completions"
	}
	return "a relayed POST to " + requestPath(rawURL)
}

// classifyPath reads the host as well as the path: a relayed call's capture
// URL is absolute (upstream plus request URI), and a bare path -- what the
// gateway lane's body predicate passes -- has no host, which is never a chat
// host.
func classifyPath(rawURL string) PathClass {
	path := requestPath(rawURL)
	if _, ok := sessionkey.ResolveChat(requestHost(rawURL), path); ok || sessionkey.IsClaudeAction(requestHost(rawURL), path) || sessionkey.IsChatGPTTurn(requestHost(rawURL), path) {
		return ClassChatCompletion
	}
	switch {
	case path == pathCountToken:
		return ClassTokenCount
	case path == pathMessages, path == pathResponses, path == pathChatCompletions:
		return ClassCompletion
	case path == pathChatGPTCodexReply && isChatGPTHost(requestHost(rawURL)):
		return ClassCompletion
	case strings.HasPrefix(path, prefixMuseService) && isHost(requestHost(rawURL), hostMetaAI):
		return ClassToolService
	case strings.HasPrefix(path, prefixToolAPI):
		return ClassToolTelemetry
	}
	return ClassUnknown
}

// IsModelCompletion reports whether rawURL is a real model completion request
// of a tool session (not a probe, a chat or the tool's own telemetry): the
// calls this relay actually records.
func IsModelCompletion(rawURL string) bool { return classifyPath(rawURL) == ClassCompletion }

func requestPath(rawURL string) string {
	path := rawURL
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" {
		path = u.Path
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}
	return path
}

// isChatGPTHost matches the ChatGPT host exactly, ignoring case and port.
func isChatGPTHost(host string) bool { return isHost(host, hostChatGPT) }

// isHost matches want exactly, ignoring case and port.
func isHost(host, want string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.EqualFold(host, want)
}

func requestHost(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		return u.Host
	}
	return ""
}

// CapturesBody is the relay-side half of CarriesContent.
func CapturesBody(rawURL string) bool {
	return classifyPath(rawURL).CarriesContent()
}

// CapturesBodyAt is CapturesBody for a request whose host arrives apart from
// its path, as the relay's body predicate sees it (r.Host, r.URL.Path).
func CapturesBodyAt(host, path string) bool {
	return classifyPath((&url.URL{Scheme: "https", Host: host, Path: path}).String()).CarriesContent()
}
