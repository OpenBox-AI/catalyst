package readindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

// Where this process has a key for it (sealvfs.Key), the store is encrypted
// on disk: the database, its write-ahead log, its journals and the backups
// taken before a migration. A store an earlier build left plain is encrypted
// the first time it is opened with no other program connected; until then it
// is read as it is. A store encrypted under a key this machine no longer has
// cannot be read by anything, so it is set aside and a new one is started.
// With sealvfs.KeepPlain, a plain store stays plain and a new one is plain.

// storeHeader is the 100-byte SQLite header of the store, plain or sealed.
func storeHeader(path string) ([]byte, error) {
	state, err := sealvfs.StateOf(path)
	if err != nil {
		return nil, err
	}
	switch state {
	case sealvfs.Plain:
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		h := make([]byte, 100)
		if _, err := io.ReadFull(f, h); err != nil {
			return nil, err
		}
		return h, nil
	case sealvfs.Sealed:
		key, err := sealvfs.CurrentKey()
		if err != nil {
			return nil, err
		}
		return sealvfs.Header(path, key)
	}
	return nil, os.ErrNotExist
}

// sealStore brings the store file to the form this process keeps it in,
// before it is opened. It does nothing in a process with no key.
func sealStore(dir, path string) error {
	key, err := sealvfs.CurrentKey()
	if errors.Is(err, sealvfs.ErrNoKey) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("readindex: store key: %w", err)
	}
	state, err := sealvfs.StateOf(path)
	if err != nil {
		return fmt.Errorf("readindex: %w", err)
	}
	switch state {
	case sealvfs.Sealed:
		if _, err := sealvfs.Header(path, key); !errors.Is(err, sealvfs.ErrWrongKey) {
			return nil
		}
		return setAsideUnreadable(dir, path, key)
	case sealvfs.Plain:
		if sealvfs.KeepPlain {
			return nil
		}
		release, err := lockMigration(dir, path)
		if err != nil {
			return err
		}
		defer release()
		if err := sealPlain(path, key, true); err != nil {
			// The store still works as it is; the next open tries again.
			fmt.Fprintf(os.Stderr, "openbox: local store: %s could not be encrypted and stays plaintext (%v)\n", path, err)
			return nil
		}
		// The desktop app keeps a connection to the store. The marker asks
		// it to let go, so the next open finds the store free.
		if s, err := sealvfs.StateOf(path); err == nil && s == sealvfs.Plain {
			if f, err := os.OpenFile(path+SealPendingSuffix, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				f.Close()
			}
			return nil
		}
		_ = os.Remove(path + SealPendingSuffix)
		// A migration backup is a whole copy of the history.
		baks, _ := filepath.Glob(escapeGlob(path) + ".bak-*")
		for _, bak := range baks {
			if s, err := sealvfs.StateOf(bak); err == nil && s == sealvfs.Plain && !strings.HasSuffix(bak, sealingSuffix) {
				_ = sealPlain(bak, key, false)
			}
		}
	}
	return nil
}

func escapeGlob(path string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(path)
}

const sealingSuffix = ".sealing"

// SealPendingSuffix names the file beside a plain store that says it is
// waiting to be encrypted and is held open by another program.
const SealPendingSuffix = ".seal-pending"

// sealPlain replaces the plain database at path with an encrypted copy. With
// shared set, other programs may have it open: the copy is made only while
// this connection is the only one and holds the file's exclusive lock, and a
// busy database is left for the next open. The caller holds the migration
// lock.
func sealPlain(path string, key []byte, shared bool) error {
	if s, err := sealvfs.StateOf(path); err != nil || s != sealvfs.Plain {
		return err
	}
	name, err := sealvfs.Name(key)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	src, err := sql.Open("sqlite", devconfig.SQLiteFileURI(path)+"?_pragma=busy_timeout(2000)")
	if err != nil {
		return err
	}
	defer src.Close()
	conn, err := src.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if shared {
		// Leaving WAL mode succeeds only when no other connection exists,
		// and the exclusive lock then keeps every other one out.
		var mode string
		if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode=DELETE`).Scan(&mode); err != nil || mode != "delete" {
			if err == nil || isBusy(err) {
				return nil
			}
			return err
		}
		var id int64
		if err := conn.QueryRowContext(ctx, `PRAGMA application_id`).Scan(&id); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `PRAGMA locking_mode=EXCLUSIVE`); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `PRAGMA application_id=`+strconv.FormatInt(id, 10)); err != nil {
			if isBusy(err) {
				return nil
			}
			return err
		}
	}
	tmp := path + sealingSuffix
	for _, stale := range []string{tmp, tmp + "-journal", tmp + "-wal", tmp + "-shm"} {
		if err := os.Remove(stale); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	into := devconfig.SQLiteFileURI(tmp) + "?vfs=" + name
	if _, err := conn.ExecContext(ctx, `VACUUM INTO '`+strings.ReplaceAll(into, "'", "''")+`'`); err != nil {
		os.Remove(tmp)
		if isBusy(err) {
			return nil
		}
		return err
	}
	if err := checkSealedCopy(ctx, conn, tmp, name); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	old, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		old.Close()
		os.Remove(tmp)
		return err
	}
	// A program that opened the plain file a moment ago still holds it. It
	// must not go on reading or writing a file nothing else will see again.
	_ = old.Truncate(0)
	_, _ = old.WriteAt(make([]byte, 512), 0)
	// The connection's locks go when any handle on the file closes, so the
	// connection closes first.
	conn.Close()
	src.Close()
	old.Close()
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		_ = os.Remove(path + suffix)
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// checkSealedCopy refuses a copy that does not hold what its source holds.
func checkSealedCopy(ctx context.Context, src *sql.Conn, tmp, vfs string) error {
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	err = f.Sync()
	f.Close()
	if err != nil {
		return err
	}
	dst, err := sql.Open("sqlite", devconfig.SQLiteFileURI(tmp)+"?vfs="+vfs+"&mode=ro&_pragma=query_only(ON)")
	if err != nil {
		return err
	}
	defer dst.Close()
	var check string
	if err := dst.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return fmt.Errorf("the encrypted copy failed its check: %s", check)
	}
	const shape = `SELECT count(*), coalesce(sum(length(coalesce(sql,''))),0) FROM sqlite_master`
	var wantN, wantLen, gotN, gotLen int64
	if err := src.QueryRowContext(ctx, shape).Scan(&wantN, &wantLen); err != nil {
		return err
	}
	if err := dst.QueryRowContext(ctx, shape).Scan(&gotN, &gotLen); err != nil {
		return err
	}
	if wantN != gotN || wantLen != gotLen {
		return errors.New("the encrypted copy does not match the store")
	}
	return nil
}

// setAsideUnreadable moves a store no key on this machine opens out of the
// way, so history can be recorded again. The file is kept, not deleted.
func setAsideUnreadable(dir, path string, key []byte) error {
	release, err := lockMigration(dir, path)
	if err != nil {
		return err
	}
	defer release()
	if _, err := sealvfs.Header(path, key); !errors.Is(err, sealvfs.ErrWrongKey) {
		return nil
	}
	aside := path + ".unreadable-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := os.Rename(path, aside); err != nil {
		return fmt.Errorf("readindex: set aside a store encrypted with another key: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		_ = os.Remove(path + suffix)
	}
	return nil
}

// isBusy reports SQLITE_BUSY or SQLITE_LOCKED, or one of their extended codes.
func isBusy(err error) bool {
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	c := coded.Code() & 0xff
	return c == 5 || c == 6
}
