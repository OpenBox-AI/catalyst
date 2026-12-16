package finops

import "time"

const (
	// IdleAfter is how long open work must go untouched before it is
	// suggested for closing.
	IdleAfter = 7 * 24 * time.Hour
	// ReadyQuiet is how long work whose commits have all landed must go
	// untouched before it is suggested for completion.
	ReadyQuiet = 24 * time.Hour
)

// Suggestion kinds. A suggestion only ever proposes a status; the developer
// sets it.
const (
	SuggestReadyToClose = "ready_to_close"
	SuggestIdle         = "idle"
	SuggestIdleUnmerged = "idle_unmerged"
	SuggestActiveAgain  = "active_again"
)

// Suggestion proposes a status change from git and inactivity, never stored.
type Suggestion struct {
	Kind string `json:"kind"`
	// Since is the evidence time shown with it: when the work went quiet,
	// or when it became active again.
	Since time.Time `json:"since"`
	// Unmerged counts linked commits no base branch holds (idle_unmerged).
	Unmerged int `json:"unmerged,omitempty"`
	// Bases are the base branches the commits landed on (ready_to_close).
	Bases []string `json:"bases,omitempty"`
}

// suggestFor decides the one suggestion for a task from its stored status,
// when that was set, its last activity across its whole history, and its
// outcome. Only evidence newer than the status counts, so re-saving a status
// hides a suggestion until something new happens.
func suggestFor(item WorkItem, lastActivity time.Time, out Outcome, now time.Time) *Suggestion {
	statusAt := item.StatusSince()
	newCommit := false
	for _, c := range out.Commits {
		if c.AuthorTime.After(statusAt) {
			newCommit = true
			break
		}
	}
	switch item.Status {
	case "completed", "abandoned":
		if lastActivity.After(statusAt) {
			return &Suggestion{Kind: SuggestActiveAgain, Since: lastActivity}
		}
		if newCommit {
			return &Suggestion{Kind: SuggestActiveAgain, Since: out.Commits[0].AuthorTime}
		}
		return nil
	case "in_progress", "reopened":
	default:
		return nil
	}
	quietSince := statusAt
	if lastActivity.After(quietSince) {
		quietSince = lastActivity
	}
	quiet := now.Sub(quietSince)
	unmerged, unknown := 0, false
	for _, c := range out.Commits {
		switch {
		case c.Landed == nil:
			unknown = true
		case !*c.Landed:
			unmerged++
		}
	}
	if newCommit && unmerged == 0 && !unknown && complete(out) && quiet >= ReadyQuiet {
		return &Suggestion{Kind: SuggestReadyToClose, Since: quietSince, Bases: landedOn(out)}
	}
	if quiet < IdleAfter {
		return nil
	}
	if unmerged > 0 {
		return &Suggestion{Kind: SuggestIdleUnmerged, Since: quietSince, Unmerged: unmerged}
	}
	return &Suggestion{Kind: SuggestIdle, Since: quietSince}
}

// complete reports whether the outcome saw every commit the task could have
// linked: a checkout it could not read, a session with no checkout, a capped
// scan or expired detail may hide one that has not landed.
func complete(out Outcome) bool {
	return len(out.UnavailableCheckouts) == 0 && len(out.SessionsWithoutCheckout) == 0 && !out.BoundReached && !out.DetailExpired
}

// landedOn lists the base branches of the checkouts that hold linked commits.
func landedOn(out Outcome) []string {
	used := map[string]bool{}
	for _, c := range out.Commits {
		used[c.Checkout] = true
	}
	var bases []string
	seen := map[string]bool{}
	for _, scan := range out.Checkouts {
		if !used[scan.Path] {
			continue
		}
		for _, b := range scan.Bases {
			if !seen[b] {
				seen[b] = true
				bases = append(bases, b)
			}
		}
	}
	return bases
}
