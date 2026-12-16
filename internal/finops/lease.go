package finops

import (
	"context"
	"github.com/gofrs/flock"
	"os"
	"path/filepath"
	"time"
)

func (s *Store) TryWorkerLease(session string) (func(), bool, error) {
	if !validID(session) {
		return nil, false, ErrInvalid
	}
	if err := safePath(s.dir, true); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, false, err
	}
	path := s.WorkerLeasePath(session)
	if err := safePath(path, false); err != nil {
		return nil, false, err
	}
	lock := flock.New(path)
	ok, err := lock.TryLock()
	if err != nil || !ok {
		return nil, ok, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		lock.Unlock()
		return nil, false, err
	}
	return func() { _ = lock.Unlock() }, true, nil
}

// WorkerLeasePath names the lease file a full uninstall must keep until all
// other ledger contents have been removed and its lease can be closed.
func (s *Store) WorkerLeasePath(session string) string {
	return filepath.Join(s.dir, "worker-"+digest([]byte(session))+".lock")
}

func (s *Store) projectionLease() (func(), error) {
	if err := safePath(s.dir, true); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(s.dir, "projection.lock")
	if err := safePath(path, false); err != nil {
		return nil, err
	}
	lock := flock.New(path)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil || !ok {
		return nil, ErrUnavailable
	}
	if err = os.Chmod(path, 0600); err != nil {
		lock.Unlock()
		return nil, err
	}
	return func() { _ = lock.Unlock() }, nil
}
