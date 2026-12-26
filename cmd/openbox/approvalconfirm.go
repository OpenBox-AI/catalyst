package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/selflaunch"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A lasting reply typed in the agent's chat is confirmed out of band
// (hookflow/replyconfirm.go). The hook starts `openbox approval-confirm
// --request <file>`, detached, and answers the prompt at once; this process
// waits its turn (one prompt at a time on the account), shows the system
// prompt with what the record would grant, and only on yes re-applies the
// same reply with a confirmer installed, so the record is sealed through
// approvalsig.SealConfirmed. A no sticks to the attempt: the same reply in
// the same session is not asked again.
//
// The pass that asks and the pass that seals are matched on the record's
// digest (approvalsig.Confirmation), not its summary: a summary is cut short,
// so two different records can read the same, and only the one the developer
// was shown is sealed.
//
// The prompt is macOS's own authentication prompt (confirmOutOfBand). On
// Windows a lasting record is signed only in the approval service's consent
// window on the secure desktop, bound to the record's bytes
// (approvalsig.ConsentSigner), so the sealing pass shows that window itself
// and no separate prompt is shown first; a change that is not a record is
// asked in the plain consent window. Other systems have no prompt an agent
// cannot answer: there, as with every weakening command (confirmLasting),
// the reply proceeds under its existing gate, recorded as typed. The
// exception is the developer's Allow once for a Catalyst hard block
// (hookflow.ConfirmCatalyst): its only gate is this prompt, so a machine
// without one refuses it, and the hard block stays.
//
// The bookkeeping in approval-confirm/state.json (recent prompts, declined
// attempts) is in a folder the agent's account can write. It is advisory: it
// can only suppress a prompt (a decline is not asked again, a burst is
// refused), never stand in for the developer's yes, which comes from the
// system prompt alone. An agent that deletes it gets more prompts, each of
// which the developer still has to answer, one at a time (prompt.lock) and,
// on Windows, at most a few a minute by the service's own count.

// replyConfirmMaxPrompts bounds the prompts one reply may show: a reply
// whose records name different things (a batch of drift answers) asks once
// for each.
const replyConfirmMaxPrompts = 4

// replyPromptLockWait bounds how long a confirmation waits for the one open
// before it.
const replyPromptLockWait = oobConfirmTimeout + time.Minute

// replyPromptName is what the hook tells the developer to look for, or ""
// where there is no system prompt.
func replyPromptName() string {
	switch runtime.GOOS {
	case "darwin":
		return "the macOS prompt (Touch ID or your password)"
	case "windows":
		return "the OpenBox window on the secure desktop"
	}
	return ""
}

// replyPrompt shows the system prompt for the summary of one reply of kind
// (a hookflow.ConfirmRequest kind). A seam: on macOS it is
// confirmOutOfBand (which every test fakes), on Windows the approval
// service's consent window.
var replyPrompt = func(stderr io.Writer, kind, summary string) error {
	if runtime.GOOS == "windows" {
		return serviceConsentFn(summary)
	}
	return confirmOutOfBand(stderr, replyPromptReason(kind, summary))
}

// catalystPromptLead opens the macOS prompt for a hard block's release. With
// it, the longest summary the record package makes
// (constraints.MaxCatalystConfirmSummary) fits within weakeningReason's
// bound, so the action the summary leads with is never cut.
const catalystPromptLead = "let your agent run one held action past an OpenBox protection: "

// replyPromptReason is the macOS prompt's reason for one reply of kind.
func replyPromptReason(kind, summary string) string {
	lead := "record this lasting answer from your agent's chat: "
	if kind == hookflow.ConfirmCatalyst {
		lead = catalystPromptLead
	}
	return weakeningReason(lead+summary, nil)
}

// replyConfirmCapable reports whether this machine can show a system prompt
// the agent cannot answer: the pinned macOS helper in the
// administrator-owned engine folder, or the Windows approval service's
// consent window.
func replyConfirmCapable() bool {
	switch runtime.GOOS {
	case "darwin":
		return outOfBandConfirmCapable()
	case "windows":
		return true
	}
	return false
}

// startReplyConfirmation starts the detached confirmation process for the
// request at path: this same binary, which the managed hooks run from the
// administrator-owned engine.
func startReplyConfirmation(path string) error {
	if runtime.GOOS == "darwin" && !outOfBandConfirmCapable() {
		return errors.New("this openbox has no macOS confirmation helper beside it; use the OpenBox app's openbox, or a release build")
	}
	exe, err := selflaunch.Path()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "approval-confirm", "--request", path)
	cmd.Dir = filepath.Dir(path)
	detachFinopsWorker(cmd) // the same detachment the FinOps worker uses
	if err := startSelf(cmd); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// runApprovalHelper dispatches the hidden approval verbs.
func (a *app) runApprovalHelper(args []string) int {
	switch args[0] {
	case "approval-confirm":
		return a.runApprovalConfirm(args[1:])
	case "approval-consent":
		return a.runApprovalConsent(args[1:])
	case "approval-key":
		return a.runApprovalKey(args[1:])
	}
	return a.errorf("unknown approval verb %q", args[0])
}

// runApprovalConfirm is `openbox approval-confirm --request <file>`.
func (a *app) runApprovalConfirm(args []string) int {
	fs := a.newFlagSet("openbox approval-confirm")
	path := fs.String("request", "", "the confirmation request the hook wrote")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *path == "" || fs.NArg() != 0 {
		return a.errorf("usage: openbox approval-confirm --request <file> (started by the hook)")
	}
	req, err := hookflow.LoadConfirmRequest(*path)
	if err != nil {
		return a.errorf("approval-confirm: %v", err)
	}
	defer hookflow.FinishConfirm(*path)
	line, err := a.confirmReply(req)
	outcome := "confirmed"
	switch {
	case errors.Is(err, errNotConfirmed):
		outcome = "declined"
	case err != nil:
		outcome = "failed"
	}
	trace.Emit(trace.Record{SessionID: req.Scope.SessionID, Stage: trace.StageApproval, Outcome: "confirm_" + outcome,
		Detail: map[string]any{"op": "confirm", "kind": req.Kind}})
	if err != nil {
		return a.errorf("approval-confirm: %v", err)
	}
	fmt.Fprintln(a.stdout, line)
	return exitOK
}

// confirmReply shows req's prompt, in turn, and re-applies it on yes.
func (a *app) confirmReply(req hookflow.ConfirmRequest) (string, error) {
	dir, err := hookflow.ConfirmDir()
	if err != nil {
		return "", err
	}
	lock := flock.New(filepath.Join(dir, "prompt.lock"), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), replyPromptLockWait)
	defer cancel()
	if ok, err := lock.TryLockContext(ctx, 250*time.Millisecond); err != nil || !ok {
		return "", fmt.Errorf("another confirmation is still open: %v", err)
	}
	defer func() { _ = lock.Unlock() }()
	if declined, err := hookflow.ConfirmDeclined(req); err != nil {
		return "", err
	} else if declined {
		return "", errNotConfirmed
	}
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	logger := log.New(a.stderr, "openbox: ", 0)
	c := &replyConfirmer{req: req, stderr: a.stderr, confirmed: map[[sha256.Size]byte]bool{}}
	// The reply is applied with a confirmer that seals only what the
	// developer already confirmed. A record not confirmed yet stops the
	// pass (errConfirmLater: the record package records nothing) and is
	// shown in the system prompt after the pass, so no prompt is up while
	// the session, allow or acknowledgement files are locked; on yes the
	// reply is applied again. On Windows the window that signs a lasting
	// record is shown by the sealing pass itself.
	for {
		declines := consentDeclines.Load()
		line, pending, err := applyConfirmedPass(home, logger, req, c.confirmed)
		if consentDeclines.Load() != declines {
			return "", c.declined()
		}
		if pending == nil {
			return line, err
		}
		if err := c.ask(*pending); err != nil {
			return "", err
		}
	}
}

// consentDeclines counts the developer's noes in the Windows consent window
// that signs a lasting record (approvalClient.SignConfirmed). A record
// package may report that no only as a line of text; the count lets the
// confirmation process see it and make the decline stick.
var consentDeclines atomic.Int64

func noteConsentDeclined() { consentDeclines.Add(1) }

// errConfirmLater stops a pass at a record the developer has not confirmed
// yet.
var errConfirmLater = errors.New("waiting for the developer's confirmation")

// applyConfirmedPass applies req once, sealing only confirmed digests, and
// returns the first confirmation that still needs the developer (nil when
// none did). The re-applied reply writes the session's records, as a hook
// does, so it shares the hooks' hold against a desktop transfer.
func applyConfirmedPass(home string, logger *log.Logger, req hookflow.ConfirmRequest, confirmed map[[sha256.Size]byte]bool) (line string, pending *approvalsig.Confirmation, err error) {
	release, err := tryDesktopTransferReadLock(home)
	if err != nil {
		return "", nil, fmt.Errorf("a desktop transfer holds OpenBox's data; type the answer again once it is done: %w", err)
	}
	defer release()
	restore := approvalsig.SetRecordConfirmer(func(c approvalsig.Confirmation) error {
		if confirmed[c.Digest] {
			return nil
		}
		if pending == nil {
			pending = &c
		}
		return errConfirmLater
	})
	defer restore()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	line, err = hookflow.ApplyConfirmedReply(ctx, logger, req)
	return line, pending, err
}

// replyConfirmer asks the developer about one reply's records: once per
// distinct digest, at most replyConfirmMaxPrompts times, and a no sticks to
// the attempt.
type replyConfirmer struct {
	req       hookflow.ConfirmRequest
	stderr    io.Writer
	confirmed map[[sha256.Size]byte]bool
	shown     int
}

// ask shows c's summary in the system prompt; nil means the developer
// confirmed it. Where the signer shows its own window bound to the records
// (Windows), a confirmation that seals records is left to that window.
func (c *replyConfirmer) ask(p approvalsig.Confirmation) error {
	if c.confirmed[p.Digest] {
		return fmt.Errorf("the confirmed answer could not be recorded")
	}
	if c.shown >= replyConfirmMaxPrompts {
		return fmt.Errorf("this answer asks for more than %d confirmations; answer its parts one at a time", replyConfirmMaxPrompts)
	}
	// Where the system has a prompt, each one shown counts against the
	// account's rate.
	if replyPromptName() != "" {
		if err := hookflow.NoteConfirmPrompt(); err != nil {
			return err
		}
	}
	c.shown++
	if p.Records > 0 && approvalsig.SignerConfirms() {
		c.confirmed[p.Digest] = true
		return nil
	}
	err := replyPrompt(c.stderr, c.req.Kind, p.Summary)
	switch {
	case err == nil, runtime.GOOS != "windows" && errors.Is(err, errNoOutOfBandConfirm) && c.req.Kind != hookflow.ConfirmCatalyst:
		// errNoOutOfBandConfirm: no system prompt here; the reply proceeds
		// under its existing gate, as every weakening command does where
		// there is no prompt. A hard block's release has no other gate, so
		// it is refused instead.
		c.confirmed[p.Digest] = true
		return nil
	case errors.Is(err, errNotConfirmed):
		return c.declined()
	}
	return err
}

// declined makes the developer's no stick to the attempt.
func (c *replyConfirmer) declined() error {
	if derr := hookflow.DeclineConfirm(c.req); derr != nil {
		return errors.Join(errNotConfirmed, derr)
	}
	return errNotConfirmed
}

// confirmedCommand installs, for one CLI command the developer already
// confirmed out of band (confirmDeveloperLasting), the confirmer that lets
// its lasting records be sealed, and returns the function that removes it.
// The command's own confirmation is the developer's answer, so the confirmer
// asks nothing more; on Windows the record's signature still comes only from
// the consent window that shows it (approvalsig.ConsentSigner).
func confirmedCommand() (restore func()) {
	return approvalsig.SetConfirmer(func(string, string) error { return nil })
}
