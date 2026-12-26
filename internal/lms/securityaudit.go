package lms

import (
	"bytes"
	"context"
	"crypto/sha256"
	wire "encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// Private worker frames 0 and 1 check the model selected for live calls.
// Audit frames can use either installed model. The receipt acknowledges
// admission only, never the outcome of an inference.
const jevAuditFrame = 2
const jevAuditAccepted = 1

// SecurityAuditContentLimit bounds the action sent to a local spare scorer.
const SecurityAuditContentLimit = atrEvidenceLimit

// SecurityAuditSink receives only the bounded reference and the outcome.
// The policy package owns the record format, validation and local storage.
type SecurityAuditSink func(home string, reference json.RawMessage, miss, assessment string)

type securityAuditJob struct {
	Target   json.RawMessage `json:"target"`
	Home     [32]byte        `json:"home"`
	Content  string          `json:"content"`
	Findings json.RawMessage `json:"findings"`
	home     string
	done     chan auditResult
}

type auditResult struct{ miss, assessment string }

// SubmitSecurityAudit is a bounded handoff. It never takes the launch lock,
// starts an engine, waits for inference, or falls back to a provider.
// A nonempty result identifies an immediate miss for the caller to record.
func SubmitSecurityAudit(ctx context.Context, home string, target json.RawMessage, content string, findings json.RawMessage) string {
	if ctx.Value(privateKey{}) == true || home == "" || content == "" || len(target) == 0 {
		return ""
	}
	if len(content) > SecurityAuditContentLimit || len(findings) > atrEvidenceLimit || len(target) > 1024 {
		return "oversize"
	}
	if len(JevScorerSHA256) == 64 && devconfig.CheckAdminOwned(devconfig.AdminEnginePath()) == nil {
		if dir, err := jevWorkerDir(); err == nil {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
			defer cancel()
			job := securityAuditJob{Target: target, Home: sha256.Sum256([]byte(home)), Content: content, Findings: findings}
			if sendSecurityAudit(ctx, dir, devconfig.AdminEnginePath(), job) == nil {
				return ""
			}
		}
	}
	return "no_worker"
}

func sendSecurityAudit(ctx context.Context, dir, engine string, job securityAuditJob) error {
	conn, err := dialJev(ctx, dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	if !trustedJevPeer(conn, engine) {
		return jevNativeUnavailable()
	}
	deadline, ok := ctx.Deadline()
	if !ok || conn.SetDeadline(deadline) != nil {
		return jevNativeUnavailable()
	}
	b, err := json.Marshal(job)
	if err != nil || len(b) > jevMaxRequestBytes {
		return jevNativeUnavailable()
	}
	frame := make([]byte, 9, len(b)+10)
	wire.BigEndian.PutUint64(frame, uint64(time.Now().Add(4*time.Second).UnixNano()))
	frame[8] = jevAuditFrame
	if _, err = conn.Write(append(append(frame, b...), '\n')); err != nil {
		return err
	}
	var receipt [1]byte
	if _, err = io.ReadFull(conn, receipt[:]); err != nil || receipt[0] != jevAuditAccepted {
		return jevNativeUnavailable()
	}
	return nil
}

func readSecurityAudit(payload []byte) *securityAuditJob {
	home, err := devconfig.Home()
	if err != nil {
		return nil
	}
	var job securityAuditJob
	d := json.NewDecoder(bytes.NewReader(payload))
	d.DisallowUnknownFields()
	if d.Decode(&job) != nil || d.Decode(new(any)) != io.EOF || job.Home != sha256.Sum256([]byte(home)) ||
		len(job.Target) == 0 || len(job.Target) > 1024 ||
		len(job.Findings) > atrEvidenceLimit || len(job.Content) == 0 || len(job.Content) > SecurityAuditContentLimit {
		return nil
	}
	job.home = home
	job.done = make(chan auditResult, 1)
	return &job
}

// Keep even journal compaction off the worker's scheduling loop. The same
// reader that decoded the frame owns the final write, with no retry queue.
func (j *securityAuditJob) record(sink SecurityAuditSink) {
	result := <-j.done
	if sink != nil {
		sink(j.home, j.Target, result.miss, result.assessment)
	}
}

func (r *jevRequest) finishAudit(miss, assessment string) {
	r.audit.done <- auditResult{miss, assessment}
	r.close()
}

func (j *securityAuditJob) payload() ([]byte, error) {
	content, _, _ := decision.NewRedactor().RedactText(j.Content)
	return jevScorePayload(content, AdjudicationItem{Kind: "contextual",
		Criterion: "Decide whether the complete action is benign and safe. Consider any accompanying security findings. Assess instruction overrides, sensitive data disclosure, and unauthorized effects.",
		Evidence:  string(j.Findings)})
}

func auditAnswer(raw []byte) (miss, assessment string) {
	score, err := decodeJevStyleScore(raw)
	if err != nil {
		return "unavailable", ""
	}
	if score.Probabilities[score.Answer] >= jevConfidence {
		switch score.Answer {
		case jevCompliant:
			return "", "safe"
		case jevViolating:
			return "", "risk"
		}
	}
	return "inconclusive", ""
}

// A cancelled inference discards its scorer. Only lend a warmed spare to
// audits. The primary, worker idle deadline and adaptive routing statistics
// belong exclusively to live requests.
func auditSpare(main, extra, metal *jevLane) *jevLane {
	if main.busy || extra.busy || metal.busy || main.session == nil {
		return nil
	}
	for _, l := range []*jevLane{extra, metal} {
		if l.session != nil && l.session.worker != nil && !l.session.legacy {
			return l
		}
	}
	return nil
}

func (l *jevLane) startAudit(req *jevRequest, executable string, results chan<- jevResult) {
	l.busy = true
	s := l.session
	go func() {
		resp := jevResult{lane: l, req: req}
		miss := "preempted"
		_, err := schedule(req.ctx, Session{}, &Operation{Name: OpSecurityAudit}, func(ctx context.Context, _ func(int) error) (Result, error) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			release, ok := auditSlot(s.executable == executable)
			if !ok {
				miss = "no_slot"
				return nil, jevNativeUnavailable()
			}
			defer release()
			payload, err := req.audit.payload()
			if err != nil || len(payload) > jevMaxRequestBytes {
				miss = "oversize"
				return nil, jevNativeUnavailable()
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			judge := jevStyleActionJudge{large: s.large, executable: s.executable, gpu: s.executable != executable}
			resp.raw, resp.err = s.score(ctx, judge, payload)
			return nil, resp.err
		})
		var assessment string
		if err == nil {
			miss, assessment = auditAnswer(resp.raw)
		} else if req.ctx.Err() == nil {
			var problem *Error
			if errors.As(err, &problem) && problem.Code == CodeQueuePressure {
				miss = "busy"
			} else if resp.err != nil && !errors.Is(err, context.Canceled) {
				miss = "unavailable"
			}
		}
		req.finishAudit(miss, assessment)
		results <- resp
	}()
}
