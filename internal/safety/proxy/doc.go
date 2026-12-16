// Package proxy is the Safety check's view of the AI requests the transport
// lane relays: it reads the raw request bytes (never forwarding anything
// differently), parses Anthropic Messages and OpenAI Responses, picks out the
// messages a session has not shown before, digests the tool definitions sent
// to the model into drift facts, records secrets in new messages as watched
// findings, and hands new text, tool results, changed tool definitions and
// reply text to the resident scanner.
//
// Everything it writes stays under the safety directory and carries rule ids
// and keyed fingerprints, never matched text. It never refuses a request:
// the hold behind proxy_secret_enforce is decided and recorded here, and
// rendering it needs a gateway seam that does not exist.
//
// It imports the standard library and the safety store, scanner and secrets
// packages only; the transport lane injects everything else.
package proxy
