package finops

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
)

func dimensions(t Tokens) []*int64 {
	return []*int64{t.Input, t.Output, t.CacheRead, t.CacheWrite, t.Reasoning, t.Total}
}
func emptyTokens(t Tokens) bool {
	for _, p := range dimensions(t) {
		if p != nil {
			return false
		}
	}
	return true
}
func addKnown(v ...*int64) *int64 {
	var n int64
	for _, p := range v {
		if p == nil || *p < 0 || n > math.MaxInt64-*p {
			return nil
		}
		n += *p
	}
	return Ptr(n)
}

// Normalize preserves the native counters and does not manufacture missing zeroes.
func Normalize(o Observation) (Observation, error) {
	if emptyTokens(o.Raw) {
		o.Raw = o.Tokens
	}
	for _, p := range dimensions(o.Raw) {
		if p != nil && *p < 0 {
			return o, fmt.Errorf("%w: negative token count", ErrInvalid)
		}
		if p != nil && *p > MaxSafeInteger {
			return o, ErrNumericRange
		}
	}
	if emptyTokens(o.Raw) {
		o.Raw = o.Tokens
	}
	t := o.Raw
	switch o.CacheSemantics {
	case "subset":
		if t.Input != nil && t.CacheRead != nil {
			if *t.CacheRead > *t.Input {
				o.Issues = append(o.Issues, "cached_input_exceeds_input")
				o.Overlap = "inconsistent_usage"
				t.Input = nil
			} else {
				t.Input = Ptr(*t.Input - *t.CacheRead)
			}
		}
		// Cache writes are not separately charged by subset-input providers.
		t.Total = addKnown(o.Raw.Input, o.Raw.Output)
	case "separate":
		t.Total = addKnown(t.Input, t.Output, t.CacheRead, t.CacheWrite)
	default:
		t.Total = addKnown(t.Input, t.Output)
		if t.CacheRead != nil || t.CacheWrite != nil {
			t.Total = nil
			o.Issues = append(o.Issues, "unknown_cache_semantics")
		}
	}
	if t.Total == nil && o.Raw.Total != nil && o.Overlap == "" {
		t.Total = o.Raw.Total
	}
	if o.Raw.Total != nil && t.Total != nil && *o.Raw.Total != *t.Total {
		o.Issues = append(o.Issues, "inconsistent_reported_total")
	}
	if t.Reasoning != nil && t.Output != nil && *t.Reasoning > *t.Output {
		o.Issues = append(o.Issues, "reasoning_exceeds_output")
	}
	for _, p := range dimensions(t) {
		if p != nil && *p > MaxSafeInteger {
			return o, ErrNumericRange
		}
	}
	// A split that cannot describe these cache writes is dropped, never
	// trusted: the call is still recorded, only its cache writes go unpriced.
	if h := o.CacheWrite1h; h != nil && (o.CacheSemantics != "separate" || *h < 0 || o.Raw.CacheWrite == nil || *h > *o.Raw.CacheWrite) {
		o.CacheWrite1h = nil
		o.Issues = append(o.Issues, "cache_write_split_inconsistent")
	}
	o.Tokens = t
	return o, nil
}

// sourceTimeTolerance is how far a source clock may run ahead of the moment
// its row was recorded before the row's time is no longer trusted.
const sourceTimeTolerance = time.Hour

// stampSourceTime gives every row the one time that folding, the retention
// drop and day grouping all read. The recorded time is first bounded by the
// store's clock, so a hook that ran under a clock since corrected cannot date
// a row into the future. A missing source time takes the recorded time. So
// does one running ahead of it beyond the tolerance, and that row becomes
// uncertain: a re-delivery is stamped afresh, so after the first copy was
// folded it would otherwise count again.
func stampSourceTime(o *Observation, now time.Time) {
	if latest := now.Add(sourceTimeTolerance); o.ObservedAt.After(latest) {
		o.ObservedAt = latest
	}
	issue := ""
	switch {
	case o.SourceTime.IsZero():
		issue = "source_time_unreported"
	case o.SourceTime.After(o.ObservedAt.Add(sourceTimeTolerance)):
		issue = "source_time_after_recording"
		if o.Overlap == "" {
			o.Overlap = issue
		}
	default:
		return
	}
	o.SourceTime = o.ObservedAt
	if !slices.Contains(o.Issues, issue) {
		o.Issues = append(o.Issues, issue)
	}
}
func validateObservation(o Observation) error {
	if o.SessionRef != "" && !validSessionRef(o.SessionRef) {
		return ErrInvalid
	}
	if !validID(o.ID) || !validID(o.Provider) || !validID(o.Project) || !validID(o.SessionID) || !validID(o.SourceID) {
		return fmt.Errorf("%w: observation identity required", ErrInvalid)
	}
	for _, id := range []string{o.Tool, o.Checkout, o.RunID, o.ParentID, o.Lane, o.NativeID, o.CanonicalID, o.WindowID, o.TurnID, o.Model, o.Evidence, o.Overlap, o.Supersedes} {
		if len(id) > 1024 || strings.ContainsRune(id, 0) {
			return ErrInvalid
		}
	}
	if o.SourceTime.IsZero() || o.ObservedAt.IsZero() {
		return fmt.Errorf("%w: observation timestamps required", ErrInvalid)
	}
	if o.Purpose != "coding" && o.Purpose != "openbox_analysis" {
		return ErrInvalid
	}
	switch o.Granularity {
	case "call", "turn", "window", "session":
	case "observation":
		if o.Overlap == "" {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	for _, m := range []*Money{o.Reported, o.Estimate} {
		if m != nil && m.Nanos > MaxSafeInteger {
			return ErrNumericRange
		}
		if m != nil && (m.Nanos < 0 || len(m.Currency) != 3 || len(m.Source) > 1024 || len(m.RateVersion) > 128) {
			return ErrInvalid
		}
		if m != nil && m.CacheReadNanos != nil && (*m.CacheReadNanos < 0 || *m.CacheReadNanos > m.Nanos) {
			return ErrInvalid
		}
	}
	return nil
}
func (s *Store) Record(o Observation) (err error) {
	defer func() { s.noteFailure(err) }()
	return s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		if err = checkEpoch(h.Control, o.Epoch); err != nil {
			return err
		}
		if o.ObservedAt.IsZero() {
			o.ObservedAt = s.now().UTC()
		}
		stampSourceTime(&o, s.now().UTC())
		if o.SourceTime.Before(h.Control.Settings.EnabledAt) {
			return fmt.Errorf("%w: observation predates enablement", ErrInvalid)
		}
		// Usage older than retention may already be folded into an aggregate
		// (an earlier revision of the same unit, say); recording it raw again
		// would count it twice. It is dropped, as a source update drops it,
		// and the ledger is marked partial so totals disclose the loss.
		if o.SourceTime.Before(s.retentionCutoff()) {
			if h.Control.Partial {
				return nil
			}
			c := h.Control
			c.Partial = true
			_, err = s.append(h, transaction{Kind: "retention_gap", Control: controlUpdate(c)})
			return err
		}
		if o.Purpose == "" {
			o.Purpose = "coding"
		}
		if err = validateObservation(o); err != nil {
			return err
		}
		o, err = Normalize(o)
		if err != nil {
			return err
		}
		if o.Estimate == nil {
			o.Estimate = Estimate(o, h.Control.Rates)
		}
		if o.Estimate != nil && o.Estimate.Nanos > MaxSafeInteger {
			return ErrNumericRange
		}
		_, err = s.append(h, transaction{Kind: "observations", Observations: []Observation{o}})
		return err
	})
}
func (s *Store) Source(key string) (SourceState, error) {
	var out SourceState
	err := s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		out = SourceState{Key: key, Epoch: h.Control.Epoch}
		if v, ok := h.Control.Sources[key]; ok && v.Epoch == h.Control.Epoch {
			out = v
		}
		return nil
	})
	return out, err
}

// Sources are the stored positions of the current epoch.
func (s *Store) Sources() ([]SourceState, error) {
	var out []SourceState
	err := s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		for _, v := range h.Control.Sources {
			if v.Epoch == h.Control.Epoch {
				out = append(out, v)
			}
		}
		return nil
	})
	return out, err
}

// CallSources are the keys of the positions that recorded a chat's calls for
// one agent, or for the chat itself when agentID is empty.
func (s *Store) CallSources(provider, sessionID, agentID string) (map[string]bool, error) {
	out := map[string]bool{}
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		for _, o := range st.Observations {
			if o.Granularity != "observation" && o.Provider == provider && o.SessionID == sessionID && o.ParentID == agentID {
				out[o.SourceID] = true
			}
		}
		return nil
	})
	return out, err
}

// CallFolder is where a call was made.
type CallFolder struct{ Project, Checkout, SessionRef string }

// CallFolders are the folders of a chat's recorded calls, by the agent's own
// call id. A call recorded in several keeps the first.
func (s *Store) CallFolders(provider, sessionID, agentID string) (map[string]CallFolder, error) {
	out := map[string]CallFolder{}
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		first := map[string]Observation{}
		for _, o := range st.Observations {
			if o.NativeID == "" || o.Provider != provider || o.SessionID != sessionID || o.ParentID != agentID || o.Purpose != "coding" {
				continue
			}
			if f, ok := first[o.NativeID]; !ok || o.ObservedAt.Before(f.ObservedAt) || o.ObservedAt.Equal(f.ObservedAt) && o.ID < f.ID {
				first[o.NativeID] = o
				out[o.NativeID] = CallFolder{o.Project, o.Checkout, o.SessionRef}
			}
		}
		return nil
	})
	return out, err
}

func (s *Store) UpdateSource(u SourceUpdate) (err error) {
	defer func() { s.noteFailure(err) }()
	return s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		if err = checkEpoch(h.Control, u.Epoch); err != nil {
			return err
		}
		if !validID(u.Key) || len(u.Cursor) > 4096 || !json.Valid(u.Cursor) {
			return ErrInvalid
		}
		old := h.Control.Sources[u.Key]
		if old.Epoch != u.Epoch {
			old.Revision = 0
		}
		if old.Revision != u.ExpectedRevision {
			return ErrConflict
		}
		obs := make([]Observation, 0, len(u.Observations))
		agedOut := false
		for _, o := range u.Observations {
			if o.Epoch != u.Epoch {
				return ErrEpoch
			}
			if o.ObservedAt.IsZero() {
				o.ObservedAt = s.now().UTC()
			}
			if o.Purpose == "" {
				o.Purpose = "coding"
			}
			stampSourceTime(&o, s.now().UTC())
			if o.SourceTime.Before(h.Control.Settings.EnabledAt) {
				continue
			}
			if o.SourceTime.Before(s.retentionCutoff()) {
				agedOut = true
				continue
			}
			if err = validateObservation(o); err != nil {
				return err
			}
			o, err = Normalize(o)
			if err != nil {
				return err
			}
			if o.Estimate == nil {
				o.Estimate = Estimate(o, h.Control.Rates)
			}
			if o.Estimate != nil && o.Estimate.Nanos > MaxSafeInteger {
				return ErrNumericRange
			}
			obs = append(obs, o)
		}
		source := SourceState{Key: u.Key, Epoch: u.Epoch, Revision: old.Revision + 1, Cursor: u.Cursor}
		tx := transaction{Kind: "source", Source: &source, Observations: obs}
		if agedOut && !h.Control.Partial {
			c := h.Control
			c.Partial = true
			tx.Control = controlUpdate(c)
		}
		_, err = s.append(h, tx)
		return err
	})
}

// ProjectID uses the canonical Git common directory, so sibling worktrees agree.
func ProjectID(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return ProjectIDContext(ctx, path)
}
func ProjectIDContext(ctx context.Context, path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	cmd := gitexec.CommandContext(ctx, "-C", abs, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if out, e := cmd.Output(); e == nil {
		common := strings.TrimSpace(string(out))
		if common != "" {
			if real, e := filepath.EvalSymlinks(common); e == nil {
				return "git:" + digest([]byte(real)), nil
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "dir:" + digest([]byte(abs)), nil
}
