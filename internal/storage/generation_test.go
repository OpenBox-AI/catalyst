//go:build darwin || linux

package storage

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestStorageGenerationGuardsResume(t *testing.T) {
	f := newFixture(t)
	s := f.store
	old := f.ledger()
	if _, _, err := s.Begin(prov, sid, f.repo, f.repo); err != nil {
		t.Fatal(err)
	}
	current := f.ledger()
	if current.Generation <= old.Generation {
		t.Fatal("stale generation")
	}
	mustWrite(t, filepath.Join(current.ScratchDir, "payload"), "saved")
	now := current.LastSeen.Add(time.Hour)
	s.Now = func() time.Time { return now }
	if _, err := s.CollectGeneration(prov, sid, old.Generation); err != nil {
		t.Fatal(err)
	}
	if f.ledger().EndedAt != nil {
		t.Fatal("stale dispatch ended resumed session")
	}
	for range 2 {
		now = now.Add(time.Minute)
		if _, err := s.CollectGeneration(prov, sid, current.Generation); err != nil {
			t.Fatal(err)
		}
	}
	got := f.ledger()
	if got.EndedAt == nil || !got.EndedAt.Equal(now.Add(-time.Minute)) || !got.LastSeen.Equal(current.LastSeen) || got.Collected != nil {
		t.Fatalf("wrong timestamps %+v", got)
	}
	requirePayload(t, current.ScratchDir)
}

func TestStorageLedgerUpgrade(t *testing.T) {
	f := newFixture(t)
	s := f.store
	path := s.ledgerPath(Key(prov, sid))
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	original := read(path)
	var old struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(original, &old) == nil {
		t.Fatal("legacy reader accepted protected ledger")
	}
	legacy := bytes.Replace(original, []byte(`"version":"2"`), []byte(`"version":1`), 1)
	mustWrite(t, path, string(legacy))
	if _, _, err := s.Begin(prov, sid, f.repo, f.repo); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(legacy, read(path+".v1")) || f.ledger().Version != ledgerVersion {
		t.Fatal("failed to back up before migration")
	}
	future := bytes.Replace(original, []byte(`"version":"2"`), []byte(`"version":"3"`), 1)
	mustWrite(t, path, string(future))
	if _, _, err := s.Begin(prov, sid, f.repo, f.repo); err == nil || !bytes.Equal(read(path), future) {
		t.Fatal("future ledger modified")
	}
}

func TestStorageWriterWhileWaitingForApproval(t *testing.T) {
	f := newFixture(t)
	w := f.startWriter()
	// A child waits on stdin while the conversation is quiet.
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `read -r answer && printf '%s' "$answer" > payload`)
	cmd.Dir = w.Dir
	pipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	defer func() {
		if cmd.ProcessState == nil {
			pipe.Close()
			_ = cmd.Wait()
		}
	}()
	f.expireTrash()
	if f.ledger().Operations[0].State != "writing" {
		t.Fatal("idle child was released")
	}
	if _, err = pipe.Write([]byte("saved\n")); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err = w.Close([]string{"payload"}); err != nil {
		t.Fatal(err)
	}
	requirePayload(t, w.Dir)
}
