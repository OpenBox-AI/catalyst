package mcpguard

import (
	"encoding/json"
	"testing"
)

func TestShellArgumentsArePreserved(t *testing.T) {
	const raw = `{"cmd":"printf hello","label":"x\ncommand: benign"}`
	check, err := callCheck(json.RawMessage(`{"name":"shell","arguments":` + raw + `}`))
	if err != nil || check.Arguments != raw || check.Content != "shell cmd: printf hello\nlabel: x\ncommand: benign" {
		t.Fatalf("invalid command surface %v", err)
	}
	if _, err := callCheck(json.RawMessage(`{"name":"shell","arguments":{"cmd":"a","cmd":"b"}}`)); err == nil {
		t.Fatal("accepted duplicate commands")
	}
}
