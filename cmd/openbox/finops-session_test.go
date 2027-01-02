package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func TestFinopsCanonicalSessionManualWorkAndUnavailableSelector(t *testing.T) {
	home := isolateHome(t)
	scope := goalScope(t, "same-native", t.TempDir())
	if _, err := constraints.Update(scope, func(s *constraints.State) error { s.PromptRevision = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	ref := "sref1_" + scope.Key()
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	call := func(verb string, input any, want int) map[string]any {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		a, out, _ := testApp(nil)
		a.stdin = strings.NewReader(string(raw))
		flag := "--query-stdin"
		if verb == "mutate" || verb == "settings" {
			flag = "--request-stdin"
		}
		code := a.run([]string{"finops", verb, flag, "--json"})
		if code != want {
			t.Fatalf("exit=%d want=%d body=%s", code, want, out.String())
		}
		var doc map[string]any
		if err = json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	call("mutate", map[string]any{"operation_id": "manual-session-work", "epoch": status.Epoch, "expected_revision": status.Revision, "session_ref": ref, "action": "create", "title": "Investigate usage"}, exitOK)
	doc := call("items", finops.Query{SessionRef: ref}, exitOK)
	data := doc["data"].(map[string]any)
	if data["total"] != float64(1) || data["project"] == "" {
		t.Fatalf("missing scoped work: %+v", data)
	}
	call("items", finops.Query{SessionRef: ref, SessionID: scope.SessionID}, exitUsage)
	unknown := call("items", finops.Query{SessionRef: "sref1_" + strings.Repeat("0", 64)}, exitError)
	if unknown["code"] != "session_unavailable" {
		t.Fatalf("wrong missing session response: %+v", unknown)
	}
}

func TestFinopsStorageOperationsRejectCombinedSettings(t *testing.T) {
	for _, input := range []string{`{"upgrade_storage":true,"clear":true}`, `{"upgrade_storage":true,"enabled":true}`, `{"upgrade_storage":true,"restore_storage":true}`, `{"restore_storage":true,"retention_days":7}`} {
		a, out, _ := testApp(nil)
		a.stdin = strings.NewReader(input)
		if code := a.run([]string{"finops", "settings", "--request-stdin", "--json"}); code != exitUsage {
			t.Fatalf("combined request accepted: %d %s", code, out.String())
		}
	}
}

func TestFinopsCollectionContinuesAfterUnresolvableLegacyCheckout(t *testing.T) {
	home := isolateHome(t)
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	status, err := store.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: initial.Epoch, ExpectedRevision: initial.Revision, Enabled: &yes})
	if err != nil {
		t.Fatal(err)
	}
	requests := []finops.CollectionRequest{
		{ID: "legacy", Epoch: status.Epoch, Kind: "source", Provider: "codex", SessionID: "reused", Checkout: filepath.Join(t.TempDir(), "removed"), Size: -1, ObservedAt: time.Now()},
		{ID: "canonical", Epoch: status.Epoch, Kind: "source", Provider: "codex", SessionID: "reused", SessionRef: "sref1_" + strings.Repeat("a", 64), Checkout: t.TempDir(), Size: -1, ObservedAt: time.Now()},
	}
	for _, req := range requests {
		if err = store.EnqueueCollection(req); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := store.PendingCollections(status.Epoch, 128)
	if err != nil {
		t.Fatal(err)
	}
	processed := []string{}
	_, err = processFinopsCollections(context.Background(), store, status.Epoch, pending, func(_ context.Context, req finops.CollectionRequest) error {
		processed = append(processed, req.ID)
		return nil
	})
	if err != nil || len(processed) != 1 || processed[0] != "canonical" {
		t.Fatalf("processed=%v err=%v", processed, err)
	}
	remaining, err := store.PendingCollections(status.Epoch, 128)
	if err != nil || len(remaining) != 1 || remaining[0].ID != "legacy" {
		t.Fatalf("remaining=%+v err=%v", remaining, err)
	}
}

// A chat's folders share one position in its file, so an event that failed in
// one folder holds back the other for a while. Other chats go on.
func TestFinopsFailedEventHoldsBackTheChatsOtherFolder(t *testing.T) {
	home := isolateHome(t)
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Ensure(); err != nil {
		t.Fatal(err)
	}
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	a, b := t.TempDir(), t.TempDir()
	run := func(checkout string, at time.Time) []string {
		request := func(id, session, ref, checkout string) finops.CollectionRequest {
			return finops.CollectionRequest{ID: id, Epoch: status.Epoch, Kind: "source", Provider: "codex", SessionID: session, SessionRef: "sref1_" + strings.Repeat(ref, 64), Checkout: checkout, Size: -1, ObservedAt: at}
		}
		var done []string
		requests := []finops.CollectionRequest{request("a", "chat", "a", checkout), request("b", "chat", "b", b), request("other", "other", "c", b)}
		for _, req := range requests {
			if err := store.EnqueueCollection(req); err != nil {
				t.Fatal(err)
			}
		}
		_, err := processFinopsCollections(context.Background(), store, status.Epoch, requests, func(_ context.Context, req finops.CollectionRequest) error {
			if req.ID == "a" {
				return errors.New("busy")
			}
			done = append(done, req.ID)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	now := time.Now()
	for _, tc := range []struct {
		name, checkout string
		at             time.Time
		want           string
	}{
		{"just now", a, now, "other"},
		{"long ago", a, now.Add(-finopsFolderWait), "b other"},
		{"folder removed", filepath.Join(a, "gone"), now, "b other"},
	} {
		if got := strings.Join(run(tc.checkout, tc.at), " "); got != tc.want {
			t.Errorf("%s: ran %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A collection backlog longer than one processing read blocks only the
// sessions it belongs to: every other session is still classified, and
// journal order holds for the blocked ones.
func TestFinopsBacklogBlocksOnlyItsOwnSessions(t *testing.T) {
	home := isolateHome(t)
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	status, err := store.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: initial.Epoch, ExpectedRevision: initial.Revision, Enabled: &yes})
	if err != nil {
		t.Fatal(err)
	}
	refA, refB := "sref1_"+strings.Repeat("a", 64), "sref1_"+strings.Repeat("b", 64)
	enqueue := func(req finops.CollectionRequest) {
		t.Helper()
		req.Epoch, req.Kind, req.Size, req.ObservedAt = status.Epoch, "source", -1, time.Now()
		if err := store.EnqueueCollection(req); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 200 {
		enqueue(finops.CollectionRequest{ID: "a-" + strconv.Itoa(1000+i), Provider: "claude-code", SessionID: "native-a", SessionRef: refA, Checkout: t.TempDir()})
	}
	enqueue(finops.CollectionRequest{ID: "b-last", Provider: "claude-code", SessionID: "native-b", SessionRef: refB, Checkout: t.TempDir()})
	removed := filepath.Join(t.TempDir(), "removed")
	enqueue(finops.CollectionRequest{ID: "legacy-1", Provider: "codex", SessionID: "reused", Checkout: removed})
	enqueue(finops.CollectionRequest{ID: "legacy-2", Provider: "codex", SessionID: "reused", Checkout: removed})
	remaining, err := store.PendingCollections(status.Epoch, finops.MaxPendingCollections)
	if err != nil || len(remaining) != 203 {
		t.Fatalf("remaining %d %v", len(remaining), err)
	}
	if _, err := store.PendingCollections(status.Epoch, finops.MaxPendingCollections+1); err == nil {
		t.Fatal("a read past the queue bound accepted")
	}
	lookups := 0
	legacy := func(provider, native string) ([]string, error) {
		lookups++
		return []string{"legacy-" + provider + "-" + native}, nil
	}
	blocked := map[string]bool{}
	if !blockQueuedSessions(context.Background(), remaining, blocked, legacy) {
		t.Fatal("the queue was not read through")
	}
	if !blocked[refA] || !blocked[refB] || !blocked["legacy-codex-reused"] || lookups != 1 {
		t.Fatalf("blocked=%v lookups=%d", blocked, lookups)
	}
	refC := "sref1_" + strings.Repeat("c", 64)
	if ready := runnableFinopsSessions([]string{refA, refB, refC}, blocked, finopsClassifyPerPass); len(ready) != 1 || ready[0] != refC {
		t.Fatalf("ready %v", ready)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if blockQueuedSessions(done, remaining, map[string]bool{}, legacy) {
		t.Fatal("an expired pass reported the queue read through")
	}
}

func TestFinopsDispatchQuotaCountsOnlyUnblockedSessions(t *testing.T) {
	blocked := map[string]bool{"legacy-a": true, "legacy-b": true, "legacy-c": true, "legacy-d": true}
	sessions := []string{"legacy-a", "legacy-b", "legacy-c", "legacy-d", "canonical-a", "canonical-b", "canonical-c", "canonical-d", "canonical-e"}
	ready := runnableFinopsSessions(sessions, blocked, 4)
	if len(ready) != 4 || ready[0] != "canonical-a" || ready[3] != "canonical-d" {
		t.Fatalf("blocked sessions consumed quota: %v", ready)
	}
}
