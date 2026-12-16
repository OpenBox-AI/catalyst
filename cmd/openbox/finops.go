package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

const finopsDocumentLimit = 2 << 20

// finopsRetention applies the machine-wide retention to the local FinOps
// ledger: raw detail for retention_days, daily aggregates for
// devconfig.AggregateRetentionDaysFor(retention_days).
func finopsRetention() finops.Option {
	days := devconfig.RetentionDays()
	return finops.WithRetention(days, devconfig.AggregateRetentionDaysFor(days))
}

func openFinopsStore(home string) (*finops.Store, error) {
	return finops.Open(home, finopsRetention())
}

// openInteractiveFinopsStore opens the store for a FinOps verb a person (or
// the desktop) waits on: a read the worker's lock holds up answers from the
// last-built data, and a change waits for the lock instead of failing.
func openInteractiveFinopsStore(home string) (*finops.Store, error) {
	return finops.Open(home, finopsRetention(), finops.Interactive())
}

// Labels and query identifiers travel only in bounded stdin documents.
func parseFinopsArgs(args []string) (string, error) {
	if len(args) == 0 {
		return "", finops.ErrInvalid
	}
	verb := args[0]
	required := ""
	switch verb {
	case "status":
	case "summary", "items", "receipt":
		required = "--query-stdin"
	case "mutate", "settings":
		required = "--request-stdin"
	default:
		return "", finops.ErrInvalid
	}
	seen := map[string]bool{}
	for _, arg := range args[1:] {
		noWorker := arg == "--no-worker" && required == "--query-stdin"
		if seen[arg] || (arg != "--json" && arg != required && !noWorker) {
			return "", finops.ErrInvalid
		}
		seen[arg] = true
	}
	if !seen["--json"] || (required != "" && !seen[required]) {
		return "", finops.ErrInvalid
	}
	return verb, nil
}

func readFinopsInput(r io.Reader, target any) error {
	if r == nil {
		return finops.ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(r, finops.MaxRecordBytes+1))
	if err != nil || len(raw) > finops.MaxRecordBytes || !utf8.Valid(raw) {
		return finops.ErrInvalid
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return finops.ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return finops.ErrInvalid
	}
	return nil
}

func (a *app) finopsFailure(err error) int {
	code := "store_unavailable"
	switch {
	case errors.Is(err, finops.ErrBusy):
		code = "store_busy"
	case errors.Is(err, finops.ErrNumericRange):
		code = "numeric_range"
	case errors.Is(err, finops.ErrSession):
		code = "session_unavailable"
	case errors.Is(err, finops.ErrInvalid):
		code = "invalid_input"
	case errors.Is(err, finops.ErrConflict):
		code = "revision_conflict"
	case errors.Is(err, finops.ErrEpoch):
		code = "stale_epoch"
	case errors.Is(err, finops.ErrMigration):
		code = "storage_upgrade_required"
	case errors.Is(err, finops.ErrSchema):
		code = "unsupported_schema"
	case errors.Is(err, finops.ErrDisabled):
		code = "collection_disabled"
	case errors.Is(err, finops.ErrCapacity):
		code = "capacity_exhausted"
	}
	message := "FinOps request could not be completed."
	if code == "storage_upgrade_required" {
		message = "Local FinOps records need a storage upgrade. Align the app and hook CLI versions, then upgrade with an authority backup."
	}
	if code == "store_busy" {
		message = "FinOps is busy updating its records. Try again in a moment."
	}
	if code == "session_unavailable" {
		message = "This session reference is unavailable. Reopen the session from Sessions; older unlinked usage remains in FinOps."
	}
	switch {
	case errors.Is(err, finops.ErrAlwaysOn):
		message = "Local FinOps collection and work suggestions are always on and cannot be switched off."
	case errors.Is(err, finops.ErrRetentionManaged):
		message = "Local data retention is machine-wide. Set it with `openbox config set` key retention_days."
	}
	if code == "numeric_range" {
		message = "This range exceeds exact numeric limits. Choose a smaller date range or filter."
	}
	_ = machine.NewWriter(a.stdout).Error(code, message, nil)
	if code == "invalid_input" {
		return exitUsage
	}
	return exitError
}

func (a *app) runFinops(args []string) int {
	if len(args) > 0 && args[0] == "rates" {
		return a.runFinopsRates(args[1:])
	}
	if len(args) > 0 && args[0] == "outcome" {
		return a.runFinopsOutcome(args[1:])
	}
	verb, err := parseFinopsArgs(args)
	if err != nil {
		return a.finopsFailure(err)
	}
	if (verb == "summary" || verb == "items" || verb == "receipt") && !slices.Contains(args, "--no-worker") {
		defer startFinopsWorker()
	}
	var query finops.Query
	var mutation finops.Mutation
	var settings finops.SettingsRequest
	switch verb {
	case "summary", "items", "receipt":
		err = readFinopsInput(a.stdin, &query)
	case "mutate":
		err = readFinopsInput(a.stdin, &mutation)
	case "settings":
		err = readFinopsInput(a.stdin, &settings)
	}
	if err != nil {
		return a.finopsFailure(err)
	}
	if settings.UpgradeStorage || settings.RestoreStorage {
		if settings.UpgradeStorage && settings.RestoreStorage || settings.Enabled != nil || settings.Suggestions != nil || settings.RetentionDays != nil || settings.Timezone != nil || settings.Clear || settings.Epoch != 0 || settings.ExpectedRevision != 0 {
			return a.finopsFailure(finops.ErrInvalid)
		}
	}
	sessionProject := ""
	ref := query.SessionRef
	if verb == "mutate" {
		ref = mutation.SessionRef
	}
	if ref != "" {
		if query.SessionID != "" {
			return a.finopsFailure(finops.ErrInvalid)
		}
		resolved, e := resolveSessionRef(ref, nil)
		if e != nil {
			return a.finopsFailure(finops.ErrSession)
		}
		sessionProject, e = finops.ProjectID(resolved.scope().Checkout)
		if e != nil {
			return a.finopsFailure(e)
		}
		if verb == "mutate" {
			project := sessionProject
			if mutation.Project != "" && mutation.Project != project {
				return a.finopsFailure(finops.ErrInvalid)
			}
			mutation.Project = project
			mutation.Provider = resolved.scope().Provider
		}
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
	var data any
	switch verb {
	case "status":
		data, err = store.Status()
	case "summary":
		data, err = store.Summary(query)
	case "items":
		var items finops.Items
		items, err = store.Items(query)
		items.Project = sessionProject
		data = items
	case "receipt":
		data, err = store.Receipt(query)
	case "mutate":
		data, err = store.Mutate(mutation)
	case "settings":
		if settings.RestoreStorage {
			err = store.RestoreStorageUpgrade()
			data = finops.Status{Version: finops.Version, Health: "storage_restored"}
		} else if settings.UpgradeStorage {
			err = store.UpgradeStorage()
			if err == nil {
				data, err = store.Status()
			}
		} else {
			data, err = store.Configure(settings)
		}
	}
	if err != nil {
		return a.finopsFailure(err)
	}
	return a.finopsDocument(verb, data)
}

func (a *app) finopsDocument(kind string, data any) int {
	raw, err := finopsDocumentLine(kind, data)
	if err != nil {
		return a.finopsFailure(err)
	}
	if _, err = a.stdout.Write(raw); err != nil {
		return exitError
	}
	return exitOK
}

// finopsDocumentLine is the line `openbox finops <kind>` prints for data.
func finopsDocumentLine(kind string, data any) ([]byte, error) {
	raw, err := machine.DocumentLine(map[string]any{"finops_version": finops.Version, "kind": kind, "data": data})
	if err != nil || len(raw) > finopsDocumentLimit {
		return nil, finops.ErrUnavailable
	}
	return raw, nil
}
