package readindex

import (
	"context"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// acquireIngest takes the cross-process ingest lock, waiting up to wait.
// A timeout is not an error: ok is false and the caller reads the index as is.
func acquireIngest(dir string, wait time.Duration) (release func(), ok bool, err error) {
	l := flock.New(filepath.Join(dir, "ingest.lock"), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	ok, err = l.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, nil
		}
		return nil, false, err
	}
	if !ok {
		return nil, false, nil
	}
	return func() { _ = l.Unlock() }, true, nil
}
