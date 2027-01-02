package finops

import (
	"context"
	"database/sql"
	"errors"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

// TransferCheckpoint folds a copied ledger into its private transfer store.
// Historical usage, labels and work items survive. Pending jobs and source
// continuation state belong to the source machine.
func (s *Store) TransferCheckpoint() error {
	return s.withLock(func() error {
		if _, err := s.materialize(); err != nil {
			return err
		}
		if err := s.migrateToStore(); err != nil {
			return err
		}
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		c := &st.Head.Control
		if len(c.Collections) != 0 {
			return errors.New("FinOps still has uncollected usage")
		}
		return s.commitTransferCheckpoint(st)
	})
}

// TransferCommittedCheckpoint prepares a private SQLite snapshot. The store
// authority, rather than a copied ledger, determines which usage is portable.
// The projection may include journal events newer than that checkpoint.
func (s *Store) TransferCommittedCheckpoint(ctx context.Context) error {
	return s.withLock(func() error {
		db, err := s.openDB(false)
		if err != nil {
			return err
		}
		authority, err := readTransferAuthority(ctx, db, true)
		if err := errors.Join(err, db.Close()); err != nil {
			return err
		}
		if err := s.dropProjection(); err != nil {
			return err
		}
		if authority == nil {
			// Empty tables and rows an earlier ledger did not authorize
			// cannot become a checkpoint on the destination.
			db, err := s.openDB(false)
			if err != nil {
				return err
			}
			defer db.Close()
			_, err = db.ExecContext(ctx, `DROP TABLE IF EXISTS finops_checkpoint;
				DROP TABLE IF EXISTS finops_settings; DROP TABLE IF EXISTS finops_rates;
				DROP TABLE IF EXISTS finops_project_labels; DROP TABLE IF EXISTS finops_authority;`)
			return err
		}
		adopted, err := s.adoptStore()
		if err != nil {
			return err
		}
		if !adopted {
			return errors.New("could not adopt committed FinOps checkpoint")
		}
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		return s.commitTransferCheckpoint(st)
	})
}

func (s *Store) commitTransferCheckpoint(st state) error {
	c := &st.Head.Control
	c.Collections = nil
	c.JobIndex = nil
	c.PendingJobs = 0
	c.Sources = nil
	st.Jobs = nil
	return s.commitCheckpoint(st, projectLabels(st), nil, nil)
}

// TransferAuthority identifies the only checkpoint carried by a transfer.
type TransferAuthority struct {
	Stamp    string `json:"stamp"`
	Epoch    uint64 `json:"epoch"`
	Revision uint64 `json:"revision"`
	Sequence uint64 `json:"sequence"`
}

// ReadTransferAuthority verifies the checkpoint and its authority row in the
// staged store without creating or consulting a machine ledger directory.
func ReadTransferAuthority(ctx context.Context, home string) (*TransferAuthority, error) {
	uri, err := sealvfs.FileURI(devconfig.StorePath(home))
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", uri+"mode=ro&_pragma=query_only(ON)")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return readTransferAuthority(ctx, db, false)
}

func readTransferAuthority(ctx context.Context, db *sql.DB, allowPending bool) (*TransferAuthority, error) {
	var hasAuthority, hasCheckpoint bool
	if err := db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='finops_authority'),
		EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='finops_checkpoint')`).Scan(&hasAuthority, &hasCheckpoint); err != nil {
		return nil, err
	}
	if !hasAuthority {
		if !hasCheckpoint || allowPending {
			return nil, nil
		}
		return nil, errors.New("backup has FinOps checkpoint without authority")
	}
	var a TransferAuthority
	var size int
	err := db.QueryRowContext(ctx, "SELECT stamp,epoch,revision,sequence,bytes FROM finops_authority WHERE id=1").Scan(&a.Stamp, &a.Epoch, &a.Revision, &a.Sequence, &size)
	if errors.Is(err, sql.ErrNoRows) && allowPending {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var checkpointSequence uint64
	if err := db.QueryRowContext(ctx, "SELECT sequence FROM finops_checkpoint WHERE id=1").Scan(&checkpointSequence); err != nil {
		return nil, err
	}
	loaded := newState()
	stamp, bytes, err := readStoreCheckpoint(db, &loaded)
	if err != nil || stamp != a.Stamp || bytes != size || loaded.Head.Sequence != a.Sequence ||
		checkpointSequence != a.Sequence || a.Epoch != loaded.Head.Control.Epoch || a.Revision > loaded.Head.Control.Revision ||
		!allowPending && (len(loaded.Head.Control.Collections) > 0 || loaded.Head.Control.PendingJobs != 0) {
		return nil, errors.New("invalid FinOps transfer authority")
	}
	return &a, nil
}
