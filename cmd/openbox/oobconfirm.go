package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
)

// A change that weakens OpenBox (a lower safety mode or preset, a safety
// report, a released session constraint or goal, loosened rules, a removed
// session protection, a pause, a standalone re-install, an uninstall) takes
// effect only after the developer confirms it out of band (confirmLasting).
// On macOS that is the system's own authentication prompt: Touch ID, or the
// account password. The prompt is drawn by the system, outside every
// terminal, so an agent running as the same user cannot answer it the way it
// can answer a y/N question through a pseudo-terminal. The CLI runs the
// signed helper (openbox-confirm) the install put in the administrator-owned
// engine folder, which holds the LocalAuthentication call; the desktop app
// reaches the same prompt by running the CLI. On Windows it is the approval
// service's consent window on the secure desktop.

// errNoOutOfBandConfirm: this machine has no such prompt, so the command
// keeps its earlier gate. That is every machine that is not a Mac, and a Mac
// with no administrator-owned engine folder at all: nothing an administrator
// installed is there to weaken (an install from before that folder existed,
// or a first install), and only an administrator could have removed one.
// Every other Mac has no such fallback: a helper that is missing from the
// folder, or that the developer's account could swap, refuses a change that
// lowers protection.
var errNoOutOfBandConfirm = errors.New("this machine has no system confirmation prompt")

// errNotConfirmed: the developer cancelled the prompt or failed it.
var errNotConfirmed = errors.New("the change was not confirmed")

// confirmOutOfBand asks the developer to confirm reason, a phrase the system
// prompt shows as "<helper> is trying to <reason>", and tells them on stderr
// that the prompt is up. A seam: every test replaces it, so no test ever
// shows a real prompt.
var confirmOutOfBand = systemConfirm

// outOfBandConfirmCapable reports whether this CLI has the pinned identity
// and an installed helper needed to attempt system authentication. Each
// prompt checks the helper again before it runs it.
func outOfBandConfirmCapable() bool {
	if lmsGOOS != "darwin" || !confirm.PinnedIdentityLinked() {
		return false
	}
	_, err := confirmationHelperPath()
	return err == nil
}

// confirmationHelperPath is the helper the install put in the
// administrator-owned engine folder (install_engine copies it beside the
// engine), once that folder, every folder above it and the helper itself
// are root's and writable by root alone. The helper is run in place from
// there: nobody but an administrator can replace it between the signature
// check and the run. A helper anywhere else (beside a copy of the CLI, in an
// app bundle the developer owns, in a temporary folder) is not used: the
// agent could swap it after the check.
func confirmationHelperPath() (string, error) {
	dir := filepath.Dir(devconfig.AdminEnginePathFor("darwin"))
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: %s does not exist", errNoOutOfBandConfirm, dir)
	}
	helper := filepath.Join(dir, confirm.Binary)
	if err := checkAdminConfirmationHelper(dir, helper); err != nil {
		return "", fmt.Errorf("%s, which shows the confirmation prompt, is not usable in the administrator-owned engine folder %s: %w; "+
			"run openbox init again to install it", confirm.Binary, dir, err)
	}
	return helper, nil
}

// verifyHelper proves a helper binary is the one this build links (its
// team, or its pinned code directory hash); a seam for tests.
var verifyHelper = confirm.VerifyPinned

// oobConfirmTimeout bounds how long the prompt may wait for the developer.
const oobConfirmTimeout = 5 * time.Minute

func systemConfirm(stderr io.Writer, reason string) error {
	return systemConfirmContext(context.Background(), stderr, reason)
}

func systemConfirmContext(parent context.Context, stderr io.Writer, reason string) error {
	if lmsGOOS != "darwin" {
		return errNoOutOfBandConfirm
	}

	helper, err := confirmationHelperPath()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, oobConfirmTimeout)
	defer cancel()
	if err := verifyHelper(ctx, helper); err != nil {
		if errors.Is(err, confirm.ErrHelperNotPinned) {
			return fmt.Errorf("this openbox build does not carry the identity of its confirmation helper " +
				"(a build from source without the desktop app's build step), so it cannot ask for your confirmation; " +
				"use the OpenBox app's own openbox, or a release build")
		}
		return fmt.Errorf("the confirmation helper %s is not the one this openbox was built with: %w", helper, err)
	}
	fmt.Fprintf(stderr, "Confirm in the macOS prompt (Touch ID or your password) to %s.\n", reason)
	var helperErr bytes.Buffer
	cmd := exec.CommandContext(ctx, helper, "--reason", reason)
	cmd.Stderr = &helperErr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return errNotConfirmed
	case ctx.Err() != nil:
		return fmt.Errorf("%w: no answer within %s", errNotConfirmed, oobConfirmTimeout)
	}
	msg := strings.TrimPrefix(strings.TrimSpace(helperErr.String()), confirm.Binary+": ")
	if msg == "" {
		msg = err.Error()
	}
	return fmt.Errorf("the confirmation prompt could not be shown: %s", msg)
}

// confirmChange is confirmLasting for a verb with no app: the refusal is
// printed to stderr. ok is false when the change must not happen.
func confirmChange(stderr io.Writer, command, reason string) (ok bool) {
	if e := confirmLasting(stderr, command, reason); e != nil {
		fmt.Fprintf(stderr, "error: %s\n", e.message)
		return false
	}
	return true
}

// maxPromptReason is the prompt's room for a reason, in runes; a longer one
// is cut.
const maxPromptReason = 280

// weakeningReason is the prompt's reason for a change that loosens what
// lines name: the first two, and how many more, within the prompt's room.
func weakeningReason(lead string, lines []string) string {
	const shown = 2
	r := lead
	if len(lines) > 0 {
		n := min(len(lines), shown)
		r += " (" + strings.Join(lines[:n], ", ")
		if more := len(lines) - n; more > 0 {
			r += fmt.Sprintf(", and %d more", more)
		}
		r += ")"
	}
	if len([]rune(r)) > maxPromptReason {
		r = string([]rune(r)[:maxPromptReason-1]) + "…"
	}
	return r
}

// serviceConsentFn is the Windows approval service's consent window; a seam
// so a test can answer it.
var serviceConsentFn = serviceConsent

// confirmLasting runs the out-of-band confirmation for command, a change
// that lowers protection or grants beyond one call, before it happens:
//
//   - macOS: the system's authentication prompt (confirmOutOfBand); a Mac
//     that cannot show it refuses the change.
//   - Windows: the approval service's consent window on the secure desktop;
//     a service that cannot be reached refuses the change. A lasting record
//     the command then seals is shown again in the window that signs it
//     (approvalsig.ConsentSigner), bound to its bytes.
//   - Elsewhere (Linux): there is no prompt an agent cannot answer, so the
//     change proceeds under the gate the command already has (the agent
//     session check and its terminal question). doctor says so.
//
// When the change must not happen, the result says why, as a machine-mode
// error with the stable code the app keys on ("not_confirmed" or
// "confirm_unavailable").
func confirmLasting(stderr io.Writer, command, reason string) *machineInputError {
	return confirmLastingWithRepair(stderr, command, reason, nil)
}

// Only the registered Windows uninstaller offers a repair. A missing pipe
// means no prompt was shown. After repair the service must still obtain a
// fresh Yes for this same action in the signed-in user's session.
func confirmLastingWithRepair(stderr io.Writer, command, reason string, repair func() error) *machineInputError {
	where := confirmPlace()
	effect := "nothing was changed"
	var err error
	for {
		// Resolve the target immediately before each prompt, including after UAC.
		_, homeNote, homeErr := guardedHome()
		if homeErr != nil {
			return &machineInputError{code: "confirm_unavailable", exit: exitError,
				message: fmt.Sprintf("`%s` is refused: %v; %s", command, homeErr, effect)}
		}
		summary := weakeningReason(reason+homeNote, nil)
		if lmsGOOS != "windows" {
			err = confirmOutOfBand(stderr, summary)
			break
		}
		err = serviceConsentFn(summary)
		if repair == nil || !errors.Is(err, errApprovalServiceNotRunning) {
			break
		}
		effect = "uninstall did not proceed"
		if err = repair(); err != nil {
			break
		}
		repair = nil
	}
	switch {
	case err == nil, lmsGOOS != "windows" && errors.Is(err, errNoOutOfBandConfirm):
		return nil
	case errors.Is(err, errNotConfirmed):
		return &machineInputError{code: "not_confirmed", exit: exitError,
			message: fmt.Sprintf("`%s` was not confirmed in %s (%v); %s", command, where, err, effect)}
	}
	return &machineInputError{code: "confirm_unavailable", exit: exitError,
		message: fmt.Sprintf("`%s` needs your confirmation in %s, which could not be shown: %v; %s", command, where, err, effect)}
}

// confirmPlace is where this machine asks for a lasting change's
// confirmation, as a refusal names it.
func confirmPlace() string {
	if lmsGOOS == "windows" {
		return "the OpenBox window on the secure desktop"
	}
	return "the macOS prompt"
}

// confirmDeveloperLasting is confirmLasting for a verb that runs through
// app; in machine mode the refusal is the run's error event.
func (a *app) confirmDeveloperLasting(command, reason string) (proceed bool, code int) {
	if e := confirmLasting(a.stderr, command, reason); e != nil {
		return false, a.errorf("%v", e)
	}
	return true, exitOK
}

// confirmLastingRecords is confirmLasting for a command whose only lasting
// effect is records it then seals through approvalsig (a check's step-back,
// a sealed lower safety value), and returns the function that ends the
// command's confirmation. The developer is asked once:
//
//   - Where the signer shows its own consent window (Windows,
//     approvalsig.ConsentSigner), nothing is shown now. The window that signs
//     the command's lasting records shows reason above the records' summary
//     and signs exactly them on Yes; a No signs nothing (and is counted in
//     consentDeclines for the command to report). A lasting change the
//     command asks about that is not a record (approvalsig.RequireConfirmation)
//     is shown in the plain consent window, with reason.
//   - Elsewhere it is confirmLasting now, then confirmedCommand.
//
// A command that also changes something no record covers (a file written
// as it is, an uninstall) must use confirmLasting: under this function such
// a change would be asked about nowhere on Windows.
func confirmLastingRecords(stderr io.Writer, command, reason string) (*machineInputError, func()) {
	_, homeNote, herr := guardedHome()
	if herr != nil {
		return &machineInputError{code: "confirm_unavailable", exit: exitError,
			message: fmt.Sprintf("`%s` is refused: %v; nothing was changed", command, herr)}, func() {}
	}
	reason = weakeningReason(reason+homeNote, nil)
	if lmsGOOS != "windows" || !approvalsig.SignerConfirms() {
		if e := confirmLasting(stderr, command, reason); e != nil {
			return e, func() {}
		}
		return nil, confirmedCommand()
	}
	verbConsentReason.Store(&reason)
	restore := approvalsig.SetRecordConfirmer(func(c approvalsig.Confirmation) error {
		if c.Records > 0 {
			return nil // the window that signs the records asks
		}
		if e := confirmLasting(stderr, command, weakeningReason(reason+": "+c.Summary, nil)); e != nil {
			if e.code == "not_confirmed" {
				return errNotConfirmed
			}
			return errors.New(e.message)
		}
		return nil
	})
	return nil, func() {
		restore()
		verbConsentReason.Store(nil)
	}
}

// declinedRecords is err, from a command that sealed its lasting records
// under confirmLastingRecords, as the refusal the app keys on
// ("not_confirmed") when the developer said no where the records are
// confirmed (on Windows, the window that signs them); any other err is
// returned as it is.
func declinedRecords(command string, err error) error {
	if errors.Is(err, errNotConfirmed) {
		return &machineInputError{code: "not_confirmed", exit: exitError,
			message: fmt.Sprintf("`%s` was not confirmed in %s (%v); nothing was changed", command, confirmPlace(), err)}
	}
	return err
}

// verbConsentReason is what the consent window that signs a command's
// lasting records shows above their summary (confirmLastingRecords), or nil.
var verbConsentReason atomic.Pointer[string]
