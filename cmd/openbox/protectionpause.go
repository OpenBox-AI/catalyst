package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/protectionpause"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

// A pause is a lasting grant, so its record lives in its record package
// (protectionpause), where it is sealed and checked; this file is the
// command's side: asking for the one confirmation, and undoing a pause that
// stopped before it changed anything.

// protectionPauseReason is what the developer confirms: the macOS prompt
// shows it as "<helper> is trying to <reason>", and the Windows consent
// window shows it as its heading.
const protectionPauseReason = "pause OpenBox monitoring and protection on this computer"

// pauseSealed reports whether s carries the confirmed seal of the live pause
// of home (protectionpause.Sealed).
func (s *protectionRecord) pauseSealed(home string) bool {
	return s != nil && protectionpause.Sealed(home, s.Transaction, s.PauseSeal)
}

// During a macOS upgrade only the installed engine may still have Keychain
// access to the pause generation. Its read-only status supplies the seal
// check for Desktop; hooks and lifecycle mutations still verify locally.
func (s *protectionRecord) managedEngineConfirmsPause() bool {
	if runtime.GOOS != "darwin" || s.PauseSeal == "" || s.AdminPlan != "" {
		return false
	}
	engine := devconfig.AdminEnginePath()
	running, err := os.Executable()
	if err != nil || running == engine || checkAdminEngine() != nil {
		return false
	}
	inUse, err := managedEngineInUse()
	if err != nil || !inUse || verifyEngineCopy(engine) != nil {
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, engine, protectionCommand, "status", "--json").Output()
	if err != nil {
		return false
	}
	var result struct {
		Schema         int    `json:"schema_version"`
		Event          string `json:"event"`
		OK             bool   `json:"ok"`
		Phase          string `json:"phase"`
		PendingAdmin   *bool  `json:"pending_admin"`
		ResumeOnLaunch *bool  `json:"resume_on_launch"`
	}
	return json.Unmarshal(out, &result) == nil && result.Schema == 1 && result.Event == "result" &&
		result.OK && result.Phase == "paused" && result.PendingAdmin != nil && !*result.PendingAdmin &&
		result.ResumeOnLaunch != nil && *result.ResumeOnLaunch == s.ResumeOnLaunch
}

// sealPause asks the developer to confirm the pause, once, and records its
// seal in s. Where the signer shows its own consent window (Windows), that
// window is the one confirmation: it shows the pause's reason and summary
// above the record and signs it on Yes. Elsewhere it is the macOS prompt,
// after which the record is sealed without asking again.
func (a *app) sealPause(home string, s *protectionRecord) error {
	e, release := confirmLastingRecords(a.stderr, protectionCommand, protectionPauseReason)
	if e != nil {
		release()
		return e
	}
	sig, err := protectionpause.Seal(home, s.Transaction)
	release()
	if err != nil {
		return pauseSealRefusal(err)
	}
	s.PauseSeal = sig
	if err := s.save(home); err != nil {
		return errors.New("Could not save the confirmed pause.")
	}
	return nil
}

// abandonProtection undoes a pause that was begun but stopped before it
// changed anything (declined, or refused by a check after the seal): a seal
// it made is retired, its transaction, which holds no change yet, ends rolled
// back, and the record is removed, leaving OpenBox as it was. When the seal
// cannot be retired, the record and its journal are kept and the error is
// returned: Resume retires it (abandonRefusal says so).
func abandonProtection(home string, s *protectionRecord) error {
	if err := protectionpause.Retire(home); err != nil {
		return err
	}
	if dir, err := setuptransaction.Path(protectionRoot(home), s.Transaction); err == nil {
		_ = setuptransaction.Finish(dir, "rolled_back")
	}
	_ = os.Remove(protectionStatePath(home))
	return nil
}

// abandonRefusal follows the reason a pause stopped when its seal could not
// be retired.
const abandonRefusal = "OpenBox could not end the confirmed pause record; choose Resume OpenBox to end it."

// pauseSealRefusal is a failure to seal the pause as the machine error the
// app keys on: "not_confirmed" when the developer said no, otherwise
// "confirm_unavailable".
func pauseSealRefusal(err error) error {
	var e *machineInputError
	if errors.As(declinedRecords(protectionCommand, err), &e) {
		return e
	}
	return &machineInputError{code: "confirm_unavailable", exit: exitError,
		message: fmt.Sprintf("`%s` could not record your confirmation in %s (%v); nothing was changed",
			protectionCommand, confirmPlace(), err)}
}
