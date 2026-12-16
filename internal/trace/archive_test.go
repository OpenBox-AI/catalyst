package trace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/gofrs/flock"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func archiveSample() ArchivePayload {
	return ArchivePayload{SessionRef: "sref1_" + strings.Repeat("a", 64), SourceKind: "test_run", SourceID: "run-1", Completeness: "partial", Missing: []string{"stdout truncated"}, Data: json.RawMessage(`{"result":"failed"}`)}
}
func TestArchivePreservesBytesScopeAndExplicitDeletion(t *testing.T) {
	a := Archive{Dir: filepath.Join(t.TempDir(), "archive")}
	p := archiveSample()
	saved, err := a.Save(context.Background(), p.SessionRef, p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Read(p.SessionRef, saved.ID)
	if err != nil || string(got.Data) != string(p.Data) || got.Completeness != "partial" {
		t.Fatalf("read: %+v %v", got, err)
	}
	if _, err := a.Read("sref1_"+strings.Repeat("b", 64), saved.ID); err == nil {
		t.Fatal("cross-session read")
	}
	if err := a.Delete(context.Background(), "sref1_"+strings.Repeat("b", 64), saved.ID); err == nil {
		t.Fatal("cross-session delete")
	}
	list, err := a.List(p.SessionRef)
	if err != nil || len(list.Items) != 1 || list.UsedBytes <= 0 || list.BudgetBytes != ArchiveBudgetBytes {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := a.Delete(context.Background(), p.SessionRef, saved.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Read(p.SessionRef, saved.ID); err == nil {
		t.Fatal("deleted bundle returned")
	}
}
func TestArchiveBudgetDoesNotEvictAndConcurrentSaveIsAtomic(t *testing.T) {
	a := Archive{Dir: t.TempDir(), BudgetBytes: 1200}
	p := archiveSample()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var saved []string
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := a.Save(context.Background(), p.SessionRef, p)
			if err == nil {
				mu.Lock()
				saved = append(saved, r.ID)
				mu.Unlock()
			} else if !errors.Is(err, ErrArchiveFull) {
				t.Errorf("save: %v", err)
			}
		}()
	}
	wg.Wait()
	if len(saved) == 0 || len(saved) == 8 {
		t.Fatalf("budget winners %d", len(saved))
	}
	for _, id := range saved {
		if _, err := a.Read(p.SessionRef, id); err != nil {
			t.Fatal("evicted", err)
		}
	}
	list, err := a.List(p.SessionRef)
	if err != nil || list.UsedBytes > 1200 {
		t.Fatalf("budget %+v %v", list, err)
	}
}
func TestArchiveCorruptionCancellationAndSymlinks(t *testing.T) {
	a := Archive{Dir: t.TempDir()}
	p := archiveSample()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Save(ctx, p.SessionRef, p); err == nil {
		t.Fatal("cancelled save")
	}
	r, err := a.Save(context.Background(), p.SessionRef, p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.Dir, r.ID+".json")
	b, _ := os.ReadFile(path)
	b = []byte(strings.Replace(string(b), "failed", "passed", 1))
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Read(p.SessionRef, r.ID); err == nil {
		t.Fatal("corrupt digest accepted")
	}
	if _, err := a.Read(p.SessionRef, "../escape"); err == nil {
		t.Fatal("path accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(a.Dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := (Archive{Dir: link}).Save(context.Background(), p.SessionRef, p); err == nil {
		t.Fatal("symlink archive accepted")
	}
}

func TestArchiveTraceCopySurvivesPruningAndHonorsRotationLock(t *testing.T) {
	dir := t.TempDir()
	a := Archive{Dir: t.TempDir()}
	p := archiveSample()
	now := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	w := Writer{Dir: dir, Now: func() time.Time { return now }}
	w.Emit(Record{Stage: StageDecision, SessionRef: p.SessionRef, Summary: "test evidence"})
	lock := flock.New(filepath.Join(dir, ".rotate.lock"))
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	called := false
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	_, err := a.PreserveTrace(ctx, dir, p.SessionRef, func(context.Context) (ArchivePayload, error) { called = true; return p, nil })
	cancel()
	lock.Unlock()
	if err == nil || called {
		t.Fatal("resolved evidence while rotation locked")
	}
	saved, err := a.PreserveTrace(context.Background(), dir, p.SessionRef, func(context.Context) (ArchivePayload, error) {
		records, skipped, err := Read(dir, func(r Record) bool { return r.SessionRef == p.SessionRef })
		if err != nil || skipped != 0 || len(records) != 1 {
			return ArchivePayload{}, errors.New("missing evidence")
		}
		p.Data, err = json.Marshal(records)
		return p, err
	})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * 24 * time.Hour)
	if err := w.Sweep(testRetainDays); err != nil {
		t.Fatal(err)
	}
	records, _, err := Read(dir, nil)
	if err != nil || len(records) != 0 {
		t.Fatal("source not pruned", err)
	}
	got, err := a.Read(p.SessionRef, saved.ID)
	if err != nil || !strings.Contains(string(got.Data), "test evidence") {
		t.Fatal("saved evidence lost", err)
	}
}

func TestArchiveRecoversAbandonedStagesAndCorruptBundles(t *testing.T) {
	a := Archive{Dir: t.TempDir(), BudgetBytes: 1800}
	p := archiveSample()
	saved, err := a.Save(context.Background(), p.SessionRef, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, ".save-12345"), make([]byte, 1800), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Save(context.Background(), p.SessionRef, p); err != nil {
		t.Fatal("abandoned stage prevented save", err)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, saved.ID+".json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := a.List(p.SessionRef)
	if err != nil || len(list.Items) != 1 || len(list.Unavailable) != 1 {
		t.Fatalf("healthy listing lost %+v %v", list, err)
	}
	other, err := a.List("sref1_" + strings.Repeat("b", 64))
	if err != nil || len(other.Items) != 0 || len(other.Unavailable) != 0 {
		t.Fatalf("other scope affected %+v %v", other, err)
	}
	if err := a.Delete(context.Background(), p.SessionRef, saved.ID); err != nil {
		t.Fatal("corrupt bundle cannot be deleted", err)
	}
}
func TestArchiveResolverReceivesCancellation(t *testing.T) {
	a := Archive{Dir: t.TempDir()}
	dir := t.TempDir()
	p := archiveSample()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := a.PreserveTrace(ctx, dir, p.SessionRef, func(ctx context.Context) (ArchivePayload, error) { <-ctx.Done(); return ArchivePayload{}, ctx.Err() })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	lock := flock.New(filepath.Join(dir, ".rotate.lock"))
	ok, err := lock.TryLock()
	if err != nil || !ok {
		t.Fatal("resolver retained rotation lock", err)
	}
	lock.Unlock()
}

func TestArchiveGlobalListSurvivesSessionRemoval(t *testing.T) {
	a := Archive{Dir: t.TempDir()}
	p := archiveSample()
	for _, letter := range []string{"a", "b"} {
		p.SessionRef = "sref1_" + strings.Repeat(letter, 64)
		if _, err := a.Save(context.Background(), p.SessionRef, p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.List("")
	if err != nil || len(got.Items) != 2 {
		t.Fatalf("global listing %+v %v", got, err)
	}
}

func TestArchiveGlobalListRejectsDigestValidScopeMismatch(t *testing.T) {
	a := Archive{Dir: t.TempDir()}
	p := archiveSample()
	saved, err := a.Save(context.Background(), p.SessionRef, p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.Dir, saved.ID+".json")
	raw, _ := os.ReadFile(path)
	var e archiveEnvelope
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	e.Bundle.SessionRef = "sref1_" + strings.Repeat("b", 64)
	data, _ := json.Marshal(e.Bundle)
	sum := sha256.Sum256(data)
	e.Digest = hex.EncodeToString(sum[:])
	raw, _ = json.Marshal(e)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Save(context.Background(), p.SessionRef, p); err != nil {
		t.Fatal(err)
	}
	list, err := a.List("")
	if err != nil || len(list.Items) != 1 || len(list.Unavailable) != 1 {
		t.Fatalf("inconsistent identity accepted %+v %v", list, err)
	}
}
