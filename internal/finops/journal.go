package finops

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

type sealed struct {
	Hash string          `json:"hash"`
	Data json.RawMessage `json:"data"`
}
type record struct {
	Version  int             `json:"version"`
	Sequence uint64          `json:"sequence"`
	Previous string          `json:"previous"`
	Data     json.RawMessage `json:"data"`
	Hash     string          `json:"hash"`
}

func seal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sealed{Hash: digest(b), Data: b})
}
func unseal(b []byte, v any) error {
	var e sealed
	if err := decode(b, &e); err != nil {
		return err
	}
	if e.Hash != digest(e.Data) {
		return fmt.Errorf("%w: checksum mismatch", ErrUnavailable)
	}
	return decode(e.Data, v)
}
func recordHash(r record) string { r.Hash = ""; b, _ := json.Marshal(r); return digest(b) }
func (s *Store) saveHead(h head) error {
	b, err := seal(h)
	if err != nil {
		return err
	}
	return s.atomic("head.json", b)
}

type epochFence struct {
	Epoch    uint64 `json:"epoch"`
	Revision uint64 `json:"revision"`
	ClearKey string `json:"clear_key,omitempty"`
}

func (s *Store) readFence() (epochFence, error) {
	b, err := s.read("epoch.json", 1024)
	if os.IsNotExist(err) {
		return epochFence{Epoch: 1}, nil
	}
	if err != nil {
		return epochFence{}, err
	}
	var f epochFence
	if json.Unmarshal(b, &f) != nil {
		if err = json.Unmarshal(b, &f.Epoch); err != nil {
			return f, ErrUnavailable
		}
	}
	if f.Epoch == 0 {
		return f, ErrUnavailable
	}
	return f, nil
}
func (s *Store) fence() (uint64, error) { f, err := s.readFence(); return f.Epoch, err }

// freshState is an empty ledger at a fence: what a ledger with no checkpoint holds.
func freshState(f epochFence) state {
	st := newState()
	st.Head.Control.Epoch, st.Head.Control.Revision = f.Epoch, f.Revision
	return st
}
func (s *Store) loadHead() (head, error) {
	epoch, err := s.fence()
	if err != nil {
		return head{}, err
	}
	b, err := s.read("head.json", 8<<20)
	if err == nil {
		var h head
		if unseal(b, &h) == nil && h.Control.Version == StorageVersion && h.Control.Epoch >= epoch && h.CheckpointStamp == s.checkpointStamp() {
			p := filepath.Join(s.dir, "journal.jsonl")
			if err = safePath(p, false); err != nil {
				return head{}, err
			}
			f, err := os.Open(p)
			if err == nil {
				defer f.Close()
				st, err := f.Stat()
				if err == nil && st.Size() == h.Offset && h.Offset > h.LastStart && h.LastStart >= 0 {
					n := h.Offset - h.LastStart
					if n <= MaxRecordBytes {
						buf := make([]byte, n)
						_, err = f.ReadAt(buf, h.LastStart)
						var r record
						if err == nil && json.Unmarshal(bytes.TrimSpace(buf), &r) == nil && r.Hash == h.Hash && r.Sequence == h.Sequence && recordHash(r) == r.Hash {
							return h, nil
						}
					}
				}
			}
			if h.Offset == 0 && (os.IsNotExist(err) || (err == nil && h.CheckpointStamp != "")) {
				return h, nil
			}
		}
	}
	st, err := s.loadState(0)
	if err != nil {
		return head{}, err
	}
	if st.Head.Control.Epoch < epoch {
		f, err := s.readFence()
		if err != nil {
			return head{}, err
		}
		st = freshState(f)
		if err = s.clearFiles(st); err != nil {
			return head{}, err
		}
	}
	if err = s.saveHead(st.Head); err != nil {
		return head{}, err
	}
	return st.Head, nil
}
func (s *Store) loadState(until uint64) (state, error) {
	st := newState()
	version := StorageVersion
	if s.readVersion != 0 {
		version = s.readVersion
	}
	st.Head.Control.Version = version
	found, err := s.loadCheckpoint(&st)
	if err != nil {
		return st, err
	}
	if found && st.Head.Control.Version != version {
		if st.Head.Control.Version == 1 {
			return st, ErrMigration
		}
		return st, ErrSchema
	}
	fence, err := s.readFence()
	if err != nil {
		return st, err
	}
	if !found {
		// No checkpoint yet: an empty ledger at the fence, written nowhere.
		st.Head.Control.Epoch, st.Head.Control.Revision = fence.Epoch, fence.Revision
	}
	if st.Head.Control.Epoch < fence.Epoch {
		if s.verifyOnly {
			return st, ErrEpoch
		}
		fresh := freshState(fence)
		if err := s.clearFiles(fresh); err != nil {
			return fresh, err
		}
		return fresh, nil
	}
	if until > 0 && until < st.Head.Sequence {
		return st, fmt.Errorf("%w: snapshot expired", ErrConflict)
	}
	p := filepath.Join(s.dir, "journal.jsonl")
	if err = safePath(p, false); err != nil {
		return st, err
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0600)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, MaxRecordBytes)
	var offset int64
	checkpointSeq := st.Head.Sequence
	checkpointHash := st.Head.Hash
	for {
		start := offset
		line, readErr := reader.ReadBytes('\n')
		if len(line) > MaxRecordBytes {
			return st, fmt.Errorf("%w: oversized journal record", ErrUnavailable)
		}
		if len(line) == 0 && readErr == io.EOF {
			break
		}
		if readErr != nil && readErr != io.EOF {
			return st, readErr
		}
		if line[len(line)-1] != '\n' {
			if s.verifyOnly {
				return st, ErrUnavailable
			}
			if err = f.Truncate(start); err != nil {
				return st, err
			}
			if err = f.Sync(); err != nil {
				return st, err
			}
			st.Head.Control.Health = "recovered_incomplete_tail"
			break
		}
		offset += int64(len(line))
		var r record
		if err = json.Unmarshal(line, &r); err != nil {
			return st, fmt.Errorf("%w: corrupt journal", ErrUnavailable)
		}
		if r.Version != version && !(version == StorageVersion && r.Version == 1 && checkpointSeq > 0 && r.Sequence <= checkpointSeq) {
			if r.Version == 1 {
				return st, ErrMigration
			}
			return st, ErrSchema
		}
		if r.Hash != recordHash(r) {
			return st, fmt.Errorf("%w: journal checksum", ErrUnavailable)
		}
		if r.Sequence <= checkpointSeq {
			if r.Sequence == checkpointSeq && r.Hash != checkpointHash {
				return st, fmt.Errorf("%w: checkpoint link mismatch", ErrUnavailable)
			}
			st.Head.Offset = offset
			st.Head.LastStart = start
			continue
		}
		if until > 0 && r.Sequence > until {
			break
		}
		if r.Sequence != st.Head.Sequence+1 || r.Previous != st.Head.Hash {
			return st, fmt.Errorf("%w: journal chain broken", ErrUnavailable)
		}
		var tx transaction
		if err = decode(r.Data, &tx); err != nil {
			return st, err
		}
		apply(&st, tx)
		st.Head.Sequence = r.Sequence
		st.Head.Hash = r.Hash
		st.Head.Offset = offset
		st.Head.LastStart = start
	}
	return st, nil
}
func (s *Store) append(h head, tx transaction) (head, error) {
	tx.At = s.now().UTC()
	marker := s.health()
	if marker != "" {
		if tx.Control == nil {
			tx.Control = controlUpdate(h.Control)
		}
		tx.Control.Health = marker
		tx.Control.Partial = true
	}
	b, err := json.Marshal(tx)
	if err != nil {
		return h, err
	}
	r := record{Version: StorageVersion, Sequence: h.Sequence + 1, Previous: h.Hash, Data: b}
	r.Hash = recordHash(r)
	line, err := json.Marshal(r)
	if err != nil {
		return h, err
	}
	line = append(line, '\n')
	if len(line) > MaxRecordBytes {
		return h, fmt.Errorf("%w: transaction exceeds %d bytes", ErrInvalid, MaxRecordBytes)
	}
	n, err := s.size()
	if err != nil {
		return h, err
	}
	hb, _ := json.Marshal(h)
	if n+int64(len(line)+2*len(hb)) > BudgetBytes {
		return h, ErrCapacity
	}
	p := filepath.Join(s.dir, "journal.jsonl")
	if err = safePath(p, false); err != nil {
		return h, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return h, err
	}
	_, err = f.Write(line)
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return h, err
	}
	applyControl(&h.Control, tx)
	h.Sequence = r.Sequence
	h.Hash = r.Hash
	h.LastStart = h.Offset
	h.Offset += int64(len(line))
	if err = s.saveHead(h); err != nil {
		return h, err
	}
	if marker != "" {
		s.clearHealth()
	}
	return h, nil
}

// applyRates applies a transaction's rate changes to one copy of the rates:
// the control's, which prices, or the ledger's.
func applyRates(rates []Rate, tx transaction) []Rate {
	if tx.Rates != nil {
		rates = uniqueRates(rates, tx.Rates)
	}
	if tx.PackagedRates != nil {
		rates = replaceRates(rates, tx.PackagedRates.rates(), false)
	}
	if tx.PriceList != nil {
		rates = replaceRates(rates, tx.PriceList.rates(), true)
	}
	return rates
}

func applyControl(c *control, tx transaction) {
	if tx.Control != nil {
		old := *c
		*c = *tx.Control
		if c.Sources == nil {
			c.Sources = old.Sources
		}
		if c.JobIndex == nil {
			c.JobIndex = old.JobIndex
		}
		if c.Candidates == nil {
			c.Candidates = old.Candidates
		}
		if c.Rates == nil {
			c.Rates = old.Rates
		}
		if c.Collections == nil {
			c.Collections = old.Collections
		}
		if c.CompletedCollections == nil {
			c.CompletedCollections = old.CompletedCollections
		}
		if c.SessionItems == nil {
			c.SessionItems = old.SessionItems
		}
		if c.Bindings == nil {
			c.Bindings = old.Bindings
		}
		if c.Epoch != old.Epoch {
			c.Collections = map[string]CollectionRequest{}
			c.CompletedCollections = map[string]time.Time{}
		}
	}
	if !tx.At.IsZero() {
		c.RecordedAt = tx.At
	}
	c.Rates = applyRates(c.Rates, tx)
	if tx.Collection != nil {
		if c.Collections == nil {
			c.Collections = map[string]CollectionRequest{}
		}
		c.Collections[tx.Collection.ID] = *tx.Collection
	}
	if tx.CollectionDone != "" {
		delete(c.Collections, tx.CollectionDone)
		if c.CompletedCollections == nil {
			c.CompletedCollections = map[string]time.Time{}
		}
		c.CompletedCollections[tx.CollectionDone] = tx.At
	}
	if tx.Job != nil {
		if c.JobIndex == nil {
			c.JobIndex = map[string]jobIndex{}
		}
		j := tx.Job
		if j.State == "pending" {
			for id, old := range c.JobIndex {
				if id != j.ID && old.Epoch == j.Epoch && old.Project == j.Project && old.SessionID == j.SessionID && old.Provider == j.Provider && old.SessionRef == j.SessionRef && old.InputRevision < j.InputRevision && oneOf(old.State, "pending", "failed", "running") {
					old.State = "stale"
					c.JobIndex[id] = old
					if c.PendingJobs > 0 {
						c.PendingJobs--
					}
				}
			}
		}
		c.JobIndex[j.ID] = jobIndex{NotBefore: j.NotBefore, ClaimedAt: j.ClaimedAt, LastError: j.LastError, SessionRef: j.SessionRef, Provider: j.Provider, Attempts: j.Attempts, Epoch: j.Epoch, SessionID: j.SessionID, Project: j.Project, InputRevision: j.InputRevision, State: j.State, CreatedAt: j.CreatedAt}
	}
	var changed *patch
	if tx.Correction != nil {
		changed = &tx.Correction.After
	}
	if tx.Patch != nil {
		changed = tx.Patch
	}
	if changed != nil {
		if c.Bindings == nil {
			c.Bindings = map[string]Allocation{}
		}
		if c.SessionItems == nil {
			c.SessionItems = map[string]string{}
		}
		for key, a := range changed.Bindings {
			if a == nil {
				delete(c.Bindings, key)
			} else {
				c.Bindings[key] = *a
			}
		}
		for key, item := range changed.SessionItems {
			if item == nil {
				delete(c.SessionItems, key)
			} else {
				c.SessionItems[key] = *item
			}
		}
		if c.Candidates == nil {
			c.Candidates = map[string]WorkItem{}
		}
		for id, item := range changed.Items {
			if item == nil || item.AliasOf != "" {
				delete(c.Candidates, id)
			} else {
				c.Candidates[id] = *item
			}
		}
	}
	for _, o := range tx.Observations {
		c.Observations++
		if c.Earliest == nil || o.SourceTime.Before(*c.Earliest) {
			t := o.SourceTime
			c.Earliest = &t
		}
	}
	if tx.Source != nil {
		if c.Sources == nil {
			c.Sources = map[string]SourceState{}
		}
		c.Sources[tx.Source.Key] = *tx.Source
	}
}
func apply(st *state, tx transaction) {
	applyControl(&st.Head.Control, tx)
	for _, o := range tx.Observations {
		if old, ok := st.Observations[o.ID]; !ok {
			st.Observations[o.ID] = o
		} else if !sameUsage(old, o) {
			old.Overlap = "conflicting_observation_id"
			st.Observations[o.ID] = old
		}
		if o.TurnID != "" {
			if binding, ok := st.Head.Control.Bindings[bindingKey(o.Epoch, o.Provider, o.Project, scopedSession(o.SessionRef, o.SessionID), o.TurnID)]; ok {
				key := canonicalKey(o)
				if _, assigned := st.Allocations[key]; !assigned {
					binding.ObservationID = o.ID
					st.Allocations[key] = binding
				}
			}
		}
	}
	if tx.Correction != nil {
		c := *tx.Correction
		applyPatch(st, c.After)
		st.Corrections[c.ID] = c
		st.Operations[c.ID] = c.Result
	}
	if tx.Patch != nil {
		applyPatch(st, *tx.Patch)
	}
	if tx.Job != nil {
		// Transfer checkpoints exclude jobs queued on the source machine.
		if st.Jobs == nil {
			st.Jobs = make(map[string]Job)
		}
		if tx.Job.State == "pending" {
			for id, old := range st.Jobs {
				if id != tx.Job.ID && old.Epoch == tx.Job.Epoch && old.Project == tx.Job.Project && old.SessionID == tx.Job.SessionID && old.Provider == tx.Job.Provider && old.SessionRef == tx.Job.SessionRef && old.InputRevision < tx.Job.InputRevision && oneOf(old.State, "pending", "failed", "running") {
					old.State = "stale"
					old.Context = ""
					old.Candidates = nil
					st.Jobs[id] = old
				}
			}
		}
		st.Jobs[tx.Job.ID] = *tx.Job
	}
	if tx.Suggestion != nil {
		st.Suggestions[tx.Suggestion.JobID] = *tx.Suggestion
	}
	if tx.Result != nil {
		st.Operations[tx.OperationID] = *tx.Result
	}
	st.Rates = applyRates(st.Rates, tx)
	if tx.Backfill != nil {
		applyBackfill(st, tx.Backfill)
	}
	if tx.CacheSplit != nil {
		applyCacheSplit(st, tx.CacheSplit)
	}
}
func applyPatch(st *state, p patch) {
	for k, v := range p.Items {
		if v == nil {
			delete(st.Items, k)
		} else {
			st.Items[k] = *v
		}
	}
	for k, v := range p.Allocations {
		if v == nil {
			delete(st.Allocations, k)
		} else {
			st.Allocations[k] = *v
		}
	}
}

// checkpointStamp names the authoritative checkpoint without opening the
// store: checkpoint.ref's stamp, or a legacy checkpoint file's size and time.
func (s *Store) checkpointStamp() string {
	if ref, ok, err := s.readRef(); err != nil {
		return ""
	} else if ok {
		return ref.Stamp
	}
	info, err := os.Lstat(filepath.Join(s.dir, "checkpoint.json.gz"))
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}
