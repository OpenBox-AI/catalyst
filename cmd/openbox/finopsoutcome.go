package main

import (
	"context"
	"errors"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// finopsOutcomeTimeout bounds every git read one outcome makes. It stays under
// the desktop runner's 30 s limit so the app gets an answer, not a kill.
const finopsOutcomeTimeout = 25 * time.Second

// maxWorkItemIDLen bounds a work item id on the command line; real ids are a
// prefix and 24 hex digits.
const maxWorkItemIDLen = 128

// validWorkItemArg accepts an opaque work item id that cannot be read as a
// flag: ASCII letters, digits, '-' and '_', starting with a letter or digit.
func validWorkItemArg(id string) bool {
	if id == "" || len(id) > maxWorkItemIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '-' && c != '_') {
			return false
		}
	}
	return true
}

// parseFinopsOutcomeArgs accepts exactly `--work-item <id> --json`, in either
// order.
func parseFinopsOutcomeArgs(args []string) (string, error) {
	id, json := "", false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			if json {
				return "", finops.ErrInvalid
			}
			json = true
		case "--work-item":
			if id != "" || i+1 >= len(args) || !validWorkItemArg(args[i+1]) {
				return "", finops.ErrInvalid
			}
			id = args[i+1]
			i++
		default:
			return "", finops.ErrInvalid
		}
	}
	if !json || id == "" {
		return "", finops.ErrInvalid
	}
	return id, nil
}

// runFinopsOutcome prints the commits linked to one task. It reads the local
// ledger and the task's checkouts only; commit subjects never leave this
// machine.
func (a *app) runFinopsOutcome(args []string) int {
	id, err := parseFinopsOutcomeArgs(args)
	if err != nil {
		return a.finopsFailure(err)
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.finopsFailure(err)
	}
	store, err := openInteractiveFinopsStore(home)
	if err != nil {
		return a.finopsFailure(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), finopsOutcomeTimeout)
	defer cancel()
	data, err := store.Outcome(ctx, id, gitHistory{})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		err = finops.ErrUnavailable
	}
	if err != nil {
		return a.finopsFailure(err)
	}
	return a.finopsDocument("outcome", data)
}

// gitHistory reads a checkout through the git package's read-only history
// helpers.
type gitHistory struct{}

func (gitHistory) Project(ctx context.Context, checkout string) (string, error) {
	return finops.ProjectIDContext(ctx, checkout)
}

func (gitHistory) Stamped(ctx context.Context, checkout string, since time.Time, limit int) ([]finops.HistoryCommit, int, bool, error) {
	commits, scanned, bounded, err := obgit.Git{Dir: checkout}.StampedCommits(ctx, since, limit)
	if err != nil {
		return nil, 0, false, err
	}
	out := make([]finops.HistoryCommit, len(commits))
	for i, c := range commits {
		out[i] = finops.HistoryCommit{SHA: c.SHA, Subject: c.Subject, AuthorTime: c.AuthorTime, Sessions: c.Sessions}
	}
	return out, scanned, bounded, nil
}

func (gitHistory) Lines(ctx context.Context, checkout string, shas []string) (map[string]finops.CommitLines, error) {
	counts, err := obgit.Git{Dir: checkout}.LineCounts(ctx, shas)
	if err != nil {
		return nil, err
	}
	out := make(map[string]finops.CommitLines, len(counts))
	for sha, c := range counts {
		out[sha] = finops.CommitLines{Added: c.Added, Removed: c.Removed}
	}
	return out, nil
}

func (gitHistory) Landed(ctx context.Context, checkout string, shas []string) (finops.Landing, error) {
	g := obgit.Git{Dir: checkout}
	bases, missing, err := g.BaseRefs(ctx)
	if err != nil || len(bases) == 0 {
		return finops.Landing{Missing: missing}, err
	}
	landed, err := g.Landed(ctx, bases, shas)
	if err != nil {
		return finops.Landing{}, err
	}
	return finops.Landing{Bases: bases, Missing: missing, Commits: landed}, nil
}
