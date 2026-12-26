package storage

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

const (
	maxOperations = 64
	maxOutputs    = 32
)

var errOperationProtected = errors.New("storage: operation ownership or contents could not be verified")

// Operation records a trusted producer's private staging directory. Closing
// records a handoff only. Neither an elapsed timeout nor an end event closes it.
type Operation struct {
	Reason     string     `json:"reason,omitempty"`
	Attempts   int        `json:"attempts,omitempty"`
	NextRetry  *time.Time `json:"next_retry,omitempty"`
	ID         string     `json:"id"`
	Generation uint64     `json:"generation"`
	Lifetime   string     `json:"lifetime"`
	State      string     `json:"state"`
	Root       Entry      `json:"root"`
	Outputs    []Entry    `json:"outputs,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// Writer must be kept open until the producer has joined all child processes
// and readers and handed off its outputs. An abandoned writer stays protected.
type Writer struct {
	Dir        string
	store      *Store
	provider   string
	session    string
	id         string
	generation uint64
	mu         sync.Mutex
	lock       *flock.Flock
}

func (s *Store) operationLock(id string) *flock.Flock {
	return flock.New(filepath.Join(s.sessionsDir(), "operation-"+id+".lock"))
}

func (s *Store) operationDir(id string) string {
	return filepath.Join(resolveDir(s.scratchBase()), "operations", id)
}

func operationEntry(path string, id ident, at time.Time) Entry {
	return Entry{
		Path:       path,
		Kind:       id.Kind,
		Dev:        id.Dev,
		Ino:        id.Ino,
		Generation: id.Generation,
		Via:        "producer",
		At:         at,
	}
}

// StartOperation creates fresh staging space. There is deliberately no API
// for adopting an existing directory or deriving ownership from tool text.
func (s *Store) StartOperation(provider, session string) (*Writer, error) {
	if !Supported {
		return nil, ErrUnsupported
	}
	if !s.cleanupOn() {
		return nil, errOperationProtected
	}
	now := s.now()
	id := newID(now)
	dir := s.operationDir(id)
	w := &Writer{
		Dir:      dir,
		store:    s,
		provider: provider,
		session:  session,
		id:       id,
		lock:     s.operationLock(id),
	}
	err := s.updateMaintenance(provider, session, false, func(sess *Session) error {
		if sess == nil ||
			sess.Generation == 0 ||
			sess.EndedAt != nil ||
			sess.Keep ||
			sess.ScratchRestored ||
			len(sess.Operations) >= maxOperations ||
			sess.ScratchDir != filepath.Join(resolveDir(s.scratchBase()), sess.Key) {
			return errOperationProtected
		}
		if err := privateDir(filepath.Dir(dir)); err != nil {
			return err
		}
		if ok, err := w.lock.TryLock(); err != nil || !ok {
			return errOperationProtected
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		root, err := lstatIdent(dir)
		if err != nil || root.Kind != "dir" || root.Uid != ownUID() || root.Generation == "" || resolveDir(dir) != dir {
			return errOperationProtected
		}
		w.generation = sess.Generation
		sess.Operations = append(sess.Operations, Operation{
			ID:         id,
			Generation: w.generation,
			Lifetime:   "disposable",
			State:      "writing",
			Root:       operationEntry(dir, root, now),
			CreatedAt:  now,
			UpdatedAt:  now,
		})
		return nil
	})
	if err != nil {
		_ = w.lock.Unlock()
		return nil, err
	}
	return w, nil
}

// Close accepts only explicitly named regular files directly under Dir.
// Missing, linked or additional outputs leave the operation protected.
func (w *Writer) Close(expected []string) error { return w.finish(expected, false) }

// Cancel records that work stopped without a successful handoff.
func (w *Writer) Cancel() error { return w.finish(nil, true) }

func (w *Writer) finish(expected []string, cancel bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lock == nil {
		return errOperationProtected
	}
	defer func() {
		_ = w.lock.Unlock()
		w.lock = nil
	}()
	s := w.store
	var validation error
	err := s.updateMaintenance(w.provider, w.session, false, func(sess *Session) error {
		if sess == nil {
			return errOperationProtected
		}
		for i := range sess.Operations {
			op := &sess.Operations[i]
			if op.ID != w.id {
				continue
			}
			if op.State != "writing" || op.Generation != w.generation || op.Root.Path != w.Dir || op.Root.Path != s.operationDir(w.id) {
				return errOperationProtected
			}
			op.UpdatedAt = s.now()
			if cancel {
				op.State = "cancelled"
				return nil
			}
			op.State = "partial"
			if sess.Generation != w.generation || sess.Keep || sess.ScratchRestored || !s.cleanupOn() {
				validation = errOperationProtected
				return nil
			}
			outputs, err := op.inspect(w.Dir, expected)
			if err != nil {
				validation = err
				return nil
			}
			op.Outputs = outputs
			op.State = "closed"
			return nil
		}
		return errOperationProtected
	})
	return errors.Join(err, validation)
}

func (op *Operation) inspect(dir string, expected []string) ([]Entry, error) {
	if len(expected) == 0 || len(expected) > maxOutputs || !filepath.IsAbs(dir) {
		return nil, errOperationProtected
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || canonical != dir {
		return nil, errOperationProtected
	}
	root, err := lstatIdent(dir)
	if err != nil || root.Kind != "dir" || !op.Root.matches(root) {
		return nil, errOperationProtected
	}
	d, err := os.Open(dir)
	if err != nil {
		return nil, errOperationProtected
	}
	defer d.Close()
	before, err := d.Stat()
	if err != nil {
		return nil, errOperationProtected
	}
	names, err := d.Readdirnames(len(expected) + 1)
	if err != nil || len(names) != len(expected) {
		return nil, errOperationProtected
	}
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	outputs := make([]Entry, 0, len(expected))
	for _, name := range expected {
		if !allowed[name] || len(name) > 255 || !filepath.IsLocal(name) || filepath.Base(name) != name {
			return nil, errOperationProtected
		}
		delete(allowed, name)
		path := filepath.Join(dir, name)
		id, err := lstatIdent(path)
		if err != nil || id.Kind != "file" || id.Uid != ownUID() || id.Generation == "" || id.Dev != root.Dev || id.Links != 1 {
			return nil, errOperationProtected
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, errOperationProtected
		}
		entry := operationEntry(name, id, op.UpdatedAt)
		entry.Size = info.Size()
		entry.ModTime = info.ModTime().UnixNano()
		outputs = append(outputs, entry)
	}
	after, err := os.Lstat(dir)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		return nil, errOperationProtected
	}
	modTime := after.ModTime().UnixNano()
	if op.Root.ModTime != 0 && op.Root.ModTime != modTime {
		return nil, errOperationProtected
	}
	op.Root.ModTime = modTime
	return outputs, nil
}

// verify also works after a rename, when the root path has changed.
func (op Operation) verify(dir string) error {
	if len(op.Outputs) > maxOutputs {
		return errOperationProtected
	}
	expected := make([]string, len(op.Outputs))
	for i, e := range op.Outputs {
		expected[i] = e.Path
	}
	got, err := op.inspect(dir, expected)
	if err != nil {
		return err
	}
	for i := range got {
		e := got[i]
		want := op.Outputs[i]
		if e.Dev != want.Dev ||
			e.Ino != want.Ino ||
			e.Generation != want.Generation ||
			e.Kind != want.Kind ||
			e.Size != want.Size ||
			e.ModTime != want.ModTime {
			return errOperationProtected
		}
	}
	return nil
}
