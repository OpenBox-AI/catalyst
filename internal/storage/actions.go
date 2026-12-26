package storage

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

type ActionPreview struct {
	SchemaVersion int      `json:"schema_version"`
	Action        string   `json:"action"`
	Key           string   `json:"key"`
	Token         string   `json:"token"`
	Paths         []string `json:"paths"`
	Excluded      []string `json:"excluded"`
	Bytes         int64    `json:"bytes"`
}

var errStalePreview = errors.New("storage preview changed or expired; review again")

// One outstanding confirmation per home. A newer preview invalidates the
// previous one and the private receipt contains neither paths nor the token.
func (s *Store) confirm(p *ActionPreview, evidence any) error {
	path := filepath.Join(s.Root, "action.preview")
	type receipt struct {
		Digest [32]byte
		Issued time.Time
	}
	create := p.Token == ""
	if create {
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		p.Token = hex.EncodeToString(random[:])
	}
	data, err := json.Marshal([]any{p, evidence})
	if err != nil {
		return err
	}
	digest := sha256.Sum256(data)
	if create {
		b, err := json.Marshal(receipt{digest, s.now()})
		if err != nil {
			return err
		}
		return writeFileAtomic(path, b)
	}
	var r receipt
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &r) != nil || r.Digest != digest || s.now().Before(r.Issued) || s.now().Sub(r.Issued) >= 5*time.Minute {
		return errStalePreview
	}
	return os.Remove(path)
}

// Action previews with an empty token. Apply always recomputes the scope
// under the same locks as automatic collection and trash recovery.
func (s *Store) Action(action, key, token string) (ActionPreview, error) {
	p := ActionPreview{SchemaVersion: SchemaVersion, Action: action, Key: key, Token: token, Paths: []string{}, Excluded: []string{}}
	if !Supported {
		return p, ErrUnsupported
	}
	lock := flock.New(filepath.Join(s.Root, "action.lock"))
	if ok, err := lock.TryLock(); err != nil || !ok {
		return p, errBusy
	}
	defer lock.Unlock()
	switch action {
	case "restore", "empty":
		err := s.withItemLock(key, func() error { return s.trashAction(&p) })
		return p, err
	case "keep", "finish", "release", "retry":
	default:
		return p, errors.New("unknown storage action")
	}
	sess, err := s.SessionByKey(key)
	if err != nil {
		return p, err
	}
	if token == "" {
		_, err = s.sessionScope(&p, sess)
		if err == nil {
			err = s.confirm(&p, sess)
		}
		return p, err
	}
	// Acquire item locks before the session lock, as in Reconcile. An
	// operation added during lock acquisition invalidates the receipt.
	selected, err := s.sessionScope(&p, sess)
	if err != nil {
		return p, err
	}
	var moveErr error
	var apply func(int) error
	apply = func(i int) error {
		if i < len(selected) {
			return s.withItemLock(selected[i].ID, func() error { return apply(i + 1) })
		}
		return s.updateMaintenance(sess.Provider, sess.SessionID, false, func(fresh *Session) error {
			p.Paths, p.Excluded, p.Bytes = []string{}, []string{}, 0
			current, err := s.sessionScope(&p, fresh)
			if err != nil {
				return err
			}
			if len(current) != len(selected) {
				return errStalePreview
			}
			for i, op := range current {
				if op.ID != selected[i].ID {
					return errStalePreview
				}
			}
			if err := s.confirm(&p, fresh); err != nil {
				return err
			}
			switch action {
			case "keep":
				fresh.Keep = true
			case "finish":
				fresh.Finished = true
			default:
				for _, op := range current {
					l := s.operationLock(op.ID)
					if ok, err := l.TryLock(); err != nil || !ok {
						return errBusy
					}
					defer l.Unlock()
				}
				for _, op := range current {
					op.UpdatedAt = s.now()
					if moveErr = s.moveOperation(fresh, op); moveErr != nil {
						op.retry(s.now(), "move failed")
						break
					}
					op.State, op.Reason, op.NextRetry = "moved", "", nil
					now := s.now()
					fresh.Collected = &now
				}
			}
			return nil
		})
	}
	err = apply(0)
	return p, errors.Join(err, moveErr)
}

func (s *Store) sessionScope(p *ActionPreview, sess *Session) ([]*Operation, error) {
	if !s.currentScratch(sess) {
		return nil, errOperationProtected
	}
	if p.Action == "keep" && sess.Keep || p.Action == "finish" && sess.Finished {
		return nil, errStalePreview
	}
	release := p.Action == "release" || p.Action == "retry"
	if release && (sess.Keep || !s.cleanupOn()) {
		return nil, errOperationProtected
	}
	p.Excluded = append(p.Excluded, sess.ScratchDir)
	for _, entry := range sess.Entries {
		if entry.Trashed == "" {
			p.Excluded = append(p.Excluded, entry.Path)
		}
	}
	var selected []*Operation
	for i := range sess.Operations {
		op := &sess.Operations[i]
		if op.State == "moved" {
			continue
		}
		requested := p.Action == "release" && op.State == "closed" || p.Action == "retry" && op.State == "retry"
		if !requested || !validID(op.ID) || op.Generation != sess.Generation ||
			op.Lifetime != "disposable" || op.Root.Via != "producer" ||
			op.Root.Path != s.operationDir(op.ID) || op.verify(op.Root.Path) != nil {
			p.Excluded = append(p.Excluded, op.Root.Path)
			continue
		}
		selected = append(selected, op)
		p.Paths = append(p.Paths, op.Root.Path)
		for _, e := range op.Outputs {
			p.Bytes += e.Size
		}
	}
	if release && len(selected) == 0 {
		return nil, errOperationProtected
	}
	return selected, nil
}

func (s *Store) trashAction(p *ActionPreview) error {
	dir := s.itemDir(p.Key)
	if resolveDir(dir) != filepath.Join(resolveDir(s.Root), "trash", p.Key) {
		return errChanged
	}
	item, err := s.readItem(p.Key)
	if err != nil {
		return err
	}
	if p.Action == "empty" && (item.RestoreOnly || item.RestoreIntent != nil) {
		return errOperationProtected
	}
	data := filepath.Join(dir, itemData)
	id, err := lstatIdent(data)
	if err != nil || id.Generation == "" || id.Uid != ownUID() || id.Kind != item.Kind {
		return errChanged
	}
	p.Paths = append(p.Paths, item.OriginalPath)
	p.Bytes = item.Bytes
	preview := p.Token == ""
	evidence := []any{item, id}
	if p.Action == "empty" {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 2 {
			return errChanged
		}
		digest, bytes, err := trashScope(data, id)
		if err != nil {
			return err
		}
		p.Bytes = bytes
		evidence = append(evidence, digest)
	}
	if err := s.confirm(p, evidence); err != nil || preview {
		return err
	}
	if p.Action == "restore" {
		return s.restoreLocked(&item)
	}
	return s.emptyLocked(item)
}

// A directory identity alone cannot detect new or modified descendants
// before a permanent empty. Reject partial scans instead of approving them.
func trashScope(root string, owner ident) ([]byte, int64, error) {
	h := sha256.New()
	encoder := json.NewEncoder(h)
	remaining := maxSizeWalk
	var total int64
	seen := map[[2]uint64]bool{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if remaining == 0 {
			return errOperationProtected
		}
		remaining--
		id, err := lstatIdent(path)
		if err != nil || id.Dev != owner.Dev || id.Uid != owner.Uid || id.Generation == "" || id.Kind == "other" {
			return errChanged
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		key := [2]uint64{id.Dev, id.Ino}
		if info.Mode().IsRegular() && !seen[key] {
			total += info.Size()
			seen[key] = true
		}
		return encoder.Encode([]any{path, id, info.Size(), info.ModTime().UnixNano()})
	})
	return h.Sum(nil), total, err
}

// Losing the session directory also suspends automatic release of sibling outputs.
func (s *Store) currentScratch(sess *Session) bool {
	if sess == nil || sess.Generation == 0 || sess.ScratchRestored || sess.ScratchIdentity == nil || sess.ScratchIdentity.Path != sess.ScratchDir || sess.ScratchDir != filepath.Join(resolveDir(s.scratchBase()), sess.Key) || resolveDir(sess.ScratchDir) != sess.ScratchDir {
		return false
	}
	id, err := lstatIdent(sess.ScratchDir)
	return err == nil && id.Kind == "dir" && sess.ScratchIdentity.matches(id)
}
