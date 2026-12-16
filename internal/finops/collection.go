package finops

import (
	"path/filepath"
	"sort"
)

func (s *Store) EnqueueCollection(req CollectionRequest) (err error) {
	defer func() { s.noteFailure(err) }()
	return s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		c := h.Control
		if err = checkEpoch(c, req.Epoch); err != nil {
			return err
		}
		if req.Kind == "" {
			req.Kind = "source"
		}
		if !oneOf(req.Kind, "source", "prompt", "observation") {
			return ErrInvalid
		}
		if req.SourceMissing && (req.Kind != "source" || req.Size != -1 || req.Path == "") {
			return ErrInvalid
		}
		if len(req.Context) > 8192 || (req.SessionRef != "" && !validSessionRef(req.SessionRef)) || req.Context != "" && req.EvidencePolicy != "capture_permitted_nonprivate" {
			return ErrInvalid
		}
		if req.Kind == "observation" && (req.Observation == nil || req.Observation.Epoch != req.Epoch) {
			return ErrInvalid
		}
		if !validID(req.ID) || !validID(req.Provider) || !validID(req.SessionID) || len(req.Path) > 4096 || len(req.Checkout) > 4096 || len(req.FileIdentity) > 512 || (req.Path != "" && !filepath.IsAbs(req.Path)) || (req.Kind == "source" && req.Size >= 0 && (req.Path == "" || req.FileIdentity == "")) || !(filepath.IsAbs(req.Checkout) || req.Kind == "observation" && req.Checkout == "") || req.Size < -1 || req.ObservedAt.IsZero() {
			return ErrInvalid
		}
		// The descriptor's time becomes its rows' recorded time and a new
		// source's origin, so it gets the same upper bound as a row's.
		if latest := s.now().UTC().Add(sourceTimeTolerance); req.ObservedAt.After(latest) {
			req.ObservedAt = latest
		}
		if req.ObservedAt.Before(c.Settings.EnabledAt) || req.ObservedAt.Before(s.retentionCutoff()) {
			return ErrEpoch
		}
		if _, ok := c.Collections[req.ID]; ok {
			return nil
		}
		if _, ok := c.CompletedCollections[req.ID]; ok {
			return nil
		}
		if len(c.Collections) >= MaxPendingCollections || len(c.CompletedCollections) >= 20000 {
			return ErrCapacity
		}
		req.Sequence = h.Sequence + 1
		_, err = s.append(h, transaction{Kind: "collection_request", Collection: &req})
		return err
	})
}

// MaxPendingCollections bounds the queue of collection requests, so a reader
// asking for this many sees every one of them.
const MaxPendingCollections = 1024

func (s *Store) PendingCollections(epoch uint64, limit int) ([]CollectionRequest, error) {
	out := []CollectionRequest{}
	if limit == 0 {
		limit = 32
	}
	if limit < 1 || limit > MaxPendingCollections {
		return out, ErrInvalid
	}
	err := s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		if err = checkEpoch(h.Control, epoch); err != nil {
			return err
		}
		for _, req := range h.Control.Collections {
			if req.Epoch == epoch {
				out = append(out, req)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Sequence < out[j].Sequence })
		if len(out) > limit {
			out = out[:limit]
		}
		return nil
	})
	return out, err
}
func (s *Store) CompleteCollection(epoch uint64, id string) error {
	return s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		if err = checkEpoch(h.Control, epoch); err != nil {
			return err
		}
		if !validID(id) {
			return ErrInvalid
		}
		if _, ok := h.Control.CompletedCollections[id]; ok {
			return nil
		}
		req, ok := h.Control.Collections[id]
		if !ok || req.Epoch != epoch {
			return ErrInvalid
		}
		_, err = s.append(h, transaction{Kind: "collection_complete", CollectionDone: id, At: s.now().UTC()})
		return err
	})
}
