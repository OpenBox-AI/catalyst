package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/selflaunch"
)

// A worker owns only a short bounded pass. Pending work is recovered on a later
// hook or explicit FinOps refresh; it never holds up a coding hook.
//
// The machine-wide inference queue runs one model call at a time, and a
// FinOps call's 15-second cap starts when it is queued. Classifying several
// sessions at once only made the later ones spend their cap waiting, so a
// pass classifies finopsClassifyPerPass sessions one after another, starting
// each only with a whole cap left.
const (
	finopsSettle           = 2 * time.Second
	finopsCollectAllowance = 5 * time.Second
	finopsClassifyPerPass  = 3
	finopsDispatchBudget   = finopsSettle + finopsCollectAllowance + finopsClassifyPerPass*lms.DefaultDeadline
)

// startSelf starts a prepared copy of this program. It is a seam: tests count
// the start instead.
var startSelf = (*exec.Cmd).Start

func startFinopsWorker() {
	if lms.InferenceChild() {
		return
	}
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	if !finopsWorkerDue(home, time.Now()) {
		return
	}
	executable, err := selflaunch.Path()
	if err != nil {
		return
	}
	cmd := exec.Command(executable, "finops-worker")
	cmd.Env = os.Environ()
	detachFinopsWorker(cmd)
	if startSelf(cmd) == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// finopsWorkerDue is the check a hook runs before it starts a worker, so it
// never opens the store. Work that needs the store is a reason to start one:
// a ledger head only the store can rebuild, or no ledger folder beside a
// store that may hold history `uninstall --keep-data` kept.
func finopsWorkerDue(home string, now time.Time) bool {
	if !finops.Exists(home) {
		_, err := os.Lstat(devconfig.StorePath(home))
		return err == nil
	}
	store, err := finops.Open(home, finopsRetention(), finops.WithoutStore())
	if err != nil {
		return false
	}
	defer store.Close()
	status, err := store.Status()
	if errors.Is(err, finops.ErrDeferred) {
		return true
	}
	return err == nil && (status.PendingJobs > 0 || status.PendingCollections > 0 || priceRefreshDue(home, now, nil) || cacheSplitSpawnDue(home) || finopsTitleSpawnDue(home))
}

func (a *app) runFinopsWorker(args []string) int {
	if len(args) != 0 || lms.InferenceChild() {
		return exitUsage
	}
	home, err := devconfig.Home()
	if err != nil {
		return exitOK
	}
	exists := finops.Exists(home)
	if !exists {
		// Beside a store the hooks cannot start the ledger: it may hold
		// history to adopt, which only a full store can see.
		if _, err = os.Lstat(devconfig.StorePath(home)); err != nil {
			return exitOK
		}
	}
	store, err := openFinopsStore(home)
	if err != nil {
		return exitOK
	}
	defer store.Close()
	if !exists {
		if err = store.Ensure(); err != nil {
			return exitOK
		}
	}
	release, acquired, err := store.TryWorkerLease("dispatcher")
	if err != nil || !acquired {
		return exitOK
	}
	defer release()
	// One lookup of the default model and its lowest effort serves the run.
	model := sync.OnceValue(func() lms.Selection { return finopsModel(context.Background()) })
	// The price refresh runs after collection dispatch, on every exit path,
	// with its own deadline so it never shortens the dispatch budget. Cache
	// split recovery runs after it, because it prices with the stored list.
	// Naming work the model could not name runs last, with its own budget,
	// after the catch-up pass has named this run's new work.
	defer runFinopsTitlePass(store, home, describeFinopsWork(store, model))
	defer recoverCacheSplits(store, home)
	defer autoRefreshPrices(store, home)
	ctx, cancel := context.WithTimeout(context.Background(), finopsDispatchBudget)
	defer cancel()
	select {
	case <-time.After(finopsSettle):
	case <-ctx.Done():
		return exitOK
	}
	status, err := store.Status()
	if err != nil {
		return exitOK
	}
	// Usage nothing else will assign gets work even when this pass stops early.
	defer func() { _, _ = store.AssignUnattributed(status.Epoch) }()
	// Process source and prompt descriptors in journal order. A failed descriptor
	// stays queued so a later prompt cannot cross an unprocessed usage boundary.
	requests, err := store.PendingCollections(status.Epoch, 128)
	if err != nil {
		return exitOK
	}
	blocked, err := processFinopsCollections(ctx, store, status.Epoch, requests, providers.ProcessFinopsCollection)
	if err != nil {
		return exitOK
	}
	sessions, err := store.PendingSessions(status.Epoch)
	if err != nil {
		return exitOK
	}
	// Preserve source/prompt order: a session with a request still queued is
	// not classified, but every other session is, however long the backlog.
	// The read sees the whole queue, so no queued session goes unblocked.
	remaining, err := store.PendingCollections(status.Epoch, finops.MaxPendingCollections)
	if err != nil {
		return exitOK
	}
	legacy := func(provider, native string) ([]string, error) {
		return store.LegacyDispatchKeys(status.Epoch, provider, native)
	}
	if !blockQueuedSessions(ctx, remaining, blocked, legacy) {
		return exitOK
	}
	classifyFinopsSessions(ctx, sessions, blocked, func(ctx context.Context, session string) {
		runFinopsSession(ctx, store, status.Epoch, session, model)
	})
	return exitOK
}

// blockQueuedSessions marks the dispatch key of every session with a
// collection request still queued, resolving each session's key once. A
// request whose checkout no longer resolves blocks the unlinked jobs related
// to it. It reports false when the queue could not be read through (the
// pass ran out of time, or the related jobs could not be listed): then
// nothing may be classified.
func blockQueuedSessions(ctx context.Context, remaining []finops.CollectionRequest, blocked map[string]bool, legacy func(provider, native string) ([]string, error)) bool {
	resolved := map[string]string{}
	unresolved := map[string]bool{}
	related := map[string]bool{}
	for _, req := range remaining {
		if ctx.Err() != nil {
			return false
		}
		memo := req.SessionRef + "\x00" + req.Provider + "\x00" + req.Checkout + "\x00" + req.SessionID
		key, ok := resolved[memo]
		if !ok && !unresolved[memo] {
			if k, err := finopsCollectionKey(ctx, req); err == nil {
				resolved[memo], key, ok = k, k, true
			} else {
				unresolved[memo] = true
			}
		}
		if ok {
			blocked[key] = true
			continue
		}
		if related[req.Provider+"\x00"+req.SessionID] {
			continue
		}
		related[req.Provider+"\x00"+req.SessionID] = true
		keys, err := legacy(req.Provider, req.SessionID)
		if err != nil {
			return false
		}
		for _, k := range keys {
			blocked[k] = true
		}
	}
	return true
}

// classifyFinopsSessions classifies up to finopsClassifyPerPass runnable
// sessions in turn. A session not started stays pending for a later run
// without spending an attempt.
func classifyFinopsSessions(ctx context.Context, sessions []string, blocked map[string]bool, run func(context.Context, string)) {
	for _, session := range runnableFinopsSessions(sessions, blocked, finopsClassifyPerPass) {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < lms.DefaultDeadline {
			return
		}
		run(ctx, session)
	}
}

func runFinopsSession(ctx context.Context, store *finops.Store, epoch uint64, session string, model func() lms.Selection) {
	release, ok, err := store.TryWorkerLease(session)
	if err != nil || !ok {
		return
	}
	defer release()
	job, err := store.ClaimJob(session, epoch)
	if err != nil || job == nil {
		return
	}
	// Classification runs on the local model and egresses nothing, so only the
	// content-capture posture gates it; the per-tool finops key governs the
	// core turn event, not local suggestions.
	allowed, err := devconfig.ResolveContentCaptureFor(job.Provider)
	if err != nil || !allowed || job.Context == "" || job.EvidencePolicy != "capture_permitted_nonprivate" {
		_ = store.FinishJob(finops.JobResult{JobID: job.ID, Epoch: epoch, State: "abstained", Error: "capture_unavailable"})
		return
	}
	payload := lms.FinopsPayload{Context: job.Context, CurrentTitle: job.CurrentTitle, EvidenceIDs: []string{job.ID}}
	for _, id := range job.ObservationIDs[:min(19, len(job.ObservationIDs))] {
		payload.EvidenceIDs = append(payload.EvidenceIDs, id)
	}
	for _, item := range job.Candidates {
		payload.Candidates = append(payload.Candidates, lms.FinopsCandidate{ID: item.ID, Title: item.Title})
	}
	// The complete payload, including candidates, must fit the model boundary.
	for {
		raw, _ := json.Marshal(payload)
		if len(raw) <= lms.FinopsInputBytes {
			break
		}
		if len(payload.Candidates) > 0 {
			payload.Candidates = payload.Candidates[:len(payload.Candidates)-1]
		} else if len(payload.Context) > 1024 {
			// A long prompt states its intent first; keep the opening.
			payload.Context = strings.ToValidUTF8(payload.Context[:len(payload.Context)-512], "")
		} else {
			_ = store.FinishJob(finops.JobResult{JobID: job.ID, Epoch: epoch, State: "abstained", Error: "context_too_large"})
			return
		}
	}
	var served string
	observer := func(event lms.InvocationEvent) error {
		if event.Phase == "start" {
			if _, err := store.RegisterAttempt(job.ID, epoch, event.AttemptID); err != nil {
				return err
			}
		}
		observation := finopsAttempt(*job, event)
		if event.Phase == "finish" {
			served = event.Invocation.Served
		}
		return store.Record(observation)
	}
	ctx = lms.WithInvocationObserver(ctx, lms.InvocationIdentity{Epoch: strconv.FormatUint(epoch, 10), JobID: job.ID, Revision: int(job.InputRevision), AttemptOffset: job.Attempts}, observer)
	selection := model()
	if selection.Reason != "" {
		_ = store.FinishJob(finops.JobResult{JobID: job.ID, Epoch: epoch, State: "failed", Error: "default_model_missing"})
		return
	}
	result, err := finopsClient(selection).ClassifyFinops(ctx, lms.Session{Provider: job.Provider, AgentID: "finops", CheckoutKey: lms.CheckoutKey(job.Project), SessionID: session, PromptRevision: int(job.InputRevision)}, payload)
	if err != nil {
		_ = store.FinishJob(finops.JobResult{JobID: job.ID, Epoch: epoch, State: "failed", Error: finopsFailureCode(err)})
		return
	}
	err = store.ApplySuggestion(finops.SuggestionResult{JobID: job.ID, Epoch: epoch, InputRevision: job.InputRevision, CorrectionRevision: job.CorrectionRevision, Title: finopsSuggestedTitle(result), Type: result.Type, Activity: result.Activity, ContinuationID: result.ContinuationID, Confidence: result.Confidence, Model: served, OperationVersion: strconv.Itoa(lms.FinopsVersion), EvidenceRefs: result.EvidenceIDs, Status: "proposed"})
	if err != nil {
		_ = store.FinishJob(finops.JobResult{JobID: job.ID, Epoch: epoch, State: "stale", Error: "result_stale"})
	}
}

// finopsFailureCode keeps a call that expired waiting in the inference queue,
// and so never reached the model, apart from one that ran and failed.
func finopsFailureCode(err error) string {
	var failure *lms.Error
	if errors.As(err, &failure) && failure.Code == lms.CodeQueuePressure {
		return "queue_expired"
	}
	return "classification_unavailable"
}

// finopsSuggestedTitle is the title a classification proposes. A result the
// store will treat as abstaining names work only through the short-title
// rules, else the prompt fallback and the catch-up pass name it.
func finopsSuggestedTitle(r lms.FinopsResult) string {
	if r.Type != "unknown" && r.Confidence != "low" && r.Confidence != "unknown" {
		return r.Title
	}
	title, _ := lms.CleanFinopsTitle(r.Title)
	return title
}

func finopsAttempt(job finops.Job, event lms.InvocationEvent) finops.Observation {
	base := "analysis-" + event.AttemptID
	o := finops.Observation{ID: base + "-" + event.Phase, Epoch: job.Epoch, Provider: event.Provider, Project: job.Project, SessionID: job.SessionID, SessionRef: job.SessionRef, TurnID: job.TurnID, Lane: "inference", SourceID: job.ID, NativeID: event.AttemptID, CanonicalID: base, Granularity: "call", Purpose: "openbox_analysis", Model: event.Invocation.Served, SourceTime: event.At, ObservedAt: event.At, Evidence: event.RequestID, MeasurementState: "partial", MeasurementRevision: 1}
	if event.Phase == "finish" {
		o.Supersedes = base + "-start"
		o.MeasurementRevision = 2
		o.MeasurementState = "unknown"
		if event.UsageKnown {
			o.Raw, o.CacheSemantics, o.CacheWrite1h = finopsInvocationTokens(event.Invocation.Usage)
			o.MeasurementState = "complete"
		}
		if event.ErrorCode != "" {
			o.Issues = append(o.Issues, event.ErrorCode)
		}
		if cost := event.Invocation.Cost; cost != nil && *cost >= 0 && !math.IsNaN(*cost) && !math.IsInf(*cost, 0) && *cost < float64(math.MaxInt64)/1e9 {
			o.Reported = &finops.Money{Currency: "USD", Nanos: int64(math.Round(*cost * 1e9)), Source: "provider"}
		}
	}
	return o
}

// finopsInvocationTokens reads a model call's usage and says how it counts
// cache tokens from the usage itself, whichever tool ran the call:
// Anthropic-style keys count them apart from input ("separate"), an
// OpenAI-style cached_input_tokens counts them inside it ("subset"), and
// usage with no cache keys declares nothing. oneHour is how many cache writes
// used the 1-hour cache, kept only when the split accounts for all of them.
func finopsInvocationTokens(raw json.RawMessage) (t finops.Tokens, semantics string, oneHour *int64) {
	var v map[string]json.RawMessage
	if json.Unmarshal(raw, &v) != nil {
		return finops.Tokens{}, "", nil
	}
	read := func(from map[string]json.RawMessage, keys ...string) *int64 {
		for _, key := range keys {
			if data, ok := from[key]; ok {
				var n int64
				if json.Unmarshal(data, &n) == nil && n >= 0 {
					return finops.Ptr(n)
				}
			}
		}
		return nil
	}
	t = finops.Tokens{Input: read(v, "input_tokens"), Output: read(v, "output_tokens"), CacheRead: read(v, "cache_read_input_tokens", "cached_input_tokens"), CacheWrite: read(v, "cache_creation_input_tokens"), Reasoning: read(v, "reasoning_output_tokens"), Total: read(v, "total_tokens")}
	_, anthropicRead := v["cache_read_input_tokens"]
	_, anthropicWrite := v["cache_creation_input_tokens"]
	_, openaiRead := v["cached_input_tokens"]
	switch {
	case anthropicRead || anthropicWrite:
		semantics = "separate"
	case openaiRead:
		semantics = "subset"
	}
	var split map[string]json.RawMessage
	if json.Unmarshal(v["cache_creation"], &split) == nil {
		five, hour := read(split, "ephemeral_5m_input_tokens"), read(split, "ephemeral_1h_input_tokens")
		if five != nil && hour != nil && t.CacheWrite != nil && *five+*hour == *t.CacheWrite {
			oneHour = hour
		}
	}
	return t, semantics, oneHour
}

func finopsCollectionKey(ctx context.Context, req finops.CollectionRequest) (string, error) {
	if req.SessionRef != "" {
		return finops.DispatchKey(req.SessionRef, req.Provider, "", req.SessionID), nil
	}
	project := "unknown"
	if req.Checkout != "" {
		bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var err error
		project, err = finops.ProjectIDContext(bounded, req.Checkout)
		if err != nil {
			return "", err
		}
	}
	return finops.DispatchKey("", req.Provider, project, req.SessionID), nil
}

// finopsFolderWait is how long one folder's failed event holds back the others
// of its chat.
const finopsFolderWait = 10 * time.Minute

func processFinopsCollections(ctx context.Context, store *finops.Store, epoch uint64, requests []finops.CollectionRequest, process func(context.Context, finops.CollectionRequest) error) (map[string]bool, error) {
	blocked := map[string]bool{}
	// A chat's folders share one position in its file, so one folder's event
	// that has to wait holds back the others: each call is counted for the
	// folder it was made in. Not for long, and not for a folder that is gone.
	waiting := map[string]bool{}
	wait := func(req finops.CollectionRequest) {
		if req.Kind != "source" || time.Since(req.ObservedAt) >= finopsFolderWait {
			return
		}
		if _, err := os.Stat(req.Checkout); err == nil {
			waiting[req.Provider+"\x00"+req.SessionID] = true
		}
	}
	for _, req := range requests {
		key, keyErr := finopsCollectionKey(ctx, req)
		if keyErr != nil {
			key = finops.DispatchKey("", req.Provider, req.Checkout, req.SessionID)
		}
		if blocked[key] {
			wait(req)
			continue
		}
		if err := ctx.Err(); err != nil {
			return blocked, err
		}
		if keyErr != nil || req.Kind == "source" && waiting[req.Provider+"\x00"+req.SessionID] {
			blocked[key] = true
			wait(req)
			continue
		}
		if err := process(ctx, req); err != nil {
			blocked[key] = true
			wait(req)
			continue
		}
		if err := store.CompleteCollection(epoch, req.ID); err != nil {
			return blocked, err
		}
	}
	return blocked, nil
}

func runnableFinopsSessions(sessions []string, blocked map[string]bool, limit int) []string {
	ready := make([]string, 0, limit)
	for _, session := range sessions {
		if blocked[session] {
			continue
		}
		ready = append(ready, session)
		if len(ready) == limit {
			break
		}
	}
	return ready
}

// Claude Code calls recorded before the collector kept the cache split are
// unpriced; their transcripts still hold it. Recovery reads each transcript
// once, a bounded number per pass, and the store prices what matches.

// cacheSplitStateFile remembers which transcripts a pass has read, by the
// session they belong to, so an unchanged transcript is never read twice.
const cacheSplitStateFile = "finops-cache-split-state.json"

const (
	cacheSplitStateVersion = 1
	cacheSplitInterval     = time.Hour
	cacheSplitMaxFiles     = 8
	cacheSplitTimeout      = 10 * time.Second
	cacheSplitMissing      = "missing"
)

type cacheSplitState struct {
	Version   int       `json:"version"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// More is set when a pass stopped at its bound with transcripts left.
	More bool `json:"more,omitempty"`
	// Prices is the content digest of the price list Read was made with: a
	// call it could not price may be priced by different prices, so its
	// transcript is read again once they arrive.
	Prices string `json:"prices,omitempty"`
	// Read maps a transcript's session key to the identity it had when read,
	// or "missing"; only transcripts with candidates are kept.
	Read map[string]string `json:"read,omitempty"`
}

func cacheSplitStatePath(home string) string { return filepath.Join(home, cacheSplitStateFile) }

func loadCacheSplitState(home string) (cacheSplitState, bool) {
	var st cacheSplitState
	raw, err := devconfig.ReadRegular(cacheSplitStatePath(home), 4<<20)
	if err != nil || json.Unmarshal(raw, &st) != nil || st.Version != cacheSplitStateVersion {
		return cacheSplitState{}, false
	}
	return st, true
}

func saveCacheSplitState(home string, st cacheSplitState) {
	st.Version = cacheSplitStateVersion
	if raw, err := json.Marshal(st); err == nil {
		_ = atomicfile.Write(cacheSplitStatePath(home), append(raw, '\n'), 0o600)
	}
}

// cacheSplitSpawnDue is the hook-path gate: a worker is started for recovery
// only before the first pass and while a pass left transcripts unread, so a
// call nothing can recover never keeps a worker coming back. Later passes
// ride on workers started for other reasons.
func cacheSplitSpawnDue(home string) bool {
	st, ok := loadCacheSplitState(home)
	return !ok || st.More
}

func recoverCacheSplits(store *finops.Store, home string) {
	userHome, _ := os.UserHomeDir()
	dirs := []string{}
	if dir, _ := devconfig.ClaudeConfigPaths(userHome, os.Getenv); dir != "" {
		dirs = append(dirs, dir)
	}
	if userHome != "" {
		if dir := filepath.Join(userHome, ".claude"); len(dirs) == 0 || dirs[0] != dir {
			dirs = append(dirs, dir)
		}
	}
	runCacheSplitRecovery(store, home, providers.NewFinopsTranscripts("claude-code", dirs...), time.Now().UTC())
}

// runCacheSplitRecovery is one pass. It needs the downloaded price list in
// use, since only that list prices cache writes by duration; without one it
// reads nothing, so the transcripts are still unread when a list arrives.
func runCacheSplitRecovery(store *finops.Store, home string, transcripts providers.FinopsTranscripts, now time.Time) {
	if transcripts == nil {
		return
	}
	release, ok, err := store.TryWorkerLease("cache-split")
	if err != nil || !ok {
		return
	}
	defer release()
	prev, ok := loadCacheSplitState(home)
	if ok && !prev.More && !prev.CheckedAt.After(now) && now.Sub(prev.CheckedAt) < cacheSplitInterval {
		return
	}
	// Any failure still stamps the check, so it is retried within the
	// interval only by a worker started for other work.
	settle := func() {
		saveCacheSplitState(home, cacheSplitState{CheckedAt: now, Prices: prev.Prices, Read: prev.Read})
	}
	inUse, err := store.PriceListInUse()
	if err != nil || inUse.Version == "" {
		settle()
		return
	}
	// A list version ends in its content digest; the same prices fetched
	// again keep what was read.
	prices := inUse.Version[strings.LastIndexByte(inUse.Version, '-')+1:]
	if prev.Prices != prices {
		prev.Read = nil
	}
	status, err := store.Status()
	if err != nil {
		settle()
		return
	}
	sources, err := store.CacheSplitCandidates(status.Epoch, "claude-code")
	if err != nil {
		settle()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheSplitTimeout)
	defer cancel()
	next := cacheSplitState{CheckedAt: now, Prices: prices, Read: map[string]string{}}
	var splits []finops.CacheSplit
	files := 0
	for _, src := range sources {
		sum := sha256.Sum256([]byte(src.Provider + "\x00" + src.SessionID + "\x00" + src.AgentID))
		key := hex.EncodeToString(sum[:])
		path := transcripts.Path(src.SessionID, src.AgentID)
		identity := cacheSplitMissing
		if path != "" {
			if id, err := hookflow.FinopsSourceIdentity(path); err == nil {
				identity = id
			}
		}
		if identity == cacheSplitMissing || prev.Read[key] == identity {
			next.Read[key] = identity
			continue
		}
		if files == cacheSplitMaxFiles || ctx.Err() != nil {
			next.More = true
			if old, seen := prev.Read[key]; seen {
				next.Read[key] = old
			}
			continue
		}
		files++
		next.Read[key] = identity
		calls, err := transcripts.ReadCalls(path, src.AgentID != "")
		if err != nil {
			continue
		}
		splits = append(splits, finops.MatchCacheSplits(src.Calls, calls)...)
	}
	if len(splits) > 0 {
		if _, err := store.ApplyCacheSplits(status.Epoch, splits); err != nil {
			// The transcripts stay unread, so a later pass reads them again.
			settle()
			return
		}
	}
	saveCacheSplitState(home, next)
}
