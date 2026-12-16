package weakening

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// FileName is the generations file of FileStore, in the OpenBox home.
const FileName = "seal-generations.json"

// maxFileSize bounds the generations file.
const maxFileSize = 1 << 20

// lockWait is how long an advance waits for another one to finish. Tests
// shorten it.
var lockWait = 3 * time.Second

// LockPath is the lock file that serializes the advances of the store whose
// generations file is path.
func LockPath(path string) string { return path + ".lock" }

// Lock takes the exclusive lock at path (made 0600 where it is missing) and
// returns the function that releases it. A store holds it around the whole
// read, advance and write of its generations: two processes advancing at
// once (a settings raise and a demotion's lift, say) would otherwise each
// read the state, advance their own key and write it back, and the later
// write would roll the other's step back. A lock that cannot be taken in
// lockWait is an error and the advance does not happen, the stricter
// direction: a step that is not made leaves the generations as they were.
func Lock(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l := flock.New(path, flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	ok, err := l.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil || !ok {
		if err == nil {
			err = errors.New("timed out")
		}
		return nil, fmt.Errorf("the settings seal generations are being changed by another process: %v", err)
	}
	return func() { _ = l.Unlock() }, nil
}

// FileStore keeps the generations in a 0600 file. The agent runs as the
// same account, so it can roll the file back together with a settings file:
// it is the store of a system with no protected one (Linux, which is not a
// product target), and the fallback of a process that installed none. Its
// advances take a lock beside the file so two OpenBox processes do not lose
// one another's step; the lock is a file the same account can delete, hold or
// make unreadable, so it is a courtesy between OpenBox processes and not a
// boundary, and nothing about this store is one. The protected stores (the
// macOS Keychain, the Windows approval service) take no lock of this kind.
type FileStore struct {
	// Path names the file; it is asked each time, so a test's home applies.
	Path func() (string, error)
}

// Read returns the file's generations; none when there is no file.
func (s FileStore) Read() (Doc, error) {
	path, err := s.Path()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Doc{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxFileSize {
		return nil, ErrTooLarge
	}
	return DecodeDoc(raw)
}

// Advance moves keys of scope forward and writes the file.
func (s FileStore) Advance(scope string, keys []string) (Doc, error) {
	path, err := s.Path()
	if err != nil {
		return nil, err
	}
	unlock, err := Lock(LockPath(path))
	if err != nil {
		return nil, err
	}
	defer unlock()
	doc, err := s.Read()
	if err != nil {
		return nil, err
	}
	if err := doc.Advance(scope, keys); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := atomicfile.Write(path, raw, 0o600); err != nil {
		return nil, err
	}
	return doc, nil
}

// DecodeDoc reads a Doc from its JSON and checks its bounds.
func DecodeDoc(raw []byte) (Doc, error) {
	doc := Doc{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("the settings seal generations do not parse: %w", err)
	}
	if doc == nil {
		doc = Doc{}
	}
	if err := doc.Check(); err != nil {
		return nil, err
	}
	return doc, nil
}
