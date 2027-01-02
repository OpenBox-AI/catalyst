package readindex

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

// TransferHasData reports whether a destination has committed history worth
// warning about before replacement. Background updates do not pin a preview.
func TransferHasData(ctx context.Context, home string) (bool, error) {
	path := Path(home)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, errors.New("invalid destination database")
	}
	uri, err := sealvfs.FileURI(path)
	if err != nil {
		return false, err
	}
	db, err := sql.Open("sqlite", uri+"mode=ro&_pragma=trusted_schema(OFF)&_pragma=query_only(ON)")
	if err != nil {
		return false, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	for _, table := range []string{"trace", "sessions", "findings", "alignment", "advisories", "enforcements", "rollup_rules", "finops_checkpoint"} {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", table).Scan(&exists); err != nil {
			return false, err
		}
		if !exists {
			continue
		}
		var hasRows bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+")").Scan(&hasRows); err != nil {
			return false, err
		}
		if hasRows {
			return true, tx.Commit()
		}
	}
	return false, tx.Commit()
}
