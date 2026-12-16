package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Work named from a prompt line or a date while the model was unavailable is
// named again by the default model, a few items per worker run.

// finopsTitleStateFile counts, per work item, how often the model was asked
// to name it, so work the model cannot name is asked about a bounded number
// of times. The ledger is not used for this: a failed call is not a ledger
// fact and would otherwise cost a journal record per attempt.
const finopsTitleStateFile = "finops-title-state.json"

const (
	finopsTitleStateVersion = 1
	finopsTitlesPerPass     = 2
	finopsTitleAttempts     = 2
	// finopsTitleBackoff spaces passes that asked the model and named
	// nothing, so an outage does not spend every item's attempts at once.
	finopsTitleBackoff = 15 * time.Minute
)

type finopsTitleState struct {
	Version int `json:"version"`
	// More is set while listed work still has attempts left.
	More bool `json:"more,omitempty"`
	// NotBefore holds the next pass back after one that named nothing.
	NotBefore time.Time      `json:"not_before,omitzero"`
	Attempts  map[string]int `json:"attempts,omitempty"`
}

// errFinopsNoModel is a describer's answer when no default model is chosen:
// nothing was asked, so no attempt is counted.
var errFinopsNoModel = errors.New("no default model")

type finopsDescriber func(context.Context, finops.TitleCandidate) (string, error)

// finopsModel is the default model at its lowest listed reasoning effort, the
// one FinOps classification and naming run on.
var finopsModel = func(ctx context.Context) lms.Selection {
	return lms.LowestEffort(ctx, lms.ResolveDefault(ctx))
}

// finopsClient is replaced in tests by a client answering through Respond.
var finopsClient = func(sel lms.Selection) *lms.Client {
	return &lms.Client{Logger: log.New(io.Discard, "", 0), Selection: sel}
}

// finopsTitleNow is replaced in tests to step past the backoff.
var finopsTitleNow = time.Now

func finopsTitleStatePath(home string) string { return filepath.Join(home, finopsTitleStateFile) }

func loadFinopsTitleState(home string) (finopsTitleState, bool) {
	var st finopsTitleState
	raw, err := devconfig.ReadRegular(finopsTitleStatePath(home), 1<<20)
	if err != nil || json.Unmarshal(raw, &st) != nil || st.Version != finopsTitleStateVersion {
		return finopsTitleState{}, false
	}
	return st, true
}

// finopsTitleSpawnDue is the hook-path gate: a worker is started for naming
// only while listed work has attempts left and no backoff holds it. New work
// is created by a worker, whose own pass then sees it.
func finopsTitleSpawnDue(home string) bool {
	st, _ := loadFinopsTitleState(home)
	return st.More && !finopsTitleNow().Before(st.NotBefore)
}

// finopsTitleAllowed reports whether a candidate's prompt text may be sent to
// the model: only under content capture for the tool the prompt came from.
// A candidate whose tool is unknown is never sent.
func finopsTitleAllowed(c finops.TitleCandidate) bool {
	if c.Provider == "" {
		return false
	}
	allowed, err := devconfig.ResolveContentCaptureFor(c.Provider)
	return err == nil && allowed
}

// finopsTitleObserver records each naming call as analysis usage of the work
// it names, the same shape a classification attempt records.
func finopsTitleObserver(store *finops.Store, epoch uint64, c finops.TitleCandidate) lms.InvocationObserver {
	job := finops.Job{ID: c.ItemID, Epoch: epoch, Project: c.Project, SessionID: c.ItemID}
	return func(event lms.InvocationEvent) error { return store.Record(finopsAttempt(job, event)) }
}

// describeFinopsWork asks the default model to name one piece of work. The
// client caps each call at the FinOps per-call limit.
func describeFinopsWork(store *finops.Store, model func() lms.Selection) finopsDescriber {
	return func(ctx context.Context, c finops.TitleCandidate) (string, error) {
		sel := model()
		if sel.Reason != "" || sel.Provider == "" {
			return "", errFinopsNoModel
		}
		text := c.Text
		for {
			raw, _ := json.Marshal(lms.FinopsTitlePayload{Context: text})
			if len(raw) <= lms.FinopsInputBytes {
				break
			}
			// The model sees only the redacted opening; keep it.
			text = strings.ToValidUTF8(text[:len(text)/2], "")
		}
		if store != nil {
			if status, err := store.Status(); err == nil {
				ctx = lms.WithInvocationObserver(ctx, lms.InvocationIdentity{Epoch: strconv.FormatUint(status.Epoch, 10), JobID: c.ItemID}, finopsTitleObserver(store, status.Epoch, c))
			}
		}
		r, err := finopsClient(sel).TitleFinops(ctx, lms.Session{Provider: sel.Provider, AgentID: "finops", CheckoutKey: lms.CheckoutKey(c.Project), SessionID: c.ItemID}, lms.FinopsTitlePayload{Context: text})
		return r.Title, err
	}
}

// runFinopsTitlePass names up to finopsTitlesPerPass listed items, one call at
// a time, after the dispatch budget. A call that ran counts as an attempt,
// whether it failed, timed out or returned no title, and work is asked about
// at most finopsTitleAttempts times; an empty answer or a last failed attempt
// replaces a prompt-line title with the project and date title; a call that expired in the inference
// queue never reached the model and counts nothing. A pass that asked and
// named nothing holds the next one back by finopsTitleBackoff. State is
// written only when it changes.
func runFinopsTitlePass(store *finops.Store, home string, describe finopsDescriber) {
	release, ok, err := store.TryWorkerLease("titles")
	if err != nil || !ok {
		return
	}
	defer release()
	status, err := store.Status()
	if err != nil {
		return
	}
	// Untimed date titles and model titles that say nothing are dated first,
	// with no model call.
	_, _ = store.RepairTitles(status.Epoch)
	prev, _ := loadFinopsTitleState(home)
	now := finopsTitleNow()
	if now.Before(prev.NotBefore) {
		return
	}
	candidates, err := store.TitleCandidates(status.Epoch)
	if err != nil {
		return
	}
	next := finopsTitleState{Attempts: map[string]int{}}
	var todo []finops.TitleCandidate
	for _, c := range candidates {
		if n := prev.Attempts[c.ItemID]; n > 0 {
			next.Attempts[c.ItemID] = n
		}
		if next.Attempts[c.ItemID] >= finopsTitleAttempts {
			// Work the model could not name keeps no prompt line as a title.
			_, _ = store.ApplyDateTitle(status.Epoch, c.ItemID, c.Title)
			continue
		}
		if finopsTitleAllowed(c) {
			todo = append(todo, c)
		} else if c.Source == "prompt" {
			// Its text may not go to the model; its prompt line goes too.
			_, _ = store.ApplyDateTitle(status.Epoch, c.ItemID, c.Title)
		}
	}
	asked, named := 0, false
	// Resolved work was named here, or renamed by a developer or a
	// classification since it was listed; either way it needs no more calls.
	resolved := map[string]bool{}
	for _, c := range todo {
		if asked == finopsTitlesPerPass {
			break
		}
		title, err := describe(context.Background(), c)
		if errors.Is(err, errFinopsNoModel) {
			todo = nil
			break
		}
		asked++
		var failure *lms.Error
		if errors.As(err, &failure) && failure.Code == lms.CodeQueuePressure {
			break
		}
		next.Attempts[c.ItemID]++
		// An empty answer, or a last attempt that failed, dates the work
		// rather than leave its prompt line; a later answer still names it.
		if title == "" && (err == nil || next.Attempts[c.ItemID] >= finopsTitleAttempts) {
			_, _ = store.ApplyDateTitle(status.Epoch, c.ItemID, c.Title)
		}
		if err != nil || title == "" {
			continue
		}
		applied, err := store.ApplyTitle(status.Epoch, c.ItemID, c.Title, title)
		if errors.Is(err, finops.ErrInvalid) {
			// A title that says nothing is no better than an empty answer.
			_, _ = store.ApplyDateTitle(status.Epoch, c.ItemID, c.Title)
		}
		if err == nil {
			resolved[c.ItemID] = true
			if applied {
				named = true
				delete(next.Attempts, c.ItemID)
			}
		}
	}
	for _, c := range todo {
		if !resolved[c.ItemID] && next.Attempts[c.ItemID] < finopsTitleAttempts {
			next.More = true
			break
		}
	}
	if asked > 0 && !named && next.More {
		next.NotBefore = now.Add(finopsTitleBackoff).UTC()
	}
	if next.More == prev.More && next.NotBefore.Equal(prev.NotBefore) && maps.Equal(next.Attempts, prev.Attempts) {
		return
	}
	next.Version = finopsTitleStateVersion
	if raw, err := json.Marshal(next); err == nil {
		_ = atomicfile.Write(finopsTitleStatePath(home), append(raw, '\n'), 0o600)
	}
}
