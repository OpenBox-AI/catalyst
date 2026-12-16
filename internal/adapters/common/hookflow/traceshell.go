package hookflow

import (
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// WithLocalShell keeps only the reviewed command on the local invocation.
// The mapper, model checks and delivery still see the original privacy decision.
func (a TraceActivity) WithLocalShell(in SafetyInput, result SafetyResult, capture bool) TraceActivity {
	if a.InvocationID == "" || a.Hook != "PreToolUse" || check.KindOf(a.Tool) != check.KindShell || a.Tool != in.Tool {
		return a
	}
	field := trace.ContentField{State: "not_recorded"}
	switch {
	case !capture:
		field.State = "capture_disabled"
	case a.ContentPrivate || a.SessionRef == "":
		field.WithheldReason = "private_session"
	case !result.shellChecked:
		field.WithheldReason = "safety_check_incomplete"
	default:
		field = localShellInput(in)
	}
	a.localShell = &field
	return a
}

func localShellInput(in SafetyInput) (field trace.ContentField) {
	// A failed local display conversion must neither expose the input nor
	// change the gate's verdict.
	defer func() {
		if recover() != nil {
			field = trace.ContentField{State: "not_recorded", WithheldReason: "redaction_failed"}
		}
	}()
	command, ok := shellcmd.FromToolInput(in.Input)
	if !ok || strings.TrimSpace(command) == "" {
		return trace.ContentField{State: "not_recorded", WithheldReason: "command_unavailable"}
	}
	if personalWarnPrefix.MatchString(command) || catalystResponsePrefix.MatchString(command) {
		return trace.ContentField{State: "not_recorded", WithheldReason: "private_response"}
	}
	if len(command) > MaxRedactBody {
		return trace.ContentField{State: "not_recorded", WithheldReason: "redaction_failed"}
	}
	safe := subjectRedact(command)
	field = trace.CaptureField(safe, true, true)
	if safe != command {
		*field.Redacted = true
	}
	return field
}

func (a TraceActivity) shellField(capture bool) trace.ContentField {
	if !capture {
		return trace.ContentField{State: "capture_disabled"}
	}
	if a.localShell == nil {
		return trace.ContentField{State: "not_recorded", WithheldReason: "safety_check_incomplete"}
	}
	return *a.localShell
}

// RecordUnmappedShell covers an Organization hook that returned before
// mapping (for example, a protection block). It creates no delivery event.
func (a TraceActivity) RecordUnmappedShell() {
	if a.localShell == nil {
		return
	}
	capture, err := devconfig.ResolveContentCaptureFor(a.Provider)
	field := a.shellField(err == nil && capture)
	r := a.Record(trace.Record{Stage: "activity.facts"})
	r.Activity.Content = map[string]trace.ContentAvailability{"input": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field}}
	trace.Emit(r)
}
