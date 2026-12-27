// Package desktopapproval mediates local, single-use goal-drift approvals.
package desktopapproval

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

const (
	socketName    = "approval.sock"
	maxFrame      = 32768
	grantLifetime = 45 * time.Second
	maxPrompt     = 20 * time.Second
)

// Action binds approval to a provider call, its turn and goal, and both the
// canonical tool input and its resolved changes.
type Action struct {
	Provider, Agent, Checkout, Session, Turn, Directory string
	Fingerprint, Changes, Kind                          string
	Revision                                            int
}

type request struct {
	Action
	Op, Attempt, Tool, Summary string
	Claim                      string
	WaitMS                     int64
}

type reply struct{ Result string }

// The hook and the broker prove themselves to each other inside the
// exchange, with the approval key; neither trusts what the operating system
// says about the other end of the socket. On macOS a unix socket's peer (its
// pid, and its audit token too) is whichever process last used the socket,
// as that process is now, so a stranger that connects or listens and then
// execs the genuine OpenBox passes any such check.
//
// The broker opens with a fresh challenge (hello). The hook answers with its
// request, signed in the hook role over that challenge, and a challenge of
// its own (signedRequest). The broker shows or resolves only a request that
// verifies, and answers with the result signed in the broker role over the
// hook's challenge, the request's exact bytes and the result
// (signedReply). The hook acts only on a result that verifies. Anything
// else, a peer on the old protocol included, is a refusal.
type hello struct {
	Challenge string `json:"challenge"`
}

type signedRequest struct {
	Challenge string `json:"challenge"`
	Request   []byte `json:"request"`
	Sig       string `json:"sig"`
}

type signedReply struct {
	Result string `json:"result"`
	Sig    string `json:"sig"`
}

// peerID is the signed request id: the request's own bytes are what each
// signature binds, so the id only names the channel.
const peerID = "desktop-approval"

func encodeChallenge(c approvalsig.Challenge) string { return hex.EncodeToString(c[:]) }

func decodeChallenge(s string) (approvalsig.Challenge, bool) {
	var c approvalsig.Challenge
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != len(c) {
		return c, false
	}
	copy(c[:], raw)
	return c, true
}

func valid(r request) bool {
	for _, value := range []string{r.Provider, r.Agent, r.Checkout, r.Session, r.Turn, r.Directory, r.Kind, r.Attempt} {
		if value == "" || len(value) > 4096 {
			return false
		}
	}
	for _, digest := range []string{r.Fingerprint, r.Changes} {
		if len(digest) != 64 {
			return false
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return false
		}
	}
	if r.Attempt == r.Fingerprint || len(r.Tool) > 100 || len(r.Summary) > 4096 {
		return false
	}
	switch r.Provider {
	case "claude-code", "codex", "muse":
		switch r.Op {
		case "hold":
			return r.Claim == "" && r.Tool != "" && r.Summary != "" && r.WaitMS > 0
		case "take":
			return r.Claim == ""
		case "reserve", "check", "release", "commit":
			return r.Claim != "" && len(r.Claim) <= 128
		}
	}
	return false
}

func frame[T any](r io.Reader) (T, error) {
	var value T
	line, err := bufio.NewReaderSize(r, maxFrame).ReadSlice('\n')
	if err != nil {
		return value, err
	}
	err = json.Unmarshal(line, &value)
	return value, err
}

// ApprovedExitCode is the dialog's exit status for its Allow once button,
// the only answer that approves. Every other end of the dialog, a status 0
// from a quit included, keeps the edit blocked.
const ApprovedExitCode = 42

// dialogApproved reads the dialog's answer from how its process ended
// (cmd.Wait's error): approved only for ApprovedExitCode.
func dialogApproved(waitErr error) bool {
	var exit *exec.ExitError
	return errors.As(waitErr, &exit) && exit.ExitCode() == ApprovedExitCode
}

// Available reports whether this CLI was built with the native Desktop dialog.
func Available() bool { return dialogSupported() }

type Client struct{ Home string }

// Take consumes an approved retry. Unavailable, reused, and mismatched
// requests all leave the underlying drift verdict in effect.
func (c Client) Take(ctx context.Context, action Action, attempt string) bool {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	return c.exchange(ctx, request{Action: action, Attempt: attempt, Op: "take"}) == "allow"
}

func (c Client) Reserve(ctx context.Context, action Action, attempt, claim string) bool {
	return c.claim(ctx, action, attempt, claim, "reserve")
}

func (c Client) Check(ctx context.Context, action Action, attempt, claim string) bool {
	return c.claim(ctx, action, attempt, claim, "check")
}

func (c Client) Release(ctx context.Context, action Action, attempt, claim string) bool {
	return c.claim(ctx, action, attempt, claim, "release")
}

func (c Client) Commit(ctx context.Context, action Action, attempt, claim string) bool {
	return c.claim(ctx, action, attempt, claim, "commit")
}

func (c Client) claim(ctx context.Context, action Action, attempt, claim, op string) bool {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	return c.exchange(ctx, request{Action: action, Attempt: attempt, Claim: claim, Op: op}) == "allow"
}

// Hold waits for Desktop to display the choice. Its affirmative result only
// tells the agent to retry; the first attempt is always denied by the caller.
func (c Client) Hold(ctx context.Context, action Action, attempt, tool, summary string) bool {
	ctx, cancel := context.WithTimeout(ctx, maxPrompt+time.Second)
	defer cancel()
	end, _ := ctx.Deadline()
	wait := min(time.Until(end)-250*time.Millisecond, maxPrompt)
	if wait < time.Second {
		return false
	}
	return c.exchange(ctx, request{Action: action, Attempt: attempt, Op: "hold",
		Tool: tool, Summary: summary, WaitMS: wait.Milliseconds()}) == "approved"
}

func (c Client) exchange(ctx context.Context, r request) string {
	if !filepath.IsAbs(c.Home) || !valid(r) {
		return ""
	}
	dialed, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(c.Home, socketName))
	if err != nil {
		return ""
	}
	defer dialed.Close()
	conn := dialed.(*net.UnixConn)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	in := bufio.NewReaderSize(conn, maxFrame)
	h, err := frame[hello](in)
	if err != nil {
		return ""
	}
	brokerChallenge, ok := decodeChallenge(h.Challenge)
	if !ok {
		return ""
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sig, err := approvalsig.ProcessPeerSigner(approvalsig.RoleHook).Sign(brokerChallenge, peerID, raw)
	if err != nil {
		return ""
	}
	mine, err := approvalsig.NewChallenge()
	if err != nil {
		return ""
	}
	if err := json.NewEncoder(conn).Encode(signedRequest{Challenge: encodeChallenge(mine), Request: raw, Sig: sig}); err != nil {
		return ""
	}
	answer, err := frame[signedReply](in)
	if err != nil {
		return ""
	}
	if approvalsig.VerifyProcessPeer(approvalsig.RoleBroker, mine, peerID,
		approvalsig.AnswerPayload(raw, []byte(answer.Result)), answer.Sig) != nil {
		return ""
	}
	return answer.Result
}

type heldAction struct {
	initial  string
	expires  time.Time
	approved bool
	attempt  string
	claim    string
}

type broker struct {
	mu      sync.Mutex
	actions map[Action]heldAction
	showing bool
	show    func(context.Context, request) bool
	sign    *approvalsig.PeerSigner
}

func newBroker(sign *approvalsig.PeerSigner, show func(context.Context, request) bool) *broker {
	return &broker{actions: make(map[Action]heldAction), sign: sign, show: show}
}

func (b *broker) resolve(ctx context.Context, r request) string {
	if !valid(r) {
		return "blocked"
	}
	b.mu.Lock()
	now := time.Now()
	for key, item := range b.actions {
		if !now.Before(item.expires) {
			delete(b.actions, key)
		}
	}
	item, exists := b.actions[r.Action]
	if r.Op != "hold" {
		defer b.mu.Unlock()
		if ctx.Err() != nil || !exists || !item.approved || r.Attempt == item.initial {
			return "blocked"
		}
		matches := item.claim != "" && item.claim == r.Claim && item.attempt == r.Attempt
		switch r.Op {
		case "reserve":
			if item.claim != "" && !matches {
				return "blocked"
			}
			item.attempt, item.claim = r.Attempt, r.Claim
		case "check", "release", "commit":
			if !matches {
				return "blocked"
			}
			if r.Op != "check" {
				item.attempt, item.claim = "", ""
				item.approved = r.Op == "release"
			}
		case "take":
			if item.claim != "" {
				return "blocked"
			}
			item.approved = false
		}
		b.actions[r.Action] = item
		return "allow"
	}
	if exists || b.showing || len(b.actions) >= 128 {
		b.mu.Unlock()
		return "blocked"
	}
	b.showing = true
	item = heldAction{initial: r.Attempt, expires: now.Add(maxPrompt + grantLifetime)}
	b.actions[r.Action] = item
	b.mu.Unlock()

	wait := min(r.WaitMS, maxPrompt.Milliseconds())
	dialog, cancel := context.WithTimeout(ctx, time.Duration(wait)*time.Millisecond)
	approved := b.show(dialog, r) && dialog.Err() == nil
	cancel()

	b.mu.Lock()
	defer b.mu.Unlock()
	b.showing = false
	if approved && ctx.Err() == nil {
		item.approved = true
		item.expires = time.Now().Add(grantLifetime)
		b.actions[r.Action] = item
		return "approved"
	}
	return "blocked"
}

func (b *broker) serve(ctx context.Context, conn *net.UnixConn) {
	defer conn.Close()
	mine, err := approvalsig.NewChallenge()
	if err != nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	if json.NewEncoder(conn).Encode(hello{Challenge: encodeChallenge(mine)}) != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	in := bufio.NewReaderSize(conn, maxFrame)
	signed, err := frame[signedRequest](in)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	var r request
	hookChallenge, ok := decodeChallenge(signed.Challenge)
	trusted := ok && approvalsig.VerifyProcessPeer(approvalsig.RoleHook, mine, peerID, signed.Request, signed.Sig) == nil &&
		json.Unmarshal(signed.Request, &r) == nil && valid(r) &&
		b.sign.Load() == nil // never show a choice whose answer cannot be signed
	if !trusted {
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = json.NewEncoder(conn).Encode(signedReply{Result: "blocked"})
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		// A hook that exited or sent a second message no longer owns this dialog.
		var extra [1]byte
		_, _ = conn.Read(extra[:])
		cancel()
	}()
	result := b.resolve(ctx, r)
	sig, err := b.sign.Sign(hookChallenge, peerID, approvalsig.AnswerPayload(signed.Request, []byte(result)))
	if err != nil {
		result, sig = "blocked", ""
	}
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = json.NewEncoder(conn).Encode(signedReply{Result: result, Sig: sig})
}

// Serve runs the broker for the lifetime of the Desktop process's stdin pipe.
func Serve(ctx context.Context, home, helper string, lifetime io.Reader) error {
	if !filepath.IsAbs(home) || !filepath.IsAbs(helper) || !dialogSupported() {
		return errors.New("native Desktop approval is unavailable")
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	listener, err := listen(home)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	go func() { _, _ = io.Copy(io.Discard, lifetime); cancel() }()
	// Desktop starts the broker before the install makes the key, so a missing
	// key does not end it: each request loads the key as it is then (serve).
	b := newBroker(approvalsig.ProcessPeerSigner(approvalsig.RoleBroker), func(ctx context.Context, r request) bool {
		return showDialog(ctx, helper, r)
	})
	workers := make(chan struct{}, 24)
	var active sync.WaitGroup
	defer func() { cancel(); active.Wait() }()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case workers <- struct{}{}:
			active.Add(1)
			go func() { defer active.Done(); defer func() { <-workers }(); b.serve(ctx, conn) }()
		default:
			_ = conn.Close()
		}
	}
}

func cleanLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if r < 32 || r == 127 || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, s)
}
