package finops

import (
	"bytes"
	"compress/gzip"
	"github.com/openbox-ai/openbox-shift-left/internal/durablefs"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func checkpointBytes(st state) ([]byte, error) {
	b, err := seal(st)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	if _, err = w.Write(b); err != nil {
		return nil, err
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
func checkpointDecode(b []byte, st *state) error {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, BudgetBytes+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > BudgetBytes {
		return ErrCapacity
	}
	*st = state{}
	if err = unseal(raw, st); err != nil {
		return err
	}
	if st.Aggregates == nil {
		st.Aggregates = map[string]aggregate{}
	}
	return nil
}

// Maintain prunes by whole UTC days and compacts the journal into a verified
// checkpoint in the store, in one transaction. Raw detail keeps today and the
// retention_days-1 days before it; its daily aggregates keep the aggregate
// window. Settings, rates and project labels are never pruned.
func (s *Store) Maintain(now time.Time) (err error) { return s.maintain(now, false) }

// Compact is Maintain that always folds the journal into the store, even
// when nothing is due to be pruned: `uninstall --keep-data` runs it so the
// kept store holds everything the ledger folder did.
func (s *Store) Compact(now time.Time) error { return s.maintain(now, true) }

func (s *Store) maintain(now time.Time, force bool) (err error) {
	defer func() { s.noteFailure(err) }()
	return s.withLock(func() error {
		if _, err := s.adoptStore(); err != nil {
			return err
		}
		if err := s.migrateToStore(); err != nil {
			return err
		}
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		// Calls an older binary could not price with its packaged prices
		// are priced with this one's, swapping the ledger's copy if it differs.
		if swapped, err := s.refreshPackagedRates(st); err != nil {
			return err
		} else if swapped {
			if st, err = s.loadState(0); err != nil {
				return err
			}
		}
		n, err := s.size()
		if err != nil {
			return err
		}
		cutoff := devconfig.RetentionStartDay(now, s.retentionDays)
		aggregateCutoff := devconfig.RetentionStartDay(now, s.aggregateDays)
		if err = s.dropExpiredMigrationBackups(cutoff); err != nil {
			return err
		}
		labels := projectLabels(st)
		expiredKeys := expiredUnits(st, cutoff)
		staleAggregates := false
		for _, a := range st.Aggregates {
			if aggregateExpired(a, aggregateCutoff) {
				staleAggregates = true
				break
			}
		}
		_, backupErr := os.Stat(filepath.Join(s.dir, "backup.json.gz"))
		expiredRates := len(pruneRates(st.Head.Control.Rates, cutoff)) != len(st.Head.Control.Rates)
		if !force && len(expiredKeys) == 0 && !staleAggregates && !expiredRates && !expiredMetadata(st, cutoff) && os.IsNotExist(backupErr) && n < BudgetBytes/2 && st.Head.Offset < 8<<20 {
			return nil
		}
		// Fold expiring units into daily aggregates before pruning them. Both
		// land in the one checkpoint written below, so an interrupted run
		// leaves either neither or both and a retry cannot count a unit twice.
		if len(expiredKeys) > 0 {
			loc, err := time.LoadLocation(st.Head.Control.Settings.Timezone)
			if err != nil {
				return err
			}
			for _, u := range canonicalUnits(st) {
				if !expiredKeys[canonicalKey(u.Observation)] {
					continue
				}
				workType := "unknown"
				if u.Allocation != nil {
					// A legacy or damaged item with no type folds as unknown.
					if item, ok := st.Items[u.Allocation.WorkItemID]; ok && item.Type != "" {
						workType = item.Type
					}
				}
				if err = foldUnit(st.Aggregates, u, workType, labels[u.Project], loc, st.Head.Control.Rates); err != nil {
					return err
				}
			}
			for id, o := range st.Observations {
				if expiredKeys[canonicalKey(o)] {
					delete(st.Observations, id)
				}
			}
		}
		// Only aggregates past their own window lose usage for good.
		for key, a := range st.Aggregates {
			if aggregateExpired(a, aggregateCutoff) {
				delete(st.Aggregates, key)
				st.Head.Control.Partial = true
			}
		}
		aggregated := aggregatedItems(st)
		live := map[string]bool{}
		liveItems := map[string]bool{}
		liveMemberships := map[string]map[string]bool{}
		var earliest *time.Time
		for _, o := range st.Observations {
			key := canonicalKey(o)
			live[key] = true
			if earliest == nil || o.SourceTime.Before(*earliest) {
				t := o.SourceTime
				earliest = &t
			}
			if a, ok := st.Allocations[key]; ok {
				// Folded work counts under its survivor, so both stay live.
				for _, id := range []string{a.WorkItemID, survivingItem(st.Items, a.WorkItemID)} {
					liveItems[id] = true
					if o.SessionRef != "" {
						if liveMemberships[id] == nil {
							liveMemberships[id] = map[string]bool{}
						}
						liveMemberships[id][o.SessionRef] = true
					}
				}
			}
		}
		for key := range st.Allocations {
			if !live[key] {
				delete(st.Allocations, key)
			}
		}
		retired := map[string]bool{}
		for id, item := range st.Items {
			item = cloneWorkItem(item)
			for ref, m := range item.Memberships {
				if m.UpdatedAt.Before(cutoff) && !liveMemberships[id][ref] {
					delete(item.Memberships, ref)
					key := bindingKey(st.Head.Control.Epoch, m.Provider, item.Project, ref, "")
					if st.Head.Control.SessionItems[key] == id {
						delete(st.Head.Control.SessionItems, key)
					}
					for binding, allocation := range st.Head.Control.Bindings {
						if strings.HasPrefix(binding, key) && allocation.WorkItemID == id {
							delete(st.Head.Control.Bindings, binding)
						}
					}
				}
			}
			st.Items[id] = item
			if !liveItems[id] && !hasRecentMembership(item, cutoff) && (item.Partial || item.UpdatedAt.Before(cutoff)) {
				retired[id] = true
				// Aggregates still report this item's usage, so its label,
				// type and project stay; only an unreferenced label goes.
				if !aggregated[id] {
					item.Partial = true
					item.Title = "Expired work item"
					st.Items[id] = item
				}
			}
		}
		for id, c := range st.Corrections {
			if c.At.Before(cutoff) {
				delete(st.Corrections, id)
				delete(st.Operations, id)
			}
		}
		for id, j := range st.Jobs {
			if j.CreatedAt.Before(cutoff) {
				delete(st.Jobs, id)
				delete(st.Suggestions, id)
			}
		}
		c := &st.Head.Control
		// Pending descriptors can contain permitted prompt text, and an expired
		// source descriptor may represent usage that was never collected.
		for id, req := range c.Collections {
			if req.ObservedAt.Before(cutoff) {
				delete(c.Collections, id)
				c.Partial = true
			}
		}
		for id, at := range c.CompletedCollections {
			if at.Before(cutoff) {
				delete(c.CompletedCollections, id)
			}
		}
		c.JobIndex = map[string]jobIndex{}
		c.PendingJobs = 0
		validBindings := map[string]bool{}
		for id, j := range st.Jobs {
			c.JobIndex[id] = jobIndex{NotBefore: j.NotBefore, ClaimedAt: j.ClaimedAt, LastError: j.LastError, SessionRef: j.SessionRef, Epoch: j.Epoch, Provider: j.Provider, Project: j.Project, SessionID: j.SessionID, InputRevision: j.InputRevision, State: j.State, Attempts: j.Attempts, CreatedAt: j.CreatedAt}
			if countsPending(j, c.Epoch) {
				c.PendingJobs++
			}
			if j.TurnID != "" {
				validBindings[bindingKey(j.Epoch, j.Provider, j.Project, scopedSession(j.SessionRef, j.SessionID), j.TurnID)] = true
			}
		}
		for key := range c.Bindings {
			if !validBindings[key] {
				delete(c.Bindings, key)
			}
		}
		c.Candidates = map[string]WorkItem{}
		for id, item := range st.Items {
			if item.AliasOf == "" && item.Title != "Expired work item" && !retired[id] {
				c.Candidates[id] = item
			}
		}
		for key, id := range c.SessionItems {
			if _, ok := c.Candidates[id]; !ok {
				delete(c.SessionItems, key)
			}
		}
		// After the fold above, which may still read them.
		c.Rates, st.Rates = pruneRates(c.Rates, cutoff), pruneRates(st.Rates, cutoff)
		st.Head.Control.Observations = len(st.Observations)
		st.Head.Control.Earliest = earliest
		return s.commitCheckpoint(st, labels, nil, s.maintenanceStep)
	})
}
func (s *Store) syncDirectory() error {
	return durablefs.SyncDir(s.dir)
}

// RestoreBackup is explicit recovery from the backup.json.gz an interrupted
// maintenance pass of an older binary left; maintenance now commits in one
// store transaction and writes none. Ordinary reads never silently roll back.
func (s *Store) RestoreBackup() error {
	return s.withLock(func() error {
		b, err := s.read("backup.json.gz", BudgetBytes)
		if err != nil {
			return err
		}
		var st state
		if err = checkpointDecode(b, &st); err != nil {
			return err
		}
		if st.Head.Control.Version != StorageVersion {
			return ErrSchema
		}
		epoch, err := s.fence()
		if err != nil {
			return err
		}
		if st.Head.Control.Epoch < epoch {
			return ErrEpoch
		}
		if err = s.commitCheckpoint(st, projectLabels(st), nil, nil); err != nil {
			return err
		}
		return s.dropProjection()
	})
}
func isLockFile(name string) bool {
	return name == "projection.lock" || name == "writer.lock" || strings.HasPrefix(name, "worker-") && strings.HasSuffix(name, ".lock")
}

// Metadata has its own retention clock even if no usage observation was ever
// recorded. Ignore already-redacted item tombstones, and items whose labels
// aggregates keep, to avoid repeated rewrites.
func expiredMetadata(st state, cutoff time.Time) bool {
	for _, j := range st.Jobs {
		if j.CreatedAt.Before(cutoff) {
			return true
		}
	}
	for _, j := range st.Head.Control.JobIndex {
		if j.CreatedAt.Before(cutoff) {
			return true
		}
	}
	for _, c := range st.Corrections {
		if c.At.Before(cutoff) {
			return true
		}
	}
	for _, req := range st.Head.Control.Collections {
		if req.ObservedAt.Before(cutoff) {
			return true
		}
	}
	for _, at := range st.Head.Control.CompletedCollections {
		if at.Before(cutoff) {
			return true
		}
	}
	liveItems := map[string]bool{}
	liveMemberships := map[string]bool{}
	for _, o := range st.Observations {
		if !o.SourceTime.Before(cutoff) {
			if a, ok := st.Allocations[canonicalKey(o)]; ok {
				liveItems[a.WorkItemID] = true
				liveMemberships[a.WorkItemID+"\x00"+o.SessionRef] = true
			}
		}
	}
	aggregated := aggregatedItems(st)
	for id, item := range st.Items {
		for ref, m := range item.Memberships {
			if m.UpdatedAt.Before(cutoff) && !liveMemberships[id+"\x00"+ref] {
				return true
			}
		}
		if item.Title != "Expired work item" && !aggregated[id] && !liveItems[id] && !hasRecentMembership(item, cutoff) && (item.Partial || item.UpdatedAt.Before(cutoff)) {
			return true
		}
	}
	return false
}
