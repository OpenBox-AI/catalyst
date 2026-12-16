package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type evidenceInput struct {
	SessionRef string `json:"session_ref"`
	Snapshot   string `json:"snapshot,omitempty"`
	ActivityID string `json:"activity_id,omitempty"`
	ID         string `json:"id,omitempty"`
}

func (a *app) evidenceFailure(code string, err error) int {
	_ = machine.NewWriter(a.stdout).Error(code, err.Error(), nil)
	return exitError
}
func (a *app) runEvidence(args []string) int {
	bad := func() int {
		return a.evidenceFailure("invalid_request", errors.New("use evidence preserve|list|show|delete --json with one scoped JSON object on stdin"))
	}
	if len(args) != 2 || args[1] != "--json" || a.stdin == nil {
		return bad()
	}
	verb := args[0]
	if verb != "preserve" && verb != "list" && verb != "show" && verb != "delete" {
		return bad()
	}
	raw, err := io.ReadAll(io.LimitReader(a.stdin, 8193))
	if err != nil || len(raw) > 8192 || !utf8.Valid(raw) {
		return bad()
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var in evidenceInput
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || (!sessionRefPattern.MatchString(in.SessionRef) && !(verb == "list" && in.SessionRef == "")) {
		return bad()
	}
	if verb == "preserve" {
		if in.Snapshot == "" || in.ActivityID == "" || in.ID != "" || len(in.ActivityID) > 256 {
			return bad()
		}
	} else if in.Snapshot != "" || in.ActivityID != "" || (verb == "list" && in.ID != "") || (verb != "list" && in.ID == "") {
		return bad()
	}
	// Preservation is an explicit choice about retention, not an automatic agent action.
	if verb == "preserve" || verb == "delete" {
		if err := agentSessionRefusal(a.getenv); err != nil {
			return a.evidenceFailure("governed_session", err)
		}
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.evidenceFailure("storage_unavailable", err)
	}
	store := trace.Archive{Dir: filepath.Join(home, "preserved-evidence")}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := map[string]any{"mode": verb, "session_ref": in.SessionRef}
	switch verb {
	case "list":
		list, e := store.List(in.SessionRef)
		err = e
		result["items"], result["unavailable"], result["used_bytes"], result["budget_bytes"] = list.Items, list.Unavailable, list.UsedBytes, list.BudgetBytes
	case "show":
		bundle, e := store.Read(in.SessionRef, in.ID)
		err = e
		result["bundle"] = bundle
	case "delete":
		err = store.Delete(ctx, in.SessionRef, in.ID)
		result["deleted"], result["id"] = err == nil, in.ID
	case "preserve":
		db, e := readindex.Open(home)
		if e != nil {
			return a.evidenceFailure("index_unavailable", e)
		}
		defer db.Close()
		bundle, e := store.PreserveTrace(ctx, resolveTraceDir(a.getenv), in.SessionRef, func(ctx context.Context) (trace.ArchivePayload, error) {
			return preserveActivity(ctx, db, resolveTraceDir(a.getenv), in)
		})
		err = e
		result["bundle"] = bundle
		result["budget_bytes"] = trace.ArchiveBudgetBytes
	}
	if err != nil {
		code := "evidence_unavailable"
		if errors.Is(err, trace.ErrArchiveFull) {
			code = "archive_full"
		} else if errors.Is(err, errPreservationTooLarge) {
			code = "evidence_too_large"
		}
		return a.evidenceFailure(code, err)
	}
	if err := machine.Document(a.stdout, result); err != nil {
		return a.errorf("%v", err)
	}
	return exitOK
}
func preserveActivity(ctx context.Context, db *readindex.DB, dir string, in evidenceInput) (trace.ArchivePayload, error) {
	var empty trace.ArchivePayload
	detail, records, err := preservedActivityRecords(ctx, db, dir, in)
	if err != nil {
		return empty, err
	}
	missing := []string{}
	completeness := detail.Completeness
	if completeness != "complete" {
		completeness = "partial"
		missing = append(missing, "The activity has partial or unknown observations.")
	}
	for _, cut := range detail.RepresentationTruncated {
		if cut {
			completeness = "partial"
			missing = append(missing, "Some displayed content was truncated.")
			break
		}
	}

	gaps := map[string]bool{}
	inspect := func(fields map[string]trace.ContentField) {
		for name, field := range fields {
			if field.State != "captured" {
				gaps["Source "+name+" was "+field.State+"."] = true
			} else if field.Truncated != nil && *field.Truncated {
				gaps["Source "+name+" was truncated when recorded."] = true
			}
		}
	}
	inspect(detail.Content)
	for _, fact := range detail.Facts {
		inspect(fact.Content)
	}
	if len(detail.Content) == 0 {
		gaps["No source content was recorded for this activity."] = true
	}
	ordered := make([]string, 0, len(gaps))
	for gap := range gaps {
		ordered = append(ordered, gap)
	}
	sort.Strings(ordered)
	missing = append(missing, ordered...)
	if len(missing) > 128 {
		missing = append(missing[:127], "Additional missing parts exceeded the display limit.")
	}
	if len(missing) > 0 {
		completeness = "partial"
	}
	if len(records) == 0 {
		completeness = "unavailable"
	}
	redactor := decision.NewRedactor()
	projection, err := archiveJSON(redactor, detail, preservationPartBytes-4096)
	if err != nil {
		return empty, err
	}
	data, err := archiveJSON(redactor, map[string]any{"activity": projection, "records": records}, trace.ArchivePayloadBytes)
	if err != nil {
		return empty, err
	}
	return trace.ArchivePayload{SessionRef: in.SessionRef, SourceKind: "activity", SourceID: in.ActivityID, Completeness: completeness, Missing: missing, Data: data}, nil
}
