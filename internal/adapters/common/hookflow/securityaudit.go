package hookflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/pii"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

type offlineAuditKey struct{}

// Only a live provider checkpoint supplies a capture policy. Examples and
// replays have no worker handoff, even when a local scorer is available.
func (s *securityDecision) auditOnFinish(ctx context.Context, provider, content string) {
	if s.dir == "" || provider == "" || content == "" || s.input.Lane == "cli" || ctx.Value(offlineAuditKey{}) == true {
		return
	}
	// The reply can outlive the check's own deadline. The handoff has its own.
	ctx = context.WithoutCancel(ctx)
	s.audit = func(r decision.Record) {
		if capture, err := devconfig.ResolveContentCaptureFor(provider); err != nil || !capture {
			return
		}
		// The per-tool lookup intentionally ignores an explicit config
		// path. A bound hook must also honor that invocation's opt-out.
		if os.Getenv(devconfig.EnvConfigPath) != "" && devconfig.BoundProvider() == provider && !devconfig.ResolveContentCapture() {
			return
		}
		auditSecurityDecision(ctx, filepath.Dir(s.dir), r.Input, r.Verdict, r.ID, content, false)
	}
}

// This runs after the reply is written, see securityDecision.afterReply. There
// is no return path from the worker to the verdict, feedback, or delivery code.
// The audited checks issue no occurrence, so the audit carries none and marking
// a reviewed rule wrong records a label without changing a check's mode.
func auditSecurityDecision(ctx context.Context, home string, in decision.Input, v decision.Verdict, recordID, content string, private bool) {
	if private || content == "" {
		return
	}
	target, ok := decision.AuditFor(in, v, recordID, "")
	if !ok {
		return
	}
	// Only rescan eligible text that could cross the IPC boundary. The
	// worker client counts oversized requests without transmitting them.
	if len(content) <= lms.SecurityAuditContentLimit && (len(secrets.Detect(content)) != 0 ||
		len((&pii.Check{}).Evaluate(ctx, check.Input{Prompt: content})) != 0) {
		return
	}
	reference, err := json.Marshal(target)
	if err != nil {
		return
	}
	findings, err := json.Marshal(in.Findings)
	if err != nil {
		return
	}
	if miss := lms.SubmitSecurityAudit(ctx, home, reference, content, findings); miss != "" {
		RecordSecurityAudit(home, reference, miss, "")
	}
}

// RecordSecurityAudit is the local worker's sink. Never copy untrusted IPC
// bytes to disk. Only validated fields on the audit record may survive.
func RecordSecurityAudit(home string, reference json.RawMessage, miss, assessment string) {
	a, ok := decision.ParseAuditTarget(reference)
	if home == "" || !ok {
		return
	}
	a.Miss, a.Jev = miss, assessment
	_ = decision.WriteAudit(store.Dir(home), a)
}
