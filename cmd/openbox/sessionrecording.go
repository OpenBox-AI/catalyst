package main

import (
	"bytes"
	"context"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The underlying states stay available for explicit inspection. Only the
// Sessions listing drops an entry whose own historical hooks prove its origin.
func visibleSessions(db *readindex.DB, sessions []sessionRef) []sessionRef {
	candidates := make(map[string][]trace.Record)
	for _, r := range sessions {
		if providers.PossibleCodexSuggestion(r.state) {
			candidates[r.state.SessionID] = nil
		}
	}
	if len(candidates) == 0 {
		return sessions
	}
	for id := range candidates {
		// A long chat has far more other steps than hook inputs.
		lines, err := db.TraceLinesWhere(id, func(header []byte) bool {
			return bytes.Contains(header, []byte(`"`+trace.StageHookIn+`"`))
		})
		rows, skipped := matchingRecords(lines, func(r trace.Record) bool {
			return r.SessionID == id && r.Provider == "codex" && r.Stage == trace.StageHookIn
		})
		if err == nil && skipped == 0 {
			candidates[id] = rows
		}
	}
	return slices.DeleteFunc(sessions, func(r sessionRef) bool {
		hooks := candidates[r.state.SessionID]
		return len(hooks) > 0 && providers.PossibleCodexSuggestion(r.state) && providers.RecordedCodexSuggestion(r.state, hooks)
	})
}

func sessionRecordingExcluded(tool sessionkey.Provider, id string) bool {
	if tool != sessionkey.Codex || id == "" {
		return false
	}
	st, err := sessionstate.StoreFor(string(tool))
	if err != nil {
		return false
	}
	excluded, _ := st.RecordingExcluded(id)
	return excluded
}

// The relay's gate and safety inspector still see every call. Only its
// recording callback consults the choice made by the session's hooks.
type sessionRecordingEmitter struct{ next gateway.Emitter }

func (e sessionRecordingEmitter) Emit(ctx context.Context, c gateway.Captured) {
	tool, id, _ := attributeRelayed(hostOf(c.HTTPURL), c.RequestHeaders)
	if !sessionRecordingExcluded(tool, id) {
		e.next.Emit(ctx, c)
	}
}
