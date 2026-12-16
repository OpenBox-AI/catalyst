package finops

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

func bindingKey(epoch uint64, provider, project, session, turn string) string {
	return fmt.Sprintf("%d:%s:%s:%s:%s", epoch, provider, project, session, turn)
}
func (s *Store) Enqueue(j Job) error {
	return s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		c := h.Control
		if err = checkEpoch(c, j.Epoch); err != nil {
			return err
		}
		if j.Context != "" && j.EvidencePolicy != "capture_permitted_nonprivate" {
			return ErrInvalid
		}
		if j.SessionRef != "" && !validSessionRef(j.SessionRef) {
			return ErrInvalid
		}
		if !validID(j.Provider) {
			return ErrInvalid
		}
		if !validID(j.ID) || !validID(j.SessionID) || !validID(j.Project) || len(j.Context) > 8192 || len(j.Candidates) > 20 || len(j.ObservationIDs) > 256 {
			return ErrInvalid
		}
		if _, ok := c.JobIndex[j.ID]; ok {
			return nil
		}
		var latest uint64
		for _, old := range c.JobIndex {
			if old.Epoch == j.Epoch && old.SessionID == j.SessionID && old.Project == j.Project && old.Provider == j.Provider && old.SessionRef == j.SessionRef && old.InputRevision > latest {
				latest = old.InputRevision
			}
		}
		if j.InputRevision == 0 {
			j.InputRevision = latest + 1
		} else if j.InputRevision <= latest {
			return ErrConflict
		}
		if j.CorrectionRevision != c.Revision {
			return ErrConflict
		}
		for _, candidate := range j.Candidates {
			existing, ok := c.Candidates[candidate.ID]
			if !ok || existing.Project != j.Project || existing.AliasOf != "" {
				return ErrInvalid
			}
		}
		if id := c.SessionItems[bindingKey(j.Epoch, j.Provider, j.Project, scopedSession(j.SessionRef, j.SessionID), "")]; id != "" {
			if current, ok := c.Candidates[id]; ok {
				j.CurrentItemID = id
				j.CurrentTitle = current.Title
			}
		}
		if len(j.Candidates) == 0 {
			for _, item := range c.Candidates {
				if item.Project == j.Project && item.AliasOf == "" {
					j.Candidates = append(j.Candidates, item)
				}
			}
			sort.Slice(j.Candidates, func(i, k int) bool { return j.Candidates[i].UpdatedAt.After(j.Candidates[k].UpdatedAt) })
			if len(j.Candidates) > 20 {
				j.Candidates = j.Candidates[:20]
			}
		}
		// Explicit memberships require authority validation; the prompt hook uses
		// native TurnID and no observation IDs, keeping enqueue independent of history.
		if len(j.ObservationIDs) > 0 {
			st, e := s.loadState(0)
			if e != nil {
				return e
			}
			for _, id := range j.ObservationIDs {
				if o, ok := st.Observations[id]; !ok || o.Project != j.Project || o.SessionID != j.SessionID || o.SessionRef != j.SessionRef || o.Provider != j.Provider || o.Purpose != "coding" {
					return ErrInvalid
				}
			}
		}
		if len(c.JobIndex) >= 10000 {
			return ErrCapacity
		}
		j.CreatedAt = s.now().UTC()
		j.NotBefore = j.CreatedAt.Add(2 * time.Second)
		j.State = "pending"
		j.ClaimedAt = nil
		j.Attempts = 0
		j.AttemptIDs = nil
		c.PendingJobs++
		_, err = s.append(h, transaction{Kind: "job", Control: controlUpdate(c), Job: &j})
		return err
	})
}
func (s *Store) ClaimJob(session string, epoch uint64) (*Job, error) {
	var out *Job
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		c := st.Head.Control
		if err = checkEpoch(c, epoch); err != nil {
			return err
		}
		now := s.now().UTC()
		var chosen *Job
		for _, j := range st.Jobs {
			if j.Epoch != epoch || DispatchKey(j.SessionRef, j.Provider, j.Project, j.SessionID) != session {
				continue
			}
			if j.State == "running" && j.ClaimedAt != nil && now.Sub(*j.ClaimedAt) < 15*time.Second {
				return nil
			}
			if j.State == "completed" || j.State == "abstained" || j.State == "stale" || j.Attempts >= 2 || now.Before(j.NotBefore) {
				continue
			}
			if chosen == nil || j.InputRevision > chosen.InputRevision {
				copy := j
				chosen = &copy
			}
		}
		if chosen == nil {
			return nil
		}
		for _, j := range st.Jobs {
			if j.Epoch == epoch && DispatchKey(j.SessionRef, j.Provider, j.Project, j.SessionID) == session && j.InputRevision > chosen.InputRevision && j.Project == chosen.Project && j.Provider == chosen.Provider && j.SessionRef == chosen.SessionRef {
				return nil
			}
		}
		if chosen.CorrectionRevision != c.Revision {
			chosen.State = "stale"
			c.PendingJobs--
			p := s.fallbackPatch(st, *chosen, "", "", "")
			_, err = s.append(st.Head, transaction{Kind: "job", Control: controlUpdate(c), Job: chosen, Patch: &p})
			return err
		}
		chosen.State = "running"
		chosen.ClaimedAt = &now
		_, err = s.append(st.Head, transaction{Kind: "job", Job: chosen})
		if err == nil {
			out = chosen
		}
		return err
	})
	return out, err
}

// RegisterAttempt is called immediately before each real provider dispatch,
// including scheduler retries. A duplicate attempt ID consumes no new slot.
func (s *Store) RegisterAttempt(jobID string, epoch uint64, attemptID string) (Job, error) {
	var out Job
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		c := st.Head.Control
		if err = checkEpoch(c, epoch); err != nil {
			return err
		}
		j, ok := st.Jobs[jobID]
		if !ok || j.Epoch != epoch {
			return ErrEpoch
		}
		if j.State != "running" || !validID(attemptID) {
			return ErrInvalid
		}
		for _, id := range j.AttemptIDs {
			if id == attemptID {
				out = j
				return nil
			}
		}
		if j.Attempts >= 2 {
			return fmt.Errorf("%w: provider execution limit", ErrConflict)
		}
		now := s.now().UTC()
		if j.Attempts == 0 {
			for _, other := range st.Jobs {
				if other.ID != j.ID && other.Epoch == epoch && DispatchKey(other.SessionRef, other.Provider, other.Project, other.SessionID) == DispatchKey(j.SessionRef, j.Provider, j.Project, j.SessionID) && other.ClaimedAt != nil && other.Attempts > 0 && now.Sub(*other.ClaimedAt) < 30*time.Second {
					return fmt.Errorf("%w: dispatch cooldown", ErrConflict)
				}
			}
		}
		j.Attempts++
		j.AttemptIDs = append(j.AttemptIDs, attemptID)
		j.ClaimedAt = &now
		_, err = s.append(st.Head, transaction{Kind: "attempt", Job: &j})
		out = j
		return err
	})
	return out, err
}
func (s *Store) FinishJob(result JobResult) error {
	return s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		c := st.Head.Control
		if result.Epoch != c.Epoch {
			return ErrEpoch
		}
		j, ok := st.Jobs[result.JobID]
		if !ok || j.Epoch != result.Epoch {
			return ErrEpoch
		}
		if j.State == "completed" || j.State == "abstained" {
			return nil
		}
		if !oneOf(result.State, "failed", "abstained", "stale") {
			return ErrInvalid
		}
		j.State = result.State
		j.LastError = ""
		if oneOf(result.Error, "capture_unavailable", "context_too_large", "classification_unavailable", "queue_expired", "default_model_missing", "result_stale") {
			j.LastError = result.Error
		}
		j.NotBefore = s.now().UTC().Add(60 * time.Second)
		if result.State != "failed" || j.Attempts >= 2 {
			if c.PendingJobs > 0 {
				c.PendingJobs--
			}
		}
		// Usage is assigned now; a retry that later classifies the prompt
		// replaces this provisional choice.
		p := s.fallbackPatch(st, j, "", "", "")
		_, err = s.append(st.Head, transaction{Kind: "job", Control: controlUpdate(c), Job: &j, Patch: &p})
		return err
	})
}

const (
	// jobDeadline is how long a queued prompt may wait for a classification
	// before the catch-up pass finishes its job: a worker that never gets to
	// it (the session stays blocked, the model stays missing) would otherwise
	// keep it pending, its session busy and its usage unassigned forever.
	jobDeadline = 30 * time.Minute
	// jobClaimLapse is how long after its last claim or attempt a running job
	// is presumed abandoned by a worker that died. A call is capped far below.
	jobClaimLapse = 2 * time.Minute
)

// countsPending reports whether Status counts a job as pending: unfinished
// and still dispatchable.
func countsPending(j Job, epoch uint64) bool {
	return j.Epoch == epoch && j.Attempts < 2 && oneOf(j.State, "pending", "running", "failed")
}

// deadEnd reports whether no worker will ever finish j, and the terminal
// state and error it finishes with: a running job with both attempts spent
// (ClaimJob never picks it again) fails; any other unfinished job past
// jobDeadline abstains, keeping the error it last failed with. A job claimed
// or attempted within jobClaimLapse is live.
func deadEnd(j Job, epoch uint64, now time.Time) (string, string, bool) {
	if j.Epoch != epoch || !oneOf(j.State, "pending", "running", "failed") || j.State == "failed" && j.Attempts >= 2 {
		return "", "", false
	}
	if j.ClaimedAt != nil && now.Sub(*j.ClaimedAt) < jobClaimLapse {
		return "", "", false
	}
	code := func(fallback string) string {
		if j.LastError != "" {
			return j.LastError
		}
		return fallback
	}
	switch {
	case j.Attempts >= 2:
		return "failed", code("classification_unavailable"), true
	case now.Sub(j.CreatedAt) >= jobDeadline:
		return "abstained", code("queue_expired"), true
	}
	return "", "", false
}

// finishDeadJob finishes the first dead-end job (deadEnd), in ID order, as
// FinishJob would: its usage is assigned by the fallback and the pending
// count is recounted from the jobs. It reports whether it wrote one.
func (s *Store) finishDeadJob(st state) (bool, error) {
	now := s.now().UTC()
	c := st.Head.Control
	ids := make([]string, 0, len(st.Jobs))
	for id := range st.Jobs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		j := st.Jobs[id]
		state, code, dead := deadEnd(j, c.Epoch, now)
		if !dead {
			continue
		}
		p := s.fallbackPatch(st, j, "", "", "")
		j.State, j.LastError, j.NotBefore = state, code, now
		pending := 0
		for _, other := range st.Jobs {
			if other.ID == j.ID {
				other = j
			}
			if countsPending(other, c.Epoch) {
				pending++
			}
		}
		c.PendingJobs = pending
		tx := transaction{Kind: "job", Control: controlUpdate(c), Job: &j, Patch: &p}
		if raw, err := json.Marshal(tx); err != nil || len(raw) > MaxRecordBytes/2 {
			// Finish it without assigning its usage; the catch-up does that.
			tx.Patch = nil
		}
		if _, err := s.append(st.Head, tx); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}
func (s *Store) ApplySuggestion(result SuggestionResult) error {
	return s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		c := st.Head.Control
		if err = checkEpoch(c, result.Epoch); err != nil {
			return err
		}
		j, ok := st.Jobs[result.JobID]
		if !ok || j.Epoch != result.Epoch {
			return ErrEpoch
		}
		if j.State == "completed" || j.State == "abstained" {
			return nil
		}
		if result.InputRevision != j.InputRevision || result.CorrectionRevision != j.CorrectionRevision || result.CorrectionRevision != c.Revision {
			return ErrConflict
		}
		for _, other := range st.Jobs {
			if other.Project == j.Project && other.SessionID == j.SessionID && other.Epoch == j.Epoch && other.InputRevision > j.InputRevision && other.Provider == j.Provider && other.SessionRef == j.SessionRef {
				return ErrConflict
			}
		}
		if !oneOf(result.Confidence, "low", "medium", "high", "unknown") || len(result.EvidenceRefs) > 20 || len(result.Model) > 128 || len(result.OperationVersion) > 128 {
			return ErrInvalid
		}
		for _, ref := range result.EvidenceRefs {
			allowed := ref == j.ID || ref == j.TurnID
			for _, id := range j.ObservationIDs {
				if ref == id {
					allowed = true
				}
			}
			if !validID(ref) || !allowed {
				return ErrInvalid
			}
		}
		p := newPatch()
		// A confident title that names nothing beyond the project is no
		// classification of the work: the prompt fallback names it instead.
		if validTitle(result.Title) && uninformativeTitle(result.Title, projectLabels(st)[j.Project]) {
			result.Title, result.Status = "", "abstained"
		}
		if result.Status == "abstained" || result.Type == "unknown" || result.Confidence == "low" || result.Confidence == "unknown" {
			result.Status = "abstained"
			j.State = "abstained"
			// What the classifier still said types and labels the fallback.
			p = s.fallbackPatch(st, j, result.Title, result.Type, result.Activity)
		} else {
			if !validTitle(result.Title) || !validType(result.Type) || !validActivity(result.Activity) {
				return ErrInvalid
			}
			if result.ContinuationID != "" {
				allowed := false
				for _, candidate := range j.Candidates {
					if candidate.ID == result.ContinuationID {
						allowed = true
					}
				}
				// Work folded since the job was queued continues as its survivor.
				result.ContinuationID = survivingItem(st.Items, result.ContinuationID)
				target, ok := st.Items[result.ContinuationID]
				if !allowed || !ok || target.Project != j.Project || target.AliasOf != "" {
					return ErrInvalid
				}
			}
			current := survivingItem(st.Items, j.CurrentItemID)
			id := "suggested-" + digest([]byte(j.ID))[:24]
			item := WorkItem{ID: id, Project: j.Project, Title: result.Title, Type: result.Type, Status: "in_progress", Provenance: "provisional", Revision: c.Revision, CreatedAt: s.now().UTC(), UpdatedAt: s.now().UTC(), TitleSource: "model"}
			if result.ContinuationID != "" && result.ContinuationID == current {
				existing, ok := st.Items[current]
				if !ok || existing.Project != j.Project || existing.AliasOf != "" {
					return ErrConflict
				}
				id = existing.ID
				item = cloneWorkItem(existing)
			} else if same, ok := sameTitleItem(st, p, j.Project, result.Title); ok {
				id = same.ID
				item = cloneWorkItem(same)
			} else if earlier, ok := st.Items[fallbackID(j.ID)]; ok && earlier.AliasOf == "" && earlier.Provenance == "provisional" {
				// A retry that classifies the prompt names the work this job's
				// failure created, rather than leaving it behind empty.
				id = earlier.ID
				item = cloneWorkItem(earlier)
				item.Title, item.Type, item.UpdatedAt, item.TitleSource, item.TitleAt = result.Title, result.Type, s.now().UTC(), "model", nil
			}
			bindSession(&item, j.SessionRef, j.Provider, "provisional", s.now().UTC())
			p.Items[id] = &item
			// A classification that names no single activity ("mixed",
			// "unknown") takes the work's or session's dominant one, else the
			// prompt's words, else its type's. The suggestion keeps the
			// model's own answer.
			activity := newLabelIndex(st).activity(result.Activity, id, labelSession(j.Provider, j.SessionRef, j.SessionID), result.Type, projectLabels(st)[j.Project], result.Title, gatedPrompt(j))
			p.SessionItems[bindingKey(j.Epoch, j.Provider, j.Project, scopedSession(j.SessionRef, j.SessionID), "")] = &id
			// Cross-session continuation is proposed only; an explicit developer mutation merges it.
			for _, o := range st.Observations {
				selected := false
				for _, oid := range j.ObservationIDs {
					if oid == o.ID {
						selected = true
						break
					}
				}
				if j.TurnID != "" && o.TurnID == j.TurnID {
					selected = true
				}
				if !selected || o.Project != j.Project || o.SessionID != j.SessionID || o.SessionRef != j.SessionRef || o.Provider != j.Provider || o.Purpose != "coding" {
					continue
				}
				key := canonicalKey(o)
				if a, ok := st.Allocations[key]; ok && a.Provenance == "developer" {
					continue
				}
				a := Allocation{ObservationID: o.ID, WorkItemID: id, Activity: activity, Provenance: "provisional"}
				p.Allocations[key] = &a
			}
			if j.TurnID != "" {
				p.Bindings[bindingKey(j.Epoch, j.Provider, j.Project, scopedSession(j.SessionRef, j.SessionID), j.TurnID)] = &Allocation{WorkItemID: id, Activity: activity, Provenance: "provisional"}
			}
			result.WorkItemID = id
			result.Status = "proposed"
			j.State = "completed"
		}
		j.Context = ""
		j.Candidates = nil
		if c.PendingJobs > 0 {
			c.PendingJobs--
		}
		_, err = s.append(st.Head, transaction{Kind: "suggestion", Control: controlUpdate(c), Job: &j, Suggestion: &result, Patch: &p})
		return err
	})
}
func (s *Store) PendingSessions(epoch uint64) ([]string, error) {
	out := []string{}
	err := s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		if err = checkEpoch(h.Control, epoch); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, j := range h.Control.JobIndex {
			key := DispatchKey(j.SessionRef, j.Provider, j.Project, j.SessionID)
			if j.Epoch == epoch && j.Attempts < 2 && !s.now().Before(j.NotBefore) && oneOf(j.State, "pending", "running", "failed") && !seen[key] {
				out = append(out, key)
				seen[key] = true
			}
		}
		sort.Strings(out)
		return nil
	})
	return out, err
}

// LegacyDispatchKeys conservatively blocks only related unlinked jobs when a
// queued descriptor's checkout no longer resolves to a project.
func (s *Store) LegacyDispatchKeys(epoch uint64, provider, native string) ([]string, error) {
	keys := []string{}
	err := s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		if err = checkEpoch(h.Control, epoch); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, j := range h.Control.JobIndex {
			if j.Epoch != epoch || j.SessionRef != "" || j.Provider != provider || j.SessionID != native {
				continue
			}
			key := DispatchKey("", provider, j.Project, native)
			if !seen[key] {
				keys = append(keys, key)
				seen[key] = true
			}
		}
		return nil
	})
	return keys, err
}
