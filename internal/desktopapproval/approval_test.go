package desktopapproval

import (
	"context"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func example() request {
	return request{Action: Action{Provider: "codex", Agent: "agent", Checkout: "/repo",
		Session: "session", Turn: "turn", Directory: "/repo", Fingerprint: strings.Repeat("1", 64),
		Changes: strings.Repeat("2", 64), Kind: "scope", Revision: 3},
		Op: "hold", Attempt: "first", Tool: "apply_patch", Summary: "edit /repo/a", WaitMS: 1000}
}

func TestGrantRequiresDialogAndMatchesExactlyOnce(t *testing.T) {
	ctx := context.Background()
	var displayed atomic.Int32
	b := broker{actions: map[Action]heldAction{}, show: func(context.Context, request) bool {
		displayed.Add(1)
		return true
	}}
	initial := example()
	forged := initial
	forged.Op = "approve"
	if got := b.resolve(ctx, forged); got != "blocked" || displayed.Load() != 0 {
		t.Fatalf("forged approval = %q, dialogs = %d", got, displayed.Load())
	}
	take := initial
	take.Op, take.Attempt = "take", "retry"
	if got := b.resolve(ctx, take); got != "blocked" {
		t.Fatalf("retry without dialog = %q", got)
	}
	if got := b.resolve(ctx, initial); got != "approved" {
		t.Fatalf("human approval = %q", got)
	}
	for name, mutate := range map[string]func(*request){
		"first attempt":   func(r *request) { r.Attempt = initial.Attempt },
		"other provider":  func(r *request) { r.Provider = "muse" },
		"other session":   func(r *request) { r.Session = "other" },
		"other turn":      func(r *request) { r.Turn = "other" },
		"other checkout":  func(r *request) { r.Checkout = "/other" },
		"other directory": func(r *request) { r.Directory = "/other" },
		"other goal":      func(r *request) { r.Revision++ },
		"other input":     func(r *request) { r.Fingerprint = strings.Repeat("3", 64) },
		"other path":      func(r *request) { r.Changes = strings.Repeat("4", 64) },
		"other check":     func(r *request) { r.Kind = "goal" },
	} {
		t.Run(name, func(t *testing.T) {
			different := take
			mutate(&different)
			if got := b.resolve(ctx, different); got != "blocked" {
				t.Fatalf("mismatched retry = %q", got)
			}
		})
	}
	if got := b.resolve(ctx, take); got != "allow" {
		t.Fatalf("exact retry = %q", got)
	}
	take.Attempt = "third"
	if got := b.resolve(ctx, take); got != "blocked" {
		t.Fatalf("consumed grant = %q", got)
	}
	if got := b.resolve(ctx, initial); got != "blocked" || displayed.Load() != 1 {
		t.Fatalf("replayed hold = %q, dialogs = %d", got, displayed.Load())
	}
}

func TestCanceledAndExpiredDialogCannotGrant(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	b := broker{actions: map[Action]heldAction{}, show: func(context.Context, request) bool {
		cancel()
		return true
	}}
	r := example()
	if got := b.resolve(ctx, r); got != "blocked" {
		t.Fatalf("canceled dialog = %q", got)
	}
	b.actions[r.Action] = heldAction{initial: "first", approved: true, expires: time.Now().Add(-time.Second)}
	r.Op, r.Attempt = "take", "retry"
	if got := b.resolve(context.Background(), r); got != "blocked" {
		t.Fatalf("expired grant = %q", got)
	}
}

func TestReservationCanBeReleasedAfterRefusalAndCommittedOnce(t *testing.T) {
	ctx := context.Background()
	b := broker{actions: map[Action]heldAction{}, show: func(context.Context, request) bool { return true }}
	r := example()
	if got := b.resolve(ctx, r); got != "approved" {
		t.Fatalf("shown approval = %q", got)
	}
	r.Attempt, r.Claim = "first-retry", "first-claim"
	apply := func(req request, op, want string) {
		t.Helper()
		req.Op = op
		if got := b.resolve(ctx, req); got != want {
			t.Fatalf("%s = %q, want %q", op, got, want)
		}
	}
	apply(r, "reserve", "allow")
	apply(r, "check", "allow")
	second := r
	second.Attempt, second.Claim = "second-retry", "second-claim"
	apply(second, "reserve", "blocked")
	apply(second, "release", "blocked")
	legacy := second
	legacy.Claim = ""
	apply(legacy, "take", "blocked")
	apply(r, "release", "allow")

	apply(second, "reserve", "allow")
	apply(r, "release", "blocked")
	apply(second, "commit", "allow")
	apply(second, "commit", "blocked")
	apply(legacy, "take", "blocked")
}

// Only the dialog's Allow once exit status approves. A clean exit (what a
// quit from the Dock or an Apple Event gives), the Keep blocked status, a
// crash or a kill all keep the edit blocked.
func TestOnlyTheAllowExitStatusApproves(t *testing.T) {
	run := func(script string) error { return exec.Command("/bin/sh", "-c", script).Run() }
	for _, tc := range []struct {
		script string
		want   bool
	}{
		{"exit 42", true},
		{"exit 0", false},
		{"exit 2", false},
		{"exit 1", false},
		{"kill -9 $$", false},
	} {
		if got := dialogApproved(run(tc.script)); got != tc.want {
			t.Errorf("%q approved = %v, want %v", tc.script, got, tc.want)
		}
	}
	if dialogApproved(nil) {
		t.Error("a process that exited with status 0 approved")
	}
}
