package gatewayemit

import "testing"

func TestRequestShape_Messages(t *testing.T) {
	for _, c := range []struct{ host, path string }{
		{"api.anthropic.com", "/v1/messages"},
		{"api.anthropic.com", "/v1/messages/"},
		{"bedrock.example", "/v1/messages"},
	} {
		if got := RequestShape(c.host, c.path); got != ShapeMessages {
			t.Errorf("RequestShape(%q, %q) = %q, want %q", c.host, c.path, got, ShapeMessages)
		}
	}
}

func TestRequestShape_Responses(t *testing.T) {
	for _, c := range []struct{ host, path string }{
		{"api.openai.com", "/v1/responses"},
		{"chatgpt.com", "/backend-api/codex/responses"},
		{"ChatGPT.com:443", "/backend-api/codex/responses"},
	} {
		if got := RequestShape(c.host, c.path); got != ShapeResponses {
			t.Errorf("RequestShape(%q, %q) = %q, want %q", c.host, c.path, got, ShapeResponses)
		}
	}
}

func TestRequestShape_Other(t *testing.T) {
	for _, c := range []struct{ host, path string }{
		{"api.anthropic.com", "/v1/messages/count_tokens"},
		{"api.openai.com", "/v1/chat/completions"},
		{"api.openai.com", "/backend-api/codex/responses"},
		{"api.anthropic.com", "/api/event_logging/batch"},
		{"api.anthropic.com", "/v1/models"},
		{"", ""},
	} {
		if got := RequestShape(c.host, c.path); got != ShapeOther {
			t.Errorf("RequestShape(%q, %q) = %q, want %q", c.host, c.path, got, ShapeOther)
		}
	}
}
