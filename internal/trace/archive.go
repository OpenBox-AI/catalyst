package trace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const ArchiveBudgetBytes int64 = 1 << 30
const archiveBundleLimit = 16 << 20

// ArchivePayloadBytes reserves space for the scoped envelope and missing-part notes.
const ArchivePayloadBytes = archiveBundleLimit - 8192
const archiveFileLimit = 4096

var ErrArchiveFull = errors.New("preserved evidence storage is full; delete a saved bundle before saving more")
var archiveIDPattern = regexp.MustCompile(`^ar1_[a-f0-9]{64}_[a-f0-9]{48}$`)
var archiveScopePattern = regexp.MustCompile(`^sref1_[a-f0-9]{64}$`)

// ArchivePayload must contain CLI-resolved, already redacted evidence. It is
// never a path or an arbitrary imported file supplied by the desktop.
type ArchivePayload struct {
	SessionRef   string          `json:"session_ref"`
	SourceKind   string          `json:"source_kind"`
	SourceID     string          `json:"source_id"`
	Completeness string          `json:"completeness"`
	Missing      []string        `json:"missing_parts"`
	Data         json.RawMessage `json:"data"`
}
type ArchiveBundle struct {
	SchemaVersion int       `json:"schema_version"`
	ID            string    `json:"id"`
	SavedAt       time.Time `json:"saved_at"`
	ArchivePayload
}
type archiveEnvelope struct {
	Bundle ArchiveBundle `json:"bundle"`
	Digest string        `json:"sha256"`
}
type ArchiveItem struct {
	ID           string    `json:"id"`
	SessionRef   string    `json:"session_ref"`
	SourceKind   string    `json:"source_kind"`
	SourceID     string    `json:"source_id"`
	SavedAt      time.Time `json:"saved_at"`
	Completeness string    `json:"completeness"`
	Bytes        int64     `json:"bytes"`
}
type ArchiveUnavailable struct {
	ID     string `json:"id"`
	Bytes  int64  `json:"bytes"`
	Reason string `json:"reason"`
}
type ArchiveList struct {
	Unavailable []ArchiveUnavailable `json:"unavailable"`
	Items       []ArchiveItem        `json:"items"`
	UsedBytes   int64                `json:"used_bytes"`
	BudgetBytes int64                `json:"budget_bytes"`
}
type Archive struct {
	Dir         string
	BudgetBytes int64
}

func (a Archive) budget() int64 {
	if a.BudgetBytes > 0 && a.BudgetBytes < ArchiveBudgetBytes {
		return a.BudgetBytes
	}
	return ArchiveBudgetBytes
}
func validArchivePayload(p ArchivePayload) bool {
	if !archiveScopePattern.MatchString(p.SessionRef) || (p.SourceKind != "test_run" && p.SourceKind != "activity" && p.SourceKind != "finding") || p.SourceID == "" || len(p.SourceID) > 256 || strings.ContainsAny(p.SourceID, "\x00\r\n") {
		return false
	}
	if p.Completeness != "complete" && p.Completeness != "partial" && p.Completeness != "unavailable" {
		return false
	}
	if len(p.Missing) > 128 || len(p.Data) > ArchivePayloadBytes || !json.Valid(p.Data) {
		return false
	}
	for _, s := range p.Missing {
		if len(s) > 512 {
			return false
		}
	}
	return p.Completeness != "complete" || len(p.Missing) == 0
}
func (a Archive) checkDir(create bool) error {
	if !filepath.IsAbs(a.Dir) || filepath.Clean(a.Dir) != a.Dir {
		return errors.New("archive needs an absolute owned directory")
	}
	st, err := os.Lstat(a.Dir)
	if errors.Is(err, os.ErrNotExist) && create {
		if err = os.MkdirAll(a.Dir, 0700); err != nil {
			return err
		}
		st, err = os.Lstat(a.Dir)
	}
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("archive directory is not a real directory")
	}
	return nil
}
func (a Archive) lock(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.checkDir(true); err != nil {
		return nil, err
	}
	l := flock.New(filepath.Join(a.Dir, ".archive.lock"))
	ok, err := l.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("archive is busy")
	}
	return func() { _ = l.Unlock() }, nil
}
func (a Archive) files() ([]os.DirEntry, int64, error) {
	f, err := os.Open(a.Dir)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	entries, err := f.ReadDir(archiveFileLimit + 1)
	if err != nil && err != io.EOF {
		return nil, 0, err
	}
	if len(entries) > archiveFileLimit {
		return nil, 0, ErrArchiveFull
	}
	var used int64
	for _, e := range entries {
		if e.Name() == ".archive.lock" {
			continue
		}
		st, err := e.Info()
		if err != nil {
			return nil, 0, err
		}
		if !st.Mode().IsRegular() {
			return nil, 0, errors.New("unexpected archive entry")
		}
		used += st.Size()
	}
	return entries, used, nil
}
func (a Archive) Save(ctx context.Context, scope string, p ArchivePayload) (ArchiveBundle, error) {
	var zero ArchiveBundle
	if !validArchivePayload(p) || p.SessionRef != scope {
		return zero, errors.New("invalid or mismatched evidence scope")
	}
	unlock, err := a.lock(ctx)
	if err != nil {
		return zero, err
	}
	defer unlock()
	if err := a.cleanStages(); err != nil {
		return zero, err
	}
	entries, used, err := a.files()
	if err != nil {
		return zero, err
	}
	if len(entries) >= archiveFileLimit-1 {
		return zero, ErrArchiveFull
	}
	var nonce [24]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return zero, err
	}
	b := ArchiveBundle{SchemaVersion: 1, ID: "ar1_" + strings.TrimPrefix(scope, "sref1_") + "_" + hex.EncodeToString(nonce[:]), SavedAt: time.Now().UTC(), ArchivePayload: p}
	data, err := json.Marshal(b)
	if err != nil {
		return zero, err
	}
	sum := sha256.Sum256(data)
	encoded, err := json.Marshal(archiveEnvelope{Bundle: b, Digest: hex.EncodeToString(sum[:])})
	if err != nil {
		return zero, err
	}
	if len(encoded) > archiveBundleLimit || used+int64(len(encoded)) > a.budget() {
		return zero, ErrArchiveFull
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	tmp, err := os.CreateTemp(a.Dir, ".save-*")
	if err != nil {
		return zero, err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err = tmp.Write(encoded); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return zero, err
	}
	if closeErr != nil {
		return zero, closeErr
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	if err = os.Rename(name, filepath.Join(a.Dir, b.ID+".json")); err != nil {
		return zero, err
	}
	if err = syncArchiveDir(a.Dir); err != nil {
		return zero, err
	}
	return b, nil
}
func syncArchiveDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func (a Archive) Read(scope, id string) (ArchiveBundle, error) {
	if !archiveScopePattern.MatchString(scope) {
		return ArchiveBundle{}, errors.New("invalid evidence scope")
	}
	return a.read(scope, id)
}
func (a Archive) read(scope, id string) (ArchiveBundle, error) {
	var zero ArchiveBundle
	if !archiveIDPattern.MatchString(id) || (scope != "" && (!archiveScopePattern.MatchString(scope) || archiveScope(id) != scope)) {
		return zero, errors.New("invalid preserved evidence identity")
	}
	if err := a.checkDir(false); err != nil {
		return zero, err
	}
	path := filepath.Join(a.Dir, id+".json")
	st, err := os.Lstat(path)
	if err != nil {
		return zero, err
	}
	if !st.Mode().IsRegular() || st.Size() > archiveBundleLimit {
		return zero, errors.New("invalid saved bundle")
	}
	f, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, archiveBundleLimit+1))
	if err != nil {
		return zero, err
	}
	if len(raw) > archiveBundleLimit {
		return zero, errors.New("saved bundle too large")
	}
	var e archiveEnvelope
	if err = json.Unmarshal(raw, &e); err != nil {
		return zero, err
	}
	data, err := json.Marshal(e.Bundle)
	if err != nil {
		return zero, err
	}
	sum := sha256.Sum256(data)
	if e.Digest != hex.EncodeToString(sum[:]) || e.Bundle.SchemaVersion != 1 || e.Bundle.ID != id || e.Bundle.SessionRef != archiveScope(id) || (scope != "" && e.Bundle.SessionRef != scope) || e.Bundle.SavedAt.IsZero() || !validArchivePayload(e.Bundle.ArchivePayload) {
		return zero, errors.New("saved evidence is corrupt, unsupported or belongs to another session")
	}
	return e.Bundle, nil
}
func (a Archive) List(scope string) (ArchiveList, error) {
	result := ArchiveList{Items: []ArchiveItem{}, Unavailable: []ArchiveUnavailable{}, BudgetBytes: a.budget()}
	if scope != "" && !archiveScopePattern.MatchString(scope) {
		return result, errors.New("invalid evidence scope")
	}
	if err := a.checkDir(false); errors.Is(err, os.ErrNotExist) {
		return result, nil
	} else if err != nil {
		return result, err
	}
	entries, used, err := a.files()
	if err != nil {
		return result, err
	}
	result.UsedBytes = used
	deadline := time.Now().Add(5 * time.Second)
	for _, e := range entries {
		if time.Now().After(deadline) {
			return result, errors.New("archive listing exceeded time budget")
		}
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if archiveScope(id) == "" || (scope != "" && archiveScope(id) != scope) {
			continue
		}
		b, err := a.read(scope, id)
		if err != nil {
			st, e := e.Info()
			if e != nil {
				return result, e
			}
			result.Unavailable = append(result.Unavailable, ArchiveUnavailable{ID: id, Bytes: st.Size(), Reason: "Saved bundle is unreadable or unsupported."})
			continue
		}
		if scope != "" && b.SessionRef != scope {
			continue
		}
		st, err := e.Info()
		if err != nil {
			return result, err
		}
		result.Items = append(result.Items, ArchiveItem{ID: b.ID, SessionRef: b.SessionRef, SourceKind: b.SourceKind, SourceID: b.SourceID, SavedAt: b.SavedAt, Completeness: b.Completeness, Bytes: st.Size()})
	}
	return result, nil
}
func (a Archive) Delete(ctx context.Context, scope, id string) error {
	unlock, err := a.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if !archiveScopePattern.MatchString(scope) || archiveScope(id) != scope {
		return errors.New("invalid or mismatched saved evidence identity")
	}
	st, err := os.Lstat(filepath.Join(a.Dir, id+".json"))
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("invalid saved evidence file")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Remove(filepath.Join(a.Dir, id+".json")); err != nil {
		return err
	}
	return syncArchiveDir(a.Dir)
}

// PreserveTrace resolves and copies selected trace evidence while rotation is
// excluded. The resolver validates snapshot identity and redacts before returning.
// The bundle owns its bytes before the lock is released; no trace path is saved.
func (a Archive) PreserveTrace(ctx context.Context, traceDir, scope string, resolve func(context.Context) (ArchivePayload, error)) (ArchiveBundle, error) {
	var zero ArchiveBundle
	if !archiveScopePattern.MatchString(scope) || !filepath.IsAbs(traceDir) {
		return zero, errors.New("invalid trace preservation scope")
	}
	st, err := os.Lstat(traceDir)
	if err != nil {
		return zero, err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return zero, errors.New("invalid trace directory")
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	lock := flock.New(filepath.Join(traceDir, ".rotate.lock"))
	ok, err := lock.TryLockContext(bounded, 5*time.Millisecond)
	if err != nil {
		return zero, err
	}
	if !ok {
		return zero, errors.New("trace rotation is busy")
	}
	defer lock.Unlock()
	if err = bounded.Err(); err != nil {
		return zero, err
	}
	p, err := resolve(bounded)
	if err != nil {
		return zero, err
	}
	return a.Save(bounded, scope, p)
}

// The published filename retains scope independently of readable bundle contents.
// Digests and names are not a same-user tamper-resistance guarantee.
func archiveScope(id string) string {
	if !archiveIDPattern.MatchString(id) {
		return ""
	}
	return "sref1_" + id[4:68]
}
func (a Archive) cleanStages() error {
	f, err := os.Open(a.Dir)
	if err != nil {
		return err
	}
	defer f.Close()
	entries, err := f.ReadDir(archiveFileLimit + 1)
	if err != nil && err != io.EOF {
		return err
	}
	if len(entries) > archiveFileLimit {
		return ErrArchiveFull
	}
	pattern := regexp.MustCompile(`^\.save-[0-9]+$`)
	for _, entry := range entries {
		if !pattern.MatchString(entry.Name()) {
			continue
		}
		st, err := entry.Info()
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return errors.New("unexpected staging entry")
		}
		if err := os.Remove(filepath.Join(a.Dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
