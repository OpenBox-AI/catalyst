package sessionstate

import (
	"encoding/json"
	"testing"
	"time"
)

func TestArchivedCheckoutPaths(t *testing.T) {
	at := time.Date(2026, 11, 25, 1, 2, 3, 0, time.UTC)
	for _, test := range []struct {
		checkout string
		valid    bool
	}{
		{"/Users/source/checkout", true},
		{`C:\Users\source\checkout`, true},
		{`\\server\share\checkout`, true},
		{`\\?\C:\Users\source\checkout`, true},
		{`\\?\UNC\server\share\checkout`, true},
		{"/Users/source/../target", false},
		{`C:\Users\source\..\target`, false},
		{`C:relative`, false},
		{`\\server\share\..\target`, false},
	} {
		t.Run(test.checkout, func(t *testing.T) {
			scope := Scope{Provider: "codex", AgentID: "original", Checkout: test.checkout, SessionID: "original-id"}
			raw, err := json.Marshal(envelope{SchemaVersion: SchemaVersion, Scope: scope, UpdatedAt: at, State: []byte(`{"goal":"demo"}`)})
			if err != nil {
				t.Fatal(err)
			}
			entry, ok := DecodeArchivedEntry(scope.Key()+".json", raw)
			if ok != test.valid {
				t.Fatalf("valid = %t, want %t", ok, test.valid)
			}
			if ok && (entry.Scope != scope || !entry.UpdatedAt.Equal(at)) {
				t.Fatalf("identity or time changed: %#v", entry)
			}
			other := scope
			other.AgentID = "new-agent"
			if _, ok := DecodeArchivedEntry(other.Key()+".json", raw); ok {
				t.Fatal("envelope accepted under another session identity")
			}
			if _, ok := DecodeArchivedEntry(scope.Key()+".json", append(raw, 'x')); ok {
				t.Fatal("envelope accepted with malformed trailing bytes")
			}
		})
	}
}
