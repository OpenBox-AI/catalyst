package hookflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// FinopsSourceCursor contains no transcript content. The complete prefix hash
// detects middle rewrites as well as same-size replacement and truncate/regrow.
type FinopsSourceCursor struct {
	NewSourceAt    time.Time     `json:"new_source_at,omitempty"`
	NewSourcePath  string        `json:"new_source_path,omitempty"`
	Offset         int64         `json:"offset"`
	Generation     uint64        `json:"generation"`
	FileIdentity   string        `json:"file_identity"`
	PrefixHash     string        `json:"prefix_hash"`
	Baseline       finops.Tokens `json:"baseline"`
	BaselineOffset int64         `json:"baseline_offset,omitempty"`
	Model          string        `json:"model,omitempty"`
	TurnID         string        `json:"turn_id,omitempty"`
	PendingTurnID  string        `json:"pending_turn_id,omitempty"`
	TurnBoundary   int64         `json:"turn_boundary,omitempty"`
	Disabled       bool          `json:"disabled,omitempty"`
	// RetentionFloor marks NewSourceAt as a retention cutoff rather than a
	// session's start: it moves on with time, so it is raised when restored.
	RetentionFloor bool `json:"retention_floor,omitempty"`
	Anchor         bool `json:"-"`
}

type FinopsSource struct {
	Provider, SessionID, SessionRef, RunID, AgentID, TurnID, Checkout, Path string
	StartTurn, NewSession, ChildSweep                                       bool
}

// Parsers retain only native identity, model, timestamps and numbers. Anchor
// scans establish a baseline and return no observations; normal scans stop at
// FinopsSourceBatch observations and advance Offset to the exact consumed byte.
type FinopsSourceParser func([]byte, FinopsSourceCursor) ([]finops.Observation, FinopsSourceCursor)

const FinopsSourceBatch = 16

// childSweepMargin keeps a swept call clear of the retention cutoff, which
// moves on while a sweep runs.
const childSweepMargin = time.Minute

func finopsHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// CollectFinopsSource captures metadata only; the worker reads the source.
func CollectFinopsSource(source FinopsSource, _ FinopsSourceParser) (result FinopsCaptureResult) {
	result.Stage, result.ChildSource = "eligibility", source.AgentID != ""
	defer func() {
		if recover() != nil {
			result.Outcome, result.ErrorClass = "failed", "panic"
		}
	}()
	if lms.InferenceChild() {
		result.Outcome, result.ErrorClass = "skipped", "inference_child"
		return
	}
	if source.SessionID == "" || source.Checkout == "" {
		result.Outcome, result.ErrorClass = "skipped", "missing_scope"
		return
	}
	now := time.Now()
	observedAt := now.UTC()
	deadline := now.Add(finopsCaptureRetryWindow)
	result.Stage = "open_store"
	store, err := openFinopsHookStore()
	if err != nil {
		result.fail(err)
		return
	}
	defer store.Close()
	result.Stage = "status"
	var status finops.Status
	err = retryFinopsCapture(deadline, &result.Attempts, func() error {
		var readErr error
		status, readErr = store.Status()
		return readErr
	})
	if err != nil {
		result.fail(err)
		return
	}
	result.Stage = "scope"
	checkout, err := filepath.Abs(source.Checkout)
	if err != nil {
		result.fail(err)
		return
	}
	if scope, scopeErr := SourceScopeFor(source.Provider, source.SessionID, checkout); scopeErr == nil {
		source.SessionRef = "sref1_" + scope.Key()
		checkout = scope.Checkout
	}
	req := finops.CollectionRequest{ObservedAt: observedAt, SessionRef: source.SessionRef, Kind: "source", Epoch: status.Epoch, Provider: source.Provider, SessionID: source.SessionID, RunID: source.RunID, AgentID: source.AgentID, TurnID: source.TurnID, Checkout: checkout, Size: -1, StartTurn: source.StartTurn, NewSession: source.NewSession}
	result.Stage = "source_metadata"
	if source.Path != "" {
		req.Path, err = filepath.Abs(source.Path)
		if err != nil {
			result.fail(err)
			return
		}
	}
	if req.Path != "" {
		if f, info, err := openFinopsSource(req.Path); err == nil {
			req.FileIdentity, err = sourceFileIdentity(f, info)
			if err == nil {
				req.Size = info.Size()
			}
			_ = f.Close()
		} else {
			req.SourceMissing = os.IsNotExist(err)
		}
	}
	result.SourceReadable, result.SourceMissing = req.Size >= 0, req.SourceMissing
	result.Stage = "enqueue"
	err = enqueueFinopsCollectionBefore(store, req, deadline, &result.Attempts)
	if err != nil {
		result.fail(err)
		return
	}
	result.Outcome = "queued"
	return
}

func enqueueFinopsCollection(store *finops.Store, req finops.CollectionRequest) {
	attempts := 0
	_ = enqueueFinopsCollectionBefore(store, req, time.Now().Add(finopsCaptureRetryWindow), &attempts)
}

func enqueueFinopsCollectionBefore(store *finops.Store, req finops.CollectionRequest, deadline time.Time, attempts *int) error {
	// Freeze the request before retries: a later source window or epoch must
	// never be substituted for the event captured by this invocation.
	if req.ObservedAt.IsZero() {
		req.ObservedAt = time.Now().UTC()
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	req.ID = finopsHash(string(raw))
	return retryFinopsCapture(deadline, attempts, func() error { return store.EnqueueCollection(req) })
}

// ProcessFinopsCollection runs offhook. Errors preserve the queued request.
func ProcessFinopsCollection(ctx context.Context, req finops.CollectionRequest, parse FinopsSourceParser) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	store, err := openFinopsCollectorStore()
	if err != nil {
		return err
	}
	defer store.Close()
	status, err := store.Status()
	if err != nil {
		return err
	}
	if status.Epoch != req.Epoch {
		return finops.ErrEpoch
	}
	project := "unknown"
	if req.Checkout != "" {
		projectCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		project, err = finops.ProjectIDContext(projectCtx, req.Checkout)
		cancel()
		if err != nil {
			return err
		}
	}
	if req.Kind == "prompt" {
		capture, err := devconfig.ResolveContentCaptureFor(req.Provider)
		if err != nil {
			return err
		}
		if !capture || req.Context == "" || project == "unknown" || req.EvidencePolicy != "capture_permitted_nonprivate" {
			return nil
		}
		return store.Enqueue(finops.Job{ID: req.ID, Epoch: req.Epoch, Provider: req.Provider, SessionRef: req.SessionRef, EvidencePolicy: req.EvidencePolicy, SessionID: req.SessionID, TurnID: req.TurnID, Project: project, CorrectionRevision: status.Revision, Context: req.Context})
	}
	if req.Kind == "observation" {
		if req.Observation == nil {
			return finops.ErrInvalid
		}
		o := *req.Observation
		o.Project = project
		o.Checkout = req.Checkout
		o.SessionRef = req.SessionRef
		return store.Record(o)
	}
	if parse == nil {
		return finops.ErrInvalid
	}
	return processFinopsSource(ctx, store, status, project, req, parse)
}

// FinopsChild is one child transcript found beside a session's own.
type FinopsChild struct{ AgentID, Path string }

// ProcessFinopsChildren reads the child transcripts a session's collection
// found beside it, which no child hook may have announced, with one store,
// status and project lookup for all of them. A child whose own request is
// still queued is left to that request, which knows its turn. One child's
// failure records its own gap and does not hold back the others.
func ProcessFinopsChildren(ctx context.Context, parent finops.CollectionRequest, children []FinopsChild, parse FinopsSourceParser) error {
	if len(children) == 0 {
		return nil
	}
	store, err := openFinopsCollectorStore()
	if err != nil {
		return err
	}
	defer store.Close()
	status, err := store.Status()
	if err != nil {
		return err
	}
	if status.Epoch != parent.Epoch {
		return finops.ErrEpoch
	}
	project := "unknown"
	if parent.Checkout != "" {
		projectCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		project, err = finops.ProjectIDContext(projectCtx, parent.Checkout)
		cancel()
		if err != nil {
			return err
		}
	}
	// The oldest queued requests are enough: a child's own request queued
	// behind them is at worst read early, which re-reads collapse.
	pending, err := store.PendingCollections(status.Epoch, 128)
	if err != nil {
		return err
	}
	queued := map[string]bool{}
	for _, p := range pending {
		if p.Provider == parent.Provider && p.SessionID == parent.SessionID && p.AgentID != "" {
			queued[p.AgentID] = true
		}
	}
	for _, c := range children {
		if err := ctx.Err(); err != nil {
			return err
		}
		if queued[c.AgentID] {
			continue
		}
		info, err := os.Lstat(c.Path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		identity, err := FinopsSourceIdentity(c.Path)
		if err != nil {
			continue
		}
		child := parent
		child.AgentID, child.Path, child.Size, child.FileIdentity, child.TurnID, child.StartTurn, child.NewSession, child.ChildSweep = c.AgentID, c.Path, info.Size(), identity, "", false, false, true
		_ = processFinopsSource(ctx, store, status, project, child, parse)
	}
	return ctx.Err()
}

// processFinopsSource reads one native transcript from its stored cursor.
func processFinopsSource(ctx context.Context, store *finops.Store, status finops.Status, project string, req finops.CollectionRequest, parse FinopsSourceParser) error {
	source := FinopsSource{SessionRef: req.SessionRef, Provider: req.Provider, SessionID: req.SessionID, RunID: req.RunID, AgentID: req.AgentID, TurnID: req.TurnID, Checkout: req.Checkout, Path: req.Path, StartTurn: req.StartTurn, NewSession: req.NewSession, ChildSweep: req.ChildSweep}
	key := finopsHash(source.Provider + "\x00" + project + "\x00" + source.SessionID + "\x00" + source.AgentID + "\x00native_transcript" + "\x00" + source.SessionRef)
	state, err := store.Source(key)
	if err != nil {
		return err
	}
	var old FinopsSourceCursor
	if len(state.Cursor) != 0 && json.Unmarshal(state.Cursor, &old) != nil {
		return recordFinopsSourceGap(store, status, source, key, "source_cursor_unreadable")
	}
	// Descriptors queued before local capture became permanent may still say
	// the provider was off; they re-anchor the source as before.
	if req.ProviderDisabled {
		if !old.Disabled {
			old.Disabled = true
			cursor, _ := json.Marshal(old)
			return store.UpdateSource(finops.SourceUpdate{Epoch: status.Epoch, Key: key, ExpectedRevision: state.Revision, Cursor: cursor})
		}
		return nil
	}
	if source.ChildSweep && len(state.Cursor) != 0 && state.Epoch == status.Epoch && !old.Disabled && old.NewSourceAt.IsZero() && old.PendingTurnID == "" && old.FileIdentity == req.FileIdentity && old.Offset == req.Size {
		return nil // read to its end, and unchanged since
	}
	if req.Size < 0 {
		// A known-absent transcript at a fresh session start establishes an
		// empty origin. Permission errors and resumed sessions do not.
		if req.SourceMissing && req.NewSession && source.Path != "" && (len(state.Cursor) == 0 || state.Epoch != status.Epoch) {
			old = FinopsSourceCursor{Generation: old.Generation + 1, NewSourceAt: req.ObservedAt, NewSourcePath: finopsHash(source.Path), TurnID: source.TurnID}
			if source.Provider == "codex" {
				old.Baseline = finops.Tokens{Input: finops.Ptr(0), Output: finops.Ptr(0), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0), Reasoning: finops.Ptr(0), Total: finops.Ptr(0)}
			}
		}
		if req.SourceMissing && !old.Disabled && !old.NewSourceAt.IsZero() && old.NewSourcePath == finopsHash(source.Path) {
			if source.StartTurn && source.TurnID != "" {
				old.TurnID = source.TurnID
			}
			cursor, _ := json.Marshal(old)
			return store.UpdateSource(finops.SourceUpdate{Epoch: status.Epoch, Key: key, ExpectedRevision: state.Revision, Cursor: cursor})
		}
		return recordFinopsSourceGap(store, status, source, key, "source_unavailable")
	}
	raw, identity, err := readFinopsSourceWindow(req.Path, req.Size, req.FileIdentity)
	if err != nil {
		return recordFinopsSourceGap(store, status, source, key, "source_window_unavailable")
	}
	// Partial final records wait for the next append.
	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	fresh := len(state.Cursor) == 0 || state.Epoch != status.Epoch || old.Disabled
	continuous := old.Offset >= 0 && old.Offset <= int64(len(raw)) && old.FileIdentity == identity && old.PrefixHash == finopsHash(string(raw[:max(0, min(old.Offset, int64(len(raw))))]))
	originAt := time.Time{}
	if !fresh && !old.NewSourceAt.IsZero() && old.NewSourcePath == finopsHash(source.Path) {
		originAt = old.NewSourceAt
		if floor := store.RetentionCutoff().Add(childSweepMargin); old.RetentionFloor && originAt.Before(floor) {
			originAt = floor
		}
		if old.Offset == 0 && old.FileIdentity == "" {
			continuous = true
		}
	}
	if fresh && source.ChildSweep {
		// No child hook announced this transcript, so nothing anchored it and
		// none of its calls were counted: read it from its start, keeping only
		// usage the store still records raw, so nothing old marks it partial.
		old = FinopsSourceCursor{Generation: old.Generation + 1}
		fresh, continuous = false, true
		originAt = store.RetentionCutoff()
		if status.Settings.EnabledAt.After(originAt) {
			originAt = status.Settings.EnabledAt
		}
		originAt = originAt.Add(childSweepMargin)
		// Kept in the cursor until the file is read to its end, so a sweep
		// interrupted between batches resumes with the same cutoff.
		old.NewSourceAt, old.NewSourcePath, old.RetentionFloor = originAt, finopsHash(source.Path), true
	}
	if source.StartTurn && source.TurnID != "" && source.TurnID != old.TurnID && source.TurnID != old.PendingTurnID {
		// A second boundary arriving before a backlog drains cannot relabel
		// the earlier units. Keep those unassigned until the newest boundary.
		if old.PendingTurnID != "" {
			old.TurnID = ""
		}
		old.PendingTurnID, old.TurnBoundary = source.TurnID, int64(len(raw))
	}
	// Drain the captured boundary; cancellation preserves the exact cursor.
	pauses := CaptureIntervals()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := old
		var observations []finops.Observation
		if fresh || !continuous {
			_, next = parse(raw, FinopsSourceCursor{Anchor: true})
			next.Generation = old.Generation + 1
			if fresh && source.NewSession && source.Provider == "codex" && next.Baseline.Input == nil && next.Baseline.Output == nil && next.Baseline.Total == nil {
				next.Baseline = finops.Tokens{Input: finops.Ptr(0), Output: finops.Ptr(0), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0), Reasoning: finops.Ptr(0), Total: finops.Ptr(0)}
			}
			next.PendingTurnID, next.TurnBoundary = old.PendingTurnID, old.TurnBoundary
			if !fresh {
				observations = append(observations, finops.Observation{ID: finopsHash(key + ":gap:" + strconv.FormatUint(next.Generation, 10)), Granularity: "observation", Overlap: "generation_continuity_unknown", Evidence: "source_continuity_lost", Issues: []string{"source_replaced_or_rewritten"}})
			}
		} else {
			window := raw
			if old.PendingTurnID != "" && old.TurnBoundary >= old.Offset && old.TurnBoundary < int64(len(raw)) {
				window = raw[:old.TurnBoundary]
			}
			observations, next = parse(window, old)
		}
		if !originAt.IsZero() || pauses.HasIntervals() {
			kept := observations[:0]
			for _, observation := range observations {
				if pauses.Allows(observation.SourceTime) && (originAt.IsZero() ||
					(!observation.SourceTime.IsZero() && !observation.SourceTime.Before(originAt))) {
					kept = append(kept, observation)
				}
			}
			observations = kept
		}
		if next.Offset < old.Offset && continuous || next.Offset < 0 || next.Offset > int64(len(raw)) {
			return errors.New("invalid FinOps source cursor progression")
		}
		next.FileIdentity = identity
		next.PrefixHash = finopsHash(string(raw[:next.Offset]))
		next.Disabled = false
		next.Anchor = false
		// A partial final line still belongs to this captured origin. Keep the
		// cutoff until that line can be checked on a later notification.
		if next.Offset == int64(len(raw)) && int64(len(raw)) == req.Size {
			next.NewSourceAt, next.NewSourcePath, next.RetentionFloor = time.Time{}, "", false
		}
		if next.PendingTurnID != "" && next.Offset >= next.TurnBoundary {
			next.TurnID = next.PendingTurnID
			next.PendingTurnID, next.TurnBoundary = "", 0
		}
		now := req.ObservedAt
		for i := range observations {
			o := &observations[i]
			position := o.SourceID
			if o.ID == "" {
				o.ID = finopsHash(key + ":" + strconv.FormatUint(next.Generation, 10) + ":" + position)
			}
			o.Epoch = status.Epoch
			o.Provider = source.Provider
			o.Tool = source.Provider
			o.Project = project
			o.Checkout = source.Checkout
			o.SessionID = source.SessionID
			o.SessionRef = source.SessionRef
			o.RunID = source.RunID
			o.ParentID = source.AgentID
			o.Lane = "hook"
			o.SourceID = key
			o.Purpose = "coding"
			o.ObservedAt = now
			sourceOffset, parseErr := strconv.ParseInt(position, 10, 64)
			if parseErr != nil {
				sourceOffset = next.Offset
			}
			o.Generation = &finops.SourceGeneration{SourceID: key, Generation: strconv.FormatUint(next.Generation, 10), HeadHash: next.PrefixHash, Offset: sourceOffset, Baseline: next.Baseline, Continuous: continuous}
			if o.SourceTime.IsZero() {
				o.SourceTime = now
				o.Issues = append(o.Issues, "source_time_unreported")
			}
			if o.NativeID != "" {
				o.CanonicalID = finopsHash(source.Provider + "\x00" + source.SessionID + "\x00" + source.AgentID + "\x00" + source.SessionRef + "\x00" + o.NativeID)
				numbers, _ := json.Marshal(struct {
					Tokens   finops.Tokens
					Reported *finops.Money
				}{o.Raw, o.Reported})
				o.ID = finopsHash(o.CanonicalID + "\x00" + string(numbers) + "\x00" + o.Model + "\x00" + o.CacheSemantics)
			} else if o.CanonicalID == "" {
				o.CanonicalID = o.ID
			}
		}
		cursor, _ := json.Marshal(next)
		if continuous && !fresh && len(observations) == 0 && bytes.Equal(cursor, state.Cursor) {
			return nil
		}
		if err := store.UpdateSource(finops.SourceUpdate{Epoch: status.Epoch, Key: key, ExpectedRevision: state.Revision, Cursor: cursor, Observations: observations}); err != nil {
			return err
		}
		if next.Offset == int64(len(raw)) {
			return nil
		}
		state.Revision++
		old = next
		fresh = false
		continuous = true
	}
}

func openFinopsSource(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("FinOps source is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	opened, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !os.SameFile(info, opened) {
		f.Close()
		return nil, nil, fmt.Errorf("FinOps source changed while opening")
	}
	return f, opened, nil
}

func readFinopsSourceWindow(path string, size int64, expectedIdentity string) ([]byte, string, error) {
	f, info, err := openFinopsSource(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	identity, err := sourceFileIdentity(f, info)
	if err != nil {
		return nil, "", err
	}
	const limit = 64 << 20
	if size < 0 || size > limit || info.Size() < size || identity != expectedIdentity {
		return nil, "", fmt.Errorf("FinOps captured source window unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(f, size))
	if err != nil {
		return nil, "", err
	}
	if int64(len(raw)) != size {
		return nil, "", io.ErrUnexpectedEOF
	}
	return raw, identity, nil
}

// ReadFinopsSource reads a whole transcript after collection under the
// collector's guards: a regular file that was not swapped while opening, at
// most the collector's size bound. It also returns the file's identity.
func ReadFinopsSource(path string) ([]byte, string, error) { return readFinopsSource(path) }

// FinopsSourceIdentity identifies the file at path the way a collection
// does, without reading it: appending keeps it, replacing the file changes it.
func FinopsSourceIdentity(path string) (string, error) {
	f, info, err := openFinopsSource(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return sourceFileIdentity(f, info)
}

func readFinopsSource(path string) ([]byte, string, error) {
	f, info, err := openFinopsSource(path)
	if err != nil {
		return nil, "", err
	}
	identity, err := sourceFileIdentity(f, info)
	f.Close()
	if err != nil {
		return nil, "", err
	}
	return readFinopsSourceWindow(path, info.Size(), identity)
}

// The marker is content-free and idempotent per source/epoch/reason. If even
// this append cannot be recorded, the store's own health path owns the outage.
func recordFinopsSourceGap(store *finops.Store, status finops.Status, source FinopsSource, key, reason string) error {
	project := "unknown" // Gaps never contribute additive usage.
	now := time.Now().UTC()
	return store.Record(finops.Observation{ID: finopsHash(key + ":" + strconv.FormatUint(status.Epoch, 10) + ":" + reason), Epoch: status.Epoch, Provider: source.Provider, Tool: source.Provider, Project: project, Checkout: source.Checkout, SessionID: source.SessionID, SessionRef: source.SessionRef, RunID: source.RunID, Lane: "hook", SourceID: key, Granularity: "observation", Purpose: "coding", SourceTime: now, ObservedAt: now, Evidence: reason, Overlap: "collection_gap", Issues: []string{reason}})
}

// Local capture is always on, so the first collector creates the ledger.
// Retention is the machine-wide setting. The capture paths a hook runs
// (CollectFinopsSource, CollectFinopsEvent) open it without the store:
// whatever needs the store reports finops.ErrDeferred and is left to the
// worker, which opens it with the store.
func openFinopsCollectorStore() (*finops.Store, error) { return openFinopsLedger(false) }

func openFinopsHookStore() (*finops.Store, error) { return openFinopsLedger(true) }

func openFinopsLedger(hookPath bool) (*finops.Store, error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	days := devconfig.RetentionDays()
	opts := []finops.Option{finops.WithRetention(days, devconfig.AggregateRetentionDaysFor(days))}
	if hookPath {
		opts = append(opts, finops.WithoutStore())
	}
	store, err := finops.Open(home, opts...)
	if err != nil {
		return nil, err
	}
	if !finops.Exists(home) {
		attempts := 0
		if err = retryFinopsCapture(time.Now().Add(finopsCaptureRetryWindow), &attempts, store.Ensure); err != nil {
			return nil, err
		}
	}
	return store, nil
}
