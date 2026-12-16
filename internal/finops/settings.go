package finops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

func (s *Store) Configure(req SettingsRequest) (Status, error) {
	if req.UpgradeStorage || req.RestoreStorage {
		return Status{}, ErrInvalid
	}
	// Collection and suggestions cannot be switched off; asking for them on is
	// accepted as a no-op. Retention belongs to the machine-wide setting.
	if req.Enabled != nil && !*req.Enabled || req.Suggestions != nil && !*req.Suggestions {
		return Status{}, ErrAlwaysOn
	}
	if req.RetentionDays != nil {
		return Status{}, ErrRetentionManaged
	}
	if req.Clear {
		release, err := s.projectionLease()
		if err != nil {
			return Status{}, err
		}
		defer release()
	}
	var out Status
	err := s.withLock(func() error {
		created, err := s.materialize()
		if err != nil {
			return err
		}
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		c := st.Head.Control
		if req.Clear {
			fence, e := s.readFence()
			if e != nil {
				return e
			}
			requestBytes, _ := json.Marshal(req)
			if fence.ClearKey != "" && fence.ClearKey == digest(requestBytes) {
				previous := defaultControl()
				previous.Epoch = fence.Epoch
				previous.Revision = fence.Revision
				out = s.statusOf(previous, 0)
				return nil
			}
		}
		req.Epoch = adoptFreshEpoch(created, req.Epoch, c.Epoch)
		if req.Epoch != c.Epoch {
			return ErrEpoch
		}
		if !validID(req.OperationID) {
			return ErrInvalid
		}
		if _, ok := st.Operations[req.OperationID]; ok {
			n, _ := s.size()
			out = s.statusOf(c, n)
			return nil
		}
		if req.ExpectedRevision != c.Revision {
			return ErrConflict
		}
		if req.Clear {
			c = defaultControl()
			c.Epoch = st.Head.Control.Epoch + 1
			c.Revision = st.Head.Control.Revision + 1
			requestBytes, _ := json.Marshal(req)
			b, _ := json.Marshal(epochFence{Epoch: c.Epoch, Revision: c.Revision, ClearKey: digest(requestBytes)})
			if err = s.atomic("epoch.json", b); err != nil {
				return err
			}
			fresh := newState()
			fresh.Head.Control = c
			if err = s.clearFiles(fresh); err != nil {
				return err
			}
			if err = s.purgeStore(); err != nil {
				return err
			}
			n, _ := s.size()
			out = s.statusOf(c, n)
			return nil
		}
		if req.Timezone != nil {
			if _, err = time.LoadLocation(*req.Timezone); err != nil {
				return ErrInvalid
			}
			c.Settings.Timezone = *req.Timezone
		}
		c.Revision++
		result := MutationResult{Epoch: c.Epoch, Revision: c.Revision}
		// The packaged snapshot is journaled compactly, as a swap to it is.
		var packaged *priceList
		if len(st.Rates) == 0 {
			packaged = compactPriceList(PackagedRates())
		}
		h, err := s.append(st.Head, transaction{Kind: "settings", Control: controlUpdate(c), PackagedRates: packaged, OperationID: req.OperationID, Result: &result})
		if err != nil {
			return err
		}
		n, _ := s.size()
		out = s.statusOf(h.Control, n)
		return nil
	})
	return out, err
}

// clearFiles resets the ledger folder to st, a fresh state at the fence. No
// checkpoint is written: without checkpoint.ref the store's rows are not
// authority, so the first collector never has to open the store.
func (s *Store) clearFiles(st state) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if isLockFile(e.Name()) || e.Name() == "epoch.json" {
			continue
		}
		if e.IsDir() {
			return ErrUnavailable
		}
		if err = os.Remove(filepath.Join(s.dir, e.Name())); err != nil {
			return err
		}
	}
	if err = s.atomic("journal.jsonl", nil); err != nil {
		return err
	}
	st.Head.CheckpointStamp = ""
	return s.saveHead(st.Head)
}
