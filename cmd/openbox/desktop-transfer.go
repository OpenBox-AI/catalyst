package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

type transferInput struct {
	Appearance    string `json:"appearance"`
	Passphrase    string `json:"passphrase"`
	KeepRetention bool   `json:"keepRetention"`
}

type transferPreview struct {
	transferMetadata
	Populated                           bool     `json:"populated"`
	DestinationRetentionDays            int      `json:"destinationRetentionDays"`
	Entries                             int      `json:"entries"`
	Repositories                        []string `json:"repositories"`
	SourceMode                          string   `json:"sourceMode,omitempty"`
	SourceOrganization                  string   `json:"sourceOrganization,omitempty"`
	SessionsOutsideSourceRetention      int      `json:"sessionsOutsideSourceRetention"`
	SessionsOutsideDestinationRetention int      `json:"sessionsOutsideDestinationRetention"`
	// Rules is what the restore does to the personal rules: ids and titles.
	Rules transferRules `json:"rules"`
}

type validatedTransfer struct {
	Preview      transferPreview
	Destination  string
	Expires      time.Time
	DesktopState string
	DataDigest   string
}

type transferArgs map[string]string

func parseTransferArgs(args []string) (string, transferArgs, bool) {
	if len(args)%2 == 0 {
		return "", nil, false
	}
	verb := args[0]
	allowed := map[string][]string{
		"export":  {"--output", "--destination", "--desktop-state"},
		"preview": {"--archive", "--stage", "--desktop-state"},
		"apply":   {"--stage", "--desktop-state"},
		"recover": {"--desktop-state"},
	}
	opts, ok := allowed[verb]
	if !ok {
		return "", nil, false
	}
	vals := transferArgs{}
	for i := 1; i < len(args); i += 2 {
		key, val := args[i], args[i+1]
		if !slices.Contains(opts, key) || vals[key] != "" ||
			!validDesktopTransferPath(val) {
			return "", nil, false
		}
		vals[key] = val
	}
	switch verb {
	case "export":
		ok = vals["--output"] != "" && vals["--destination"] != ""
	case "preview":
		ok = vals["--archive"] != "" && vals["--stage"] != ""
	case "apply":
		ok = vals["--stage"] != ""
	}
	return verb, vals, ok
}

func (a *app) runDesktopTransfer(args []string) int {
	reply := func(result any, code int) int {
		if json.NewEncoder(a.stdout).Encode(result) != nil {
			return exitError
		}
		return code
	}
	fail := func(name string) int { return reply(map[string]string{"error": name}, exitError) }
	reportRecovery := func(home string) int {
		result, err := transferRecoveryReport(home)
		if err != nil {
			return fail("transfer_failed")
		}
		return reply(result, exitOK)
	}
	// Inside a governed agent session (the app inherits the markers when an
	// agent's shell opens it) the refusal is named, so the app can say why.
	if err := agentSessionRefusal(a.getenv); err != nil {
		return reply(map[string]string{
			"error":   "governed_session",
			"message": "`openbox desktop-transfer`: " + err.Error(),
		}, exitError)
	}
	verb, opts, ok := parseTransferArgs(args)
	if !ok {
		return fail("invalid_request")
	}
	home, err := devconfig.Home()
	if err != nil {
		return fail("transfer_failed")
	}
	if err := a.validateTransferDesktopPath(opts["--desktop-state"]); err != nil {
		return fail("invalid_request")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var in transferInput
	if verb != "recover" {
		if a.stdin == nil {
			return fail("invalid_request")
		}
		const inputLimit = 2 << 20
		data, err := io.ReadAll(io.LimitReader(a.stdin, inputLimit+1))
		if err != nil || len(data) > inputLimit || decodeTransferJSON(data, &in) != nil {
			clear(data)
			return fail("invalid_request")
		}
		clear(data)
		if !slices.Contains([]string{"", "light", "dark", "system"}, in.Appearance) {
			return fail("invalid_request")
		}
	}
	if verb == "preview" {
		preview, err := previewDesktopTransfer(ctx, home, opts, in.Passphrase)
		if err != nil {
			if errors.Is(err, errTransferBusy) {
				return fail("busy")
			}
			return fail("invalid_backup")
		}
		return reply(preview, exitOK)
	}

	switch verb {
	case "recover":
		if code := a.recoverTransferOperation(ctx, home, opts["--desktop-state"]); code != "" {
			return fail(code)
		}
		return reportRecovery(home)
	case "export":
		if in.Passphrase == "" {
			return fail("invalid_request")
		}
		req := backupSaveRequest{output: opts["--output"], destination: opts["--destination"]}
		if code := a.checkBackupSavePaths(home, opts["--desktop-state"], req); code != "" {
			return fail(code)
		}
		var release = func() {}
		if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
			release, err = tryDesktopTransferReadLock(home)
			if err != nil {
				return fail("busy")
			}
			if blocked, err := transferBlocked(home); err != nil || blocked {
				release()
				return fail("pending_recovery")
			}
			release = sync.OnceFunc(release)
			defer release()
		}
		if err := writeDesktopTransfer(ctx, home, req.output, in.Passphrase, in.Appearance, opts["--desktop-state"], release); err != nil {
			return fail("transfer_failed")
		}
		return reply(struct{}{}, exitOK)
	case "apply":
		// Asked before anything is locked, stopped or swapped: a declined
		// or unavailable confirmation leaves every file as it was.
		confirmed, code, message := a.confirmTransferRules(home, opts)
		if message != "" {
			return reply(map[string]string{"error": code, "message": message}, exitError)
		}
		if code != "" {
			return fail(code)
		}
		meta, code := a.runTransferApply(ctx, home, opts, in, confirmed)
		if code != "" {
			return fail(code)
		}
		choices, err := restoredSetupChoices(home)
		return reply(struct {
			Appearance              string                `json:"appearance,omitempty"`
			SetupChoices            []configChangeRequest `json:"setupChoices,omitempty"`
			SetupChoicesUnavailable bool                  `json:"setupChoicesUnavailable,omitempty"`
		}{meta.Appearance, choices, err != nil}, exitOK)
	}
	return fail("invalid_request")
}

func decodeTransferJSON(data []byte, value any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("transfer request contains extra data")
	}
	return nil
}

func (a *app) validateTransferDesktopPath(path string) error {
	if path == "" {
		return nil
	}
	for _, dir := range desktopDataDirs(a.homeDir(), runtime.GOOS, a.getenv) {
		if path == filepath.Clean(dir) {
			return nil
		}
	}
	return errors.New("desktop state path is outside the application")
}

func transferBlocked(home string) (bool, error) {
	if result, err := transferExists(filepath.Join(home, transferTransactionDir)); err != nil || result {
		return result, err
	}
	state, err := setupPending()
	if err != nil {
		return false, err
	}
	blocked, _ := state["recovery_required"].(bool)
	return blocked, nil
}

func transferHasHistory(home string) (bool, error) {
	raw, err := devconfig.ReadRegularNoFollow(filepath.Join(home, "desktop-transfer.json"), 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var metadata transferMetadata
	if err := decodeTransferJSON(raw, &metadata); err != nil || !validTransferMetadata(metadata) {
		return false, errors.New("invalid local restore metadata")
	}
	return true, nil
}
