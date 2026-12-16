package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const restoredMetadataFixture = `{"id":"0123456789abcdef0123456789abcdef","createdAt":"2026-11-25T00:00:00Z","sourceVersion":"fixture","retentionDays":7,"sessions":0}`

func writeReconnectTestFile(t *testing.T, home, name, data string) {
	t.Helper()
	path := filepath.Join(home, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTransferReconnectCapturesOnlyExplicitProviderChoices(t *testing.T) {
	home := t.TempDir()
	dest := isolateHomeUnbound(t)
	override := filepath.Join(t.TempDir(), "dev.json")
	if err := os.WriteFile(override, []byte(`{"content_capture":true,"finops":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBOX_CONFIG", override)
	t.Setenv("OPENBOX_CONTENT_CAPTURE", "true")
	writeReconnectTestFile(t, home, "dev.json", `{"mode":"standalone","content_capture":true,"finops":true}`)
	writeReconnectTestFile(t, home, "claude-code/dev.json", `{
		"agent_id":"source-id",
		"content_capture":false,
		"local_constraints":{"action":"block"}
	}`)
	writeReconnectTestFile(t, home, "codex/dev.json", `{"finops":true,"local_constraints":{"enabled":false}}`)
	writeReconnectTestFile(t, home, "muse/dev.json", `{"local_constraints":{}}`)
	writeReconnectTestFile(t, home, "unknown-tool/dev.json", `{"content_capture":true}`)

	capture := transferCapture{files: make(map[string]string)}
	if err := capture.copySetup(home, dest, ""); err != nil {
		t.Fatal(err)
	}
	setup, err := readPortableTransferSetup(dest)
	if err != nil || setup.Mode != "standalone" || setup.ContentCapture != nil || setup.FinOps != nil {
		t.Fatalf("unexpected portable setup: %+v, %v", setup, err)
	}
	writeReconnectTestFile(t, dest, "desktop-transfer.json", restoredMetadataFixture)
	writeReconnectTestFile(t, dest, "claude-code/dev.json", `{"content_capture":true}`)
	choices, err := restoredSetupChoices(dest)
	if err != nil {
		t.Fatal(err)
	}
	want := []configChangeRequest{
		{Provider: "claude-code", Changes: map[string]json.RawMessage{
			"content_capture": json.RawMessage(`false`), "local_constraints.action": json.RawMessage(`"block"`),
		}},
		{Provider: "codex", Changes: map[string]json.RawMessage{
			"finops": json.RawMessage(`true`), "local_constraints.enabled": json.RawMessage(`false`),
		}},
	}
	if !reflect.DeepEqual(choices, want) {
		t.Fatalf("choices = %+v, want %+v", choices, want)
	}
	code, raw := transferTestCLI(t, nil, "recover")
	var recovery transferRecovery
	if code != exitOK || decodeTransferJSON([]byte(raw), &recovery) != nil || !recovery.HistoryAvailable ||
		recovery.SetupChoicesUnavailable || !reflect.DeepEqual(recovery.SetupChoices, want) {
		t.Fatalf("recover = (%d)%s, want %+v", code, raw, want)
	}
	saved, err := os.ReadFile(filepath.Join(dest, "claude-code", "dev.json"))
	if err != nil || string(saved) != `{"content_capture":true}` {
		t.Fatalf("destination configuration changed: %s, %v", saved, err)
	}
}

func TestTransferReconnectDiscardsUnscopedChoices(t *testing.T) {
	home := t.TempDir()
	writeReconnectTestFile(t, home, "desktop-transfer.json", restoredMetadataFixture)
	writeReconnectTestFile(t, home, "transfer-setup.json", `{
		"mode":"cloud","organization":"source-org","contentCapture":true,"finops":false,
		"localConstraints":{"enabled":false}
	}`)
	choices, err := restoredSetupChoices(home)
	if err != nil || len(choices) != 0 {
		t.Fatalf("choices = %+v, err = %v", choices, err)
	}
}

func TestTransferReconnectRejectsInvalidProviderChoices(t *testing.T) {
	for _, data := range []string{
		`{"providers":[{"provider":"unknown-tool","contentCapture":true}]}`,
		`{"providers":[{"provider":"codex","finops":true},{"provider":"codex","finops":false}]}`,
		`{"providers":[{"provider":"codex","localConstraints":{"action":"allow"}}]}`,
		`{"providers":[{"provider":"codex","localConstraints":{"unknown":true}}]}`,
		`{"providers":[{"provider":"codex","agent_id":"source-id","contentCapture":true}]}`,
	} {
		home := t.TempDir()
		writeReconnectTestFile(t, home, "desktop-transfer.json", restoredMetadataFixture)
		writeReconnectTestFile(t, home, "transfer-setup.json", data)
		if got, err := restoredSetupChoices(home); err == nil || len(got) != 0 {
			t.Fatalf("invalid data %s produced choices %+v and error %v", data, got, err)
		}
	}
}
