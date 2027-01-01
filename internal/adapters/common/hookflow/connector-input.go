package hookflow

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// credentialField names an input field whose value is a credential, whatever
// the value looks like.
var credentialField = regexp.MustCompile(`(?i)(pass(word|wd|phrase|code)|secret|credential|authorization|cookie|private[_-]?key|api[_-]?key|access[_-]?key|token$|^(pwd|pin|otp|auth)$)`)

// connectorInput is an MCP call's input as the on-device judge reads it. A
// credential field loses its value, and redact then removes the secrets it
// recognizes anywhere else. It is "" for an input that is empty or unreadable.
func connectorInput(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var input map[string]any
	if dec.Decode(&input) != nil || len(input) == 0 {
		return ""
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(withoutCredentials(input)) != nil {
		return ""
	}
	return redact(strings.TrimSpace(b.String()))
}

func withoutCredentials(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for name, value := range v {
			if credentialField.MatchString(name) {
				v[name] = "[redacted]"
			} else {
				v[name] = withoutCredentials(value)
			}
		}
	case []any:
		for i := range v {
			v[i] = withoutCredentials(v[i])
		}
	}
	return v
}
