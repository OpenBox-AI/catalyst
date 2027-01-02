package hookflow

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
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
	// Path and Folder are the file this position is in, hashed, and the folder
	// (SessionRef) whose event last moved it.
	Path   string `json:"path,omitempty"`
	Folder string `json:"folder,omitempty"`
	// Moved says that the chat has been in more than one folder.
	Moved bool `json:"moved,omitempty"`
	// Unread are the markers left while a file could not be read, until it is.
	// Unanchored is a cursor that holds only those: no file was read yet.
	Unread []finopsUnread `json:"unread,omitempty"`
	// Reread counts how often that happened: a marker once withdrawn stays so,
	// and the next one needs an id of its own.
	Reread     int  `json:"reread,omitempty"`
	Unanchored bool `json:"unanchored,omitempty"`
	Anchor     bool `json:"-"`
	// Base is where the bytes handed to a parser start in the file. Every
	// other offset counts from the start of the file.
	Base int64 `json:"-"`
	// Mixed carries a model change seen in one piece to the usage in the next.
	Mixed bool `json:"-"`
}

type FinopsSource struct {
	Provider, SessionID, SessionRef, RunID, AgentID, TurnID, Checkout, Path string
	StartTurn, NewSession, ChildSweep                                       bool
}

// Parsers retain only native identity, model, timestamps and numbers. They are
// handed whole lines that start at the cursor's Base and hold its Offset. Anchor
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
// failure records its own gap and does not hold back the others. A busy ledger
// is returned at the end, so that the session's request tries again.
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
	var busy error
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
		if err := processFinopsSource(ctx, store, status, project, child, parse); errors.Is(err, finops.ErrBusy) {
			busy = err
		}
	}
	return cmp.Or(ctx.Err(), busy)
}

// finopsSourceKey names a chat file's position. It holds no project or folder:
// a chat continued in another folder keeps writing to the same file, and a
// position for each would read the same calls again.
func finopsSourceKey(source FinopsSource) string {
	return finopsHash(source.Provider + "\x00" + source.SessionID + "\x00" + source.AgentID + "\x00native_transcript")
}

// adoptFinopsPosition finds the position an earlier version kept for this file
// under a folder of its own: the furthest one that still fits the file, so
// nothing is counted again. Several agents can share one file, so a position
// from another folder is only taken when its own calls name this agent. The
// positions it replaces are returned too.
func adoptFinopsPosition(store *finops.Store, project string, source FinopsSource, identity, path string, w *finopsWindow) (*FinopsSourceCursor, []finops.SourceState, error) {
	states, err := store.Sources()
	if err != nil {
		return nil, nil, err
	}
	own := finopsHash(source.Provider + "\x00" + project + "\x00" + source.SessionID + "\x00" + source.AgentID + "\x00native_transcript" + "\x00" + source.SessionRef)
	var found []FinopsSourceCursor
	var replaced []finops.SourceState
	var calls map[string]bool
	for _, state := range states {
		var c FinopsSourceCursor
		if json.Unmarshal(state.Cursor, &c) != nil || c.Disabled || c.Offset < 0 || c.Path != "" {
			continue // Path: this version's own position, of another agent or chat
		}
		sameFile := w != nil && identity != "" && c.FileIdentity == identity
		awaited := c.FileIdentity == "" && c.Offset == 0 && !c.NewSourceAt.IsZero() && c.NewSourcePath == path
		if !sameFile && !awaited {
			continue
		}
		if state.Key != own {
			if calls == nil {
				if calls, err = store.CallSources(source.Provider, source.SessionID, source.AgentID); err != nil {
					return nil, nil, err
				}
			}
			if !calls[state.Key] {
				continue
			}
		}
		found, replaced = append(found, c), append(replaced, state)
	}
	slices.SortStableFunc(found, func(a, b FinopsSourceCursor) int {
		if a.Offset != b.Offset {
			return cmp.Compare(b.Offset, a.Offset)
		}
		return cmp.Or(a.NewSourceAt.Compare(b.NewSourceAt), cmp.Compare(a.PrefixHash, b.PrefixHash))
	})
	for _, c := range found {
		if c.FileIdentity == "" {
			return &c, replaced, nil
		}
		if ok, err := w.holds(c); err != nil {
			return nil, nil, fmt.Errorf("%w: %w", errFinopsRead, err)
		} else if ok {
			return &c, replaced, nil
		}
	}
	return nil, nil, nil
}

// processFinopsSource reads one native transcript from its stored cursor.
func processFinopsSource(ctx context.Context, store *finops.Store, status finops.Status, project string, req finops.CollectionRequest, parse FinopsSourceParser) error {
	source := FinopsSource{SessionRef: req.SessionRef, Provider: req.Provider, SessionID: req.SessionID, RunID: req.RunID, AgentID: req.AgentID, TurnID: req.TurnID, Checkout: req.Checkout, Path: req.Path, StartTurn: req.StartTurn, NewSession: req.NewSession, ChildSweep: req.ChildSweep}
	path := finopsHash(source.Path)
	key := finopsSourceKey(source)
	var state finops.SourceState
	var old FinopsSourceCursor
	load := func() error {
		var err error
		if state, err = store.Source(key); err != nil {
			return err
		}
		old = FinopsSourceCursor{}
		if len(state.Cursor) != 0 && json.Unmarshal(state.Cursor, &old) != nil {
			return errFinopsCursor
		}
		return nil
	}
	err := load()
	shared, copied := key, finopsHash(key+"\x00"+path)
	if err == nil && req.FileIdentity == "" && old.Path != "" && old.Path != path {
		// The file can't be opened. It is the copy's if that has a position.
		var other finops.SourceState
		if other, err = store.Source(copied); err != nil {
			return err
		}
		if len(other.Cursor) != 0 {
			key = copied
		}
	}
	if err == nil && old.FileIdentity != "" && req.FileIdentity != "" && old.FileIdentity != req.FileIdentity && old.Path != "" && old.Path != path {
		// A second file of the same chat, such as the copy an agent makes
		// when it continues the chat elsewhere, has a position of its own.
		key = copied
	}
	if key != shared {
		err = load()
	}
	if errors.Is(err, errFinopsCursor) {
		return recordFinopsSourceGap(store, status, source, key, "source_cursor_unreadable")
	}
	if err != nil {
		return err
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
	known := len(state.Cursor) != 0 && state.Epoch == status.Epoch && !old.Unanchored
	if source.ChildSweep && known && !old.Disabled && old.NewSourceAt.IsZero() && old.PendingTurnID == "" && len(old.Unread) == 0 && old.FileIdentity == req.FileIdentity && old.Offset == req.Size {
		return nil // read to its end, and unchanged since
	}
	var window *finopsWindow
	var readErr error
	if req.Size >= 0 {
		if window, readErr = openFinopsWindow(req.Path, req.Size, req.FileIdentity); readErr == nil {
			defer window.close()
		}
	}
	// An earlier version's position continues under the shared key. The ones it
	// replaces are switched off, or that version would go on from them if it
	// were installed again.
	var replaced []finops.SourceState
	save := func(cursor []byte, observations []finops.Observation) error {
		err := store.UpdateSource(finops.SourceUpdate{Epoch: status.Epoch, Key: key, ExpectedRevision: state.Revision, Cursor: cursor, Observations: observations})
		for ; err == nil && len(replaced) > 0; replaced = replaced[1:] {
			off, _ := json.Marshal(FinopsSourceCursor{Disabled: true})
			err = store.UpdateSource(finops.SourceUpdate{Epoch: status.Epoch, Key: replaced[0].Key, ExpectedRevision: replaced[0].Revision, Cursor: off})
		}
		return err
	}
	// unread marks the day as incomplete; the marker is withdrawn once the
	// file has been read after all.
	unread := func(reason string) error {
		gap := finopsSourceGap(status, source, project, key, reason, req.ObservedAt, old.Reread)
		if !known && (!old.Unanchored || state.Epoch != status.Epoch) {
			old = FinopsSourceCursor{Generation: old.Generation, Unanchored: true}
			gap = finopsSourceGap(status, source, project, key, reason, req.ObservedAt, 0)
		}
		if len(old.Unread) == maxUnreadMarkers || slices.ContainsFunc(old.Unread, func(u finopsUnread) bool { return u.ID == gap.ID }) {
			return store.Record(gap)
		}
		old.Unread = append(old.Unread, finopsUnread{gap.ID, gap.Project, gap.SessionRef, path[:16]})
		cursor, _ := json.Marshal(old)
		return save(cursor, []finops.Observation{gap})
	}
	if readErr != nil {
		return unread(FinopsSourceUnreadable)
	}
	if !known {
		found, positions, err := adoptFinopsPosition(store, project, source, req.FileIdentity, path, window)
		if errors.Is(err, errFinopsRead) {
			return unread(FinopsSourceUnreadable)
		}
		if err != nil {
			return err // the ledger's: the event is tried again
		}
		markers, reread := old.Unread, old.Reread
		if state.Epoch != status.Epoch {
			markers, reread = nil, 0
		}
		if found != nil {
			old, known, replaced = *found, true, positions
			old.Moved = true // perhaps: that version didn't keep the folder
		} else {
			old = FinopsSourceCursor{Generation: old.Generation}
		}
		old.Unread, old.Reread = markers, reread
	}
	if req.Size < 0 {
		// A known-absent transcript at a fresh session start establishes an
		// empty origin. Permission errors and resumed sessions do not.
		if req.SourceMissing && req.NewSession && source.Path != "" && !known {
			old = FinopsSourceCursor{Generation: old.Generation + 1, Unread: old.Unread, Reread: old.Reread, NewSourceAt: req.ObservedAt, NewSourcePath: path, TurnID: source.TurnID}
			if source.Provider == "codex" {
				old.Baseline = finops.Tokens{Input: finops.Ptr(0), Output: finops.Ptr(0), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0), Reasoning: finops.Ptr(0), Total: finops.Ptr(0)}
			}
		}
		if req.SourceMissing && !old.Disabled && !old.NewSourceAt.IsZero() && old.NewSourcePath == path {
			if source.StartTurn && source.TurnID != "" {
				old.TurnID = source.TurnID
			}
			cursor, _ := json.Marshal(old)
			return save(cursor, nil)
		}
		if source.Path != "" && !req.SourceMissing {
			return unread(FinopsSourceUnreadable)
		}
		return recordFinopsSourceGap(store, status, source, key, "source_unavailable")
	}
	identity := req.FileIdentity
	// Partial final records wait for the next append, so the window ends with
	// its last complete line.
	end := window.end
	fresh := !known || old.Disabled
	continuous := false
	if old.Offset >= 0 && old.FileIdentity == identity {
		held, err := window.holds(old)
		if err != nil {
			return unread(FinopsSourceUnreadable)
		}
		if held && !fresh && old.Offset > end {
			// An event that waited while a later one, perhaps from another
			// folder, read past its end has nothing left to count.
			return nil
		}
		continuous = held && old.Offset <= end
	}
	originAt := time.Time{}
	if !fresh && !old.NewSourceAt.IsZero() && old.NewSourcePath == path {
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
		old = FinopsSourceCursor{Generation: old.Generation + 1, Unread: old.Unread, Reread: old.Reread}
		fresh, continuous = false, true
		originAt = store.RetentionCutoff()
		if status.Settings.EnabledAt.After(originAt) {
			originAt = status.Settings.EnabledAt
		}
		originAt = originAt.Add(childSweepMargin)
		// Kept in the cursor until the file is read to its end, so a sweep
		// interrupted between batches resumes with the same cutoff.
		old.NewSourceAt, old.NewSourcePath, old.RetentionFloor = originAt, path, true
	}
	if source.StartTurn && source.TurnID != "" && source.TurnID != old.TurnID && source.TurnID != old.PendingTurnID {
		// A second boundary arriving before a backlog drains cannot relabel
		// the earlier units. Keep those unassigned until the newest boundary.
		if old.PendingTurnID != "" {
			old.TurnID = ""
		}
		old.PendingTurnID, old.TurnBoundary = source.TurnID, end
	}
	// A call that an earlier folder already recorded stays there: an agent can
	// repeat it on a later line, which this folder reads.
	moved := !fresh && (old.Moved || old.Folder != "" && old.Folder != source.SessionRef)
	var elsewhere map[string]finops.CallFolder
	// Drain the captured boundary; cancellation preserves the exact cursor.
	pauses := CaptureIntervals()
	saved := old.Offset
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := old
		var observations []finops.Observation
		if fresh || !continuous {
			if next, err = window.anchor(ctx, parse); err != nil {
				if ctx.Err() != nil {
					return err
				}
				return unread(FinopsSourceUnreadable)
			}
			next.Generation = old.Generation + 1
			if fresh && source.NewSession && source.Provider == "codex" && next.Baseline.Input == nil && next.Baseline.Output == nil && next.Baseline.Total == nil {
				next.Baseline = finops.Tokens{Input: finops.Ptr(0), Output: finops.Ptr(0), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0), Reasoning: finops.Ptr(0), Total: finops.Ptr(0)}
			}
			next.PendingTurnID, next.TurnBoundary, next.Reread = old.PendingTurnID, old.TurnBoundary, old.Reread
			if len(old.Unread) > 0 {
				next.Reread++ // those markers stay: what they stand for is never read
			}
			if !fresh {
				observations = append(observations, finops.Observation{ID: finopsHash(key + ":gap:" + strconv.FormatUint(next.Generation, 10)), Granularity: "observation", Overlap: "generation_continuity_unknown", Evidence: "source_continuity_lost", Issues: []string{"source_replaced_or_rewritten"}})
			}
		} else if old.Offset < end {
			limit := end
			if old.PendingTurnID != "" && old.TurnBoundary > old.Offset && old.TurnBoundary < end {
				limit = old.TurnBoundary
			}
			raw, err := window.lines(old.Offset, limit)
			switch {
			case err != nil:
				return unread(FinopsSourceUnreadable)
			case old.PendingTurnID != "" && old.TurnBoundary == old.Offset:
				// Nothing is left before the boundary: the turn changes here.
			case raw == nil:
				// One line too long to hold. Skip it and say so.
				if next.Offset, err = window.skipLine(old.Offset, limit); err != nil {
					return unread(FinopsSourceUnreadable)
				}
				if err = store.Record(finopsSourceGap(status, source, project, key, FinopsSourceLineTooLong, req.ObservedAt, old.Reread)); err != nil {
					return err
				}
			default:
				old.Base = window.base
				observations, next = parse(raw, old)
				if next.Offset <= old.Offset {
					return errors.New("invalid FinOps source cursor progression")
				}
			}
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
		if next.Offset < old.Offset && continuous || next.Offset < 0 || next.Offset > end {
			return errors.New("invalid FinOps source cursor progression")
		}
		next.FileIdentity = identity
		if next.PrefixHash, err = window.prefixHash(next.Offset); err != nil {
			return unread(FinopsSourceUnreadable)
		}
		next.Path, next.Folder, next.Moved = path, source.SessionRef, moved
		next.Disabled = false
		next.Anchor = false
		// A partial final line still belongs to this captured origin. Keep the
		// cutoff until that line can be checked on a later notification.
		if next.Offset == end && end == req.Size {
			next.NewSourceAt, next.NewSourcePath, next.RetentionFloor = time.Time{}, "", false
		}
		if next.PendingTurnID != "" && next.Offset >= next.TurnBoundary {
			next.TurnID = next.PendingTurnID
			next.PendingTurnID, next.TurnBoundary, next.Mixed = "", 0, false
		}
		// A long stretch without usage is not worth a write per piece.
		if continuous && len(observations) == 0 && next.Offset < end && next.PendingTurnID == old.PendingTurnID && next.Offset-saved < finopsSaveEvery {
			old = next
			continue
		}
		saved = next.Offset
		now := req.ObservedAt
		for i := range observations {
			o := &observations[i]
			if o.NativeID != "" && moved && elsewhere == nil {
				if elsewhere, err = store.CallFolders(source.Provider, source.SessionID, source.AgentID); err != nil {
					return err
				}
			}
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
			if folder, ok := elsewhere[o.NativeID]; ok {
				o.Project, o.Checkout, o.SessionRef = folder.Project, folder.Checkout, folder.SessionRef
			}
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
				o.CanonicalID = finopsHash(source.Provider + "\x00" + source.SessionID + "\x00" + source.AgentID + "\x00" + o.SessionRef + "\x00" + o.NativeID)
				numbers, _ := json.Marshal(struct {
					Tokens   finops.Tokens
					Reported *finops.Money
				}{o.Raw, o.Reported})
				o.ID = finopsHash(o.CanonicalID + "\x00" + string(numbers) + "\x00" + o.Model + "\x00" + o.CacheSemantics)
			} else if o.CanonicalID == "" {
				o.CanonicalID = o.ID
			}
		}
		if continuous && next.Offset == end {
			var left []finopsUnread
			for _, u := range next.Unread {
				if u.Path == path[:16] {
					observations = append(observations, closedFinopsGap(status, source, key, u, now))
				} else {
					left = append(left, u) // about a copy of this file
				}
			}
			if len(left) < len(next.Unread) {
				next.Unread, next.Reread = left, next.Reread+1
			}
		}
		cursor, _ := json.Marshal(next)
		if continuous && !fresh && len(observations) == 0 && bytes.Equal(cursor, state.Cursor) {
			return nil
		}
		if err := save(cursor, observations); err != nil {
			return err
		}
		if next.Offset == end {
			return nil
		}
		state.Revision++
		old = next
		fresh = false
		continuous = true
	}
}

// A chat file is read in pieces of finopsPiece bytes, and a single line of up
// to maxFinopsLine, so memory stays bounded however long the chat is.
const finopsPiece = 4 << 20

// finopsSaveEvery is how much may be read again after an interrupted catch-up.
const finopsSaveEvery = 64 << 20

var maxFinopsLine int64 = 64 << 20

var (
	errFinopsCursor = errors.New("unreadable FinOps source cursor")
	errFinopsRead   = errors.New("unreadable FinOps source")
)

// finopsWindow is the part of a chat file one event captured: the file at
// that time, up to its last complete line.
type finopsWindow struct {
	f      *os.File
	end    int64
	buf    []byte
	base   int64
	sum    hash.Hash
	hashed int64
}

func openFinopsWindow(path string, size int64, expectedIdentity string) (*finopsWindow, error) {
	f, info, err := openFinopsSource(path)
	if err != nil {
		return nil, err
	}
	identity, err := sourceFileIdentity(f, info)
	if err == nil && (size < 0 || info.Size() < size || identity != expectedIdentity) {
		err = fmt.Errorf("FinOps captured source window unavailable")
	}
	w := &finopsWindow{f: f, sum: sha256.New()}
	if err == nil {
		w.end, err = lastLineEnd(f, size)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return w, nil
}

func (w *finopsWindow) close() { _ = w.f.Close() }

// lastLineEnd is the offset after the last line break in the first size bytes.
func lastLineEnd(r io.ReaderAt, size int64) (int64, error) {
	block := make([]byte, min(size, 64<<10))
	for size > 0 {
		n := min(size, int64(len(block)))
		if err := readFullAt(r, block[:n], size-n); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(block[:n], '\n'); i >= 0 {
			return size - n + int64(i) + 1, nil
		}
		size -= n
	}
	return 0, nil
}

func readFullAt(r io.ReaderAt, p []byte, at int64) error {
	if n, err := r.ReadAt(p, at); n < len(p) {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	return nil
}

// prefixHash is the hash of the first offset bytes. Going forwards it only
// reads what it has not hashed yet.
func (w *finopsWindow) prefixHash(offset int64) (string, error) {
	if offset < w.hashed {
		w.sum.Reset()
		w.hashed = 0
	}
	n, err := io.Copy(w.sum, io.NewSectionReader(w.f, w.hashed, offset-w.hashed))
	w.hashed += n
	if err == nil && w.hashed != offset {
		err = io.ErrUnexpectedEOF
	}
	return hex.EncodeToString(w.sum.Sum(nil)), err
}

// holds reports whether the file still starts with what was read up to c, also
// when that is past the window.
func (w *finopsWindow) holds(c FinopsSourceCursor) (bool, error) {
	if c.Offset > w.end {
		if info, err := w.f.Stat(); err != nil || info.Size() < c.Offset {
			return false, err
		}
	}
	hash, err := w.prefixHash(c.Offset)
	return hash == c.PrefixHash, err
}

// lines holds whole lines up to limit, a line's end, which include the one at
// offset; they start at w.base. It is nil when that line is too long.
func (w *finopsWindow) lines(offset, limit int64) ([]byte, error) {
	if offset >= w.base && offset < w.base+int64(len(w.buf)) {
		return w.buf[:min(int64(len(w.buf)), limit-w.base)], nil
	}
	for size := int64(finopsPiece); ; size *= 4 {
		size = min(size, limit-offset, maxFinopsLine)
		if int64(cap(w.buf)) < size {
			w.buf = make([]byte, size)
		}
		w.buf, w.base = w.buf[:size], offset
		if err := readFullAt(w.f, w.buf, offset); err != nil {
			w.buf = nil
			return nil, err
		}
		if last := bytes.LastIndexByte(w.buf, '\n'); last >= 0 {
			w.buf = w.buf[:last+1]
			return w.buf, nil
		}
		if size == maxFinopsLine || size == limit-offset {
			w.buf = nil
			return nil, nil
		}
	}
}

// skipLine is the offset after the line at offset.
func (w *finopsWindow) skipLine(offset, limit int64) (int64, error) {
	block := make([]byte, 64<<10)
	for offset < limit {
		n := min(limit-offset, int64(len(block)))
		if err := readFullAt(w.f, block[:n], offset); err != nil {
			return 0, err
		}
		if i := bytes.IndexByte(block[:n], '\n'); i >= 0 {
			return offset + int64(i) + 1, nil
		}
		offset += n
	}
	return limit, nil
}

// anchor reads the whole window for its baseline only.
func (w *finopsWindow) anchor(ctx context.Context, parse FinopsSourceParser) (FinopsSourceCursor, error) {
	at := FinopsSourceCursor{Anchor: true}
	for at.Offset < w.end {
		if err := ctx.Err(); err != nil {
			return at, err
		}
		raw, err := w.lines(at.Offset, w.end)
		if err != nil {
			return at, err
		}
		if raw == nil {
			if at.Offset, err = w.skipLine(at.Offset, w.end); err != nil {
				return at, err
			}
			continue
		}
		at.Base = w.base
		_, next := parse(raw, at)
		if next.Offset <= at.Offset {
			return at, errors.New("invalid FinOps source cursor progression")
		}
		at = next
	}
	return at, nil
}

// ReadFinopsSourceCalls reads every call of a whole transcript after
// collection, in pieces and under the collector's guards: a regular file that
// was not swapped while opening.
func ReadFinopsSourceCalls(path string, parse FinopsSourceParser) ([]finops.Observation, error) {
	f, info, err := openFinopsSource(path)
	if err != nil {
		return nil, err
	}
	identity, err := sourceFileIdentity(f, info)
	f.Close()
	if err != nil {
		return nil, err
	}
	w, err := openFinopsWindow(path, info.Size(), identity)
	if err != nil {
		return nil, err
	}
	defer w.close()
	var calls []finops.Observation
	for cursor := (FinopsSourceCursor{}); cursor.Offset < w.end; {
		raw, err := w.lines(cursor.Offset, w.end)
		if err != nil {
			return nil, err
		}
		if raw == nil {
			if cursor.Offset, err = w.skipLine(cursor.Offset, w.end); err != nil {
				return nil, err
			}
			continue
		}
		cursor.Base = w.base
		batch, next := parse(raw, cursor)
		if next.Offset <= cursor.Offset {
			break
		}
		calls, cursor = append(calls, batch...), next
	}
	return calls, nil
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

// FinopsSourceUnreadable and FinopsSourceLineTooLong mark usage that is missing
// because a chat file, or one line of it, could not be read. Costs says so.
const (
	FinopsSourceUnreadable  = "source_unreadable"
	FinopsSourceLineTooLong = "source_line_too_long"
)

// maxUnreadMarkers keeps a cursor inside the store's 4 KiB limit.
const maxUnreadMarkers = 8

// finopsUnread names a marker, which is filed under its project and folder.
type finopsUnread struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Folder  string `json:"folder,omitempty"`
	Path    string `json:"path,omitempty"`
}

// finopsSourceGap is the marker for usage missing on the day of an event. It
// names the project, so a filtered view tells the truth too.
func finopsSourceGap(status finops.Status, source FinopsSource, project, key, reason string, at time.Time, reread int) finops.Observation {
	o := finopsGap(status, source, key, reason, at)
	o.ID = finopsHash(o.ID + ":" + at.UTC().Format(time.DateOnly) + ":" + strconv.Itoa(reread))
	o.CanonicalID, o.Project = o.ID, project
	return o
}

// closedFinopsGap withdraws a marker, after its usage was read.
func closedFinopsGap(status finops.Status, source FinopsSource, key string, unread finopsUnread, at time.Time) finops.Observation {
	o := finopsGap(status, source, key, "source_read_later", at)
	o.ID, o.CanonicalID, o.Supersedes = finopsHash(unread.ID+":closed"), unread.ID, unread.ID
	o.Project, o.SessionRef = unread.Project, unread.Folder
	o.Overlap, o.Issues = "collection_gap_closed", nil
	return o
}

func finopsGap(status finops.Status, source FinopsSource, key, reason string, at time.Time) finops.Observation {
	// Gaps never contribute additive usage.
	return finops.Observation{ID: finopsHash(key + ":" + strconv.FormatUint(status.Epoch, 10) + ":" + reason), Epoch: status.Epoch, Provider: source.Provider, Tool: source.Provider, Project: "unknown", Checkout: source.Checkout, SessionID: source.SessionID, SessionRef: source.SessionRef, RunID: source.RunID, Lane: "hook", SourceID: key, Granularity: "observation", Purpose: "coding", SourceTime: at, ObservedAt: at, Evidence: reason, Overlap: "collection_gap", Issues: []string{reason}}
}

// The marker is content-free and idempotent per source/epoch/reason. If even
// this append cannot be recorded, the store's own health path owns the outage.
func recordFinopsSourceGap(store *finops.Store, status finops.Status, source FinopsSource, key, reason string) error {
	return store.Record(finopsGap(status, source, key, reason, time.Now().UTC()))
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
