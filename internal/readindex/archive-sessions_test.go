package readindex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func TestArchivedSessionsSurviveIngestAndLiveCollision(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	source, destination := t.TempDir(), t.TempDir()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	scope := sessionstate.Scope{Provider: "codex", AgentID: "source-agent", Checkout: filepath.Join(source, "removed-checkout"), SessionID: "s"}
	file := scope.Key() + ".json"
	raw := sessionEnvelope(t, scope, now, "archived goal")
	if err := os.WriteFile(filepath.Join(source, file), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.ingestSessionDir("codex", source); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ValidateArchivedSessions(ctx); err == nil {
		t.Fatal("validated a live catalog for import")
	}
	if count, err := db.ArchiveSessions(ctx, "source-backup"); err != nil || count != 1 {
		t.Fatalf("archive returned %d: %v", count, err)
	}
	if count, err := db.ArchiveSessions(ctx, "later-backup"); err != nil || count != 1 {
		t.Fatalf("re-export returned %d: %v", count, err)
	}
	if count, err := db.ValidateArchivedSessions(ctx); err != nil || count != 1 {
		t.Fatalf("validation returned %d: %v", count, err)
	}
	if err := os.Remove(filepath.Join(source, file)); err != nil {
		t.Fatal(err)
	}
	assertArchived := func(dir string) {
		t.Helper()
		if err := db.ingestSessionDir("codex", dir); err != nil {
			t.Fatal(err)
		}
		rows, err := db.CurrentSessions("codex", dir)
		if err != nil || len(rows) != 1 || rows[0].BackupID != "source-backup" || rows[0].File != file || string(rows[0].Envelope) != string(raw) {
			t.Fatalf("archived records = %#v, err=%v", rows, err)
		}
	}
	assertArchived(filepath.Join(source, "missing"))
	assertArchived(destination)

	newScope := scope
	newScope.AgentID = "destination-agent"
	newScope.Checkout = filepath.Join(destination, "mapped-checkout")
	newFile := newScope.Key() + ".json"
	if err := os.WriteFile(filepath.Join(destination, newFile), sessionEnvelope(t, newScope, now, "different live identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err := db.CurrentSessions("codex", destination)
	if err != nil || len(rows) != 2 {
		t.Fatalf("different agent and checkout must remain separate: %v %v", rows, err)
	}
	if err := os.Remove(filepath.Join(destination, newFile)); err != nil {
		t.Fatal(err)
	}

	live := sessionEnvelope(t, scope, now, "verified live identity")
	if err := os.WriteFile(filepath.Join(destination, file), live, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.ingestSessionDir("codex", destination); err != nil {
		t.Fatal(err)
	}
	rows, err = db.CurrentSessions("codex", destination)
	if err != nil || len(rows) != 1 || rows[0].BackupID != "" || string(rows[0].Envelope) != string(live) {
		t.Fatalf("verified live identity must win: %v %v", rows, err)
	}
	if err := os.WriteFile(filepath.Join(destination, file), []byte("malformed"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertArchived(destination)

	if due, err := db.ArchivedSessionsBefore(ctx, now.Add(time.Hour)); err != nil || due != 1 {
		t.Fatalf("retention preview = %d: %v", due, err)
	}
	src := Sources{SessionDirs: map[string]string{"codex": destination}, RetentionDays: 1}
	if ran, err := db.Ingest(src, now.AddDate(0, 0, 1)); err != nil || !ran {
		t.Fatalf("first retention pass ran=%t: %v", ran, err)
	}
	if count, err := db.ValidateArchivedSessions(ctx); err != nil || count != 0 {
		t.Fatalf("after retention found %d records: %v", count, err)
	}
}

func sessionEnvelope(t *testing.T, scope sessionstate.Scope, at time.Time, goal string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"schema_version": sessionstate.SchemaVersion,
		"scope":          scope,
		"updated_at":     at,
		"state":          map[string]any{"goal": map[string]any{"text": goal}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestValidateTransferSessionFilesFailsOnCorruptAuthoritativeEnvelope(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dirs := map[string]string{"codex": dir}
	scope := sessionstate.Scope{
		Provider: "codex", AgentID: "source-agent",
		Checkout: filepath.Join(dir, "checkout"), SessionID: "s",
	}
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	file := filepath.Join(dir, scope.Key()+".json")
	if err := os.WriteFile(file, sessionEnvelope(t, scope, at, "retained goal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "legacy-sidecar.json"), []byte("non-envelope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTransferSessionFiles(ctx, dirs); err != nil {
		t.Fatalf("valid session with unrelated sidecar: %v", err)
	}
	if err := os.WriteFile(file, []byte(`{"state":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTransferSessionFiles(ctx, dirs); err == nil {
		t.Fatal("corrupt session envelope was silently skipped")
	}
}
