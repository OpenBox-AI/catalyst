package lms

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const DefaultDeadline = 15 * time.Second

// ExtractionDeadline allows background goal and constraint extraction more time.
const ExtractionDeadline = 60 * time.Second

// ExtractionWait is how long a goal reading may wait for its turn. Its
// ExtractionDeadline starts only when it does, so ExtractionLimit bounds both.
const (
	ExtractionWait  = 30 * time.Second
	ExtractionLimit = ExtractionWait + ExtractionDeadline
)

type Client struct {
	Logger    *log.Logger
	Selection Selection
	// Respond provides the normalized operation boundary for deterministic caller replays.
	Respond func(context.Context, Request) (Result, error)
	mu      sync.Mutex
	last    Invocation
}

// Invocation describes provider-reported metadata for a completed call.
type Invocation struct {
	Served string          `json:"served_model,omitempty"`
	Usage  json.RawMessage `json:"usage,omitempty"`
	Cost   *float64        `json:"cost_usd,omitempty"`
}

func (c *Client) LastInvocation() Invocation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

func homeFile(name string) (string, error) {
	h, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, name), nil
}
func (c *Client) Do(ctx context.Context, sess Session, op string, payload any) (result Result, requestErr error) {
	if _, ok := ctx.Deadline(); !ok || finopsOp(op) {
		budget := DefaultDeadline
		if op == OpExtract {
			budget = ExtractionDeadline
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	if ctx.Value(privateKey{}) == true && op != OpStatus {
		// Only the typed, value-free action summary may cross this boundary.
		// Prepare validates the tool category and rule identifiers before
		// any transport or inference, including the in-process response seam.
		ev, ok := payload.(ATRSecurityEvidence)
		if op != OpATRSecurity || !ok || ev.Checkpoint != "tool_call" || !ev.Structural || ev.Content != "" || ev.Windowed {
			return nil, &Error{Code: CodeModelNotReady, Message: "evidence is private"}
		}
	}
	deadline, _ := ctx.Deadline()
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, badRequest("invalid payload")
	}
	if len(raw) > MaxLineBytes {
		return nil, &Error{Code: CodeTooLarge}
	}
	req := Request{V: ProtocolVersion, ID: uuid.NewString(), Session: sess, Op: op, BudgetMS: max(1, min(120000, int(time.Until(deadline).Milliseconds()))), Payload: raw}
	if err = req.Validate(); err != nil {
		return nil, err
	}
	var prepared *Operation
	if finopsOp(op) || op == OpATRSecurity {
		prepared, err = Prepare(op, payload)
		if err != nil {
			return nil, err
		}
		// The replay seam receives the same bounded, redacted input as the CLI.
		req.Payload = json.RawMessage(prepared.Input)
	}
	if c.Respond != nil {
		r, err := c.Respond(ctx, req)
		if err == nil && prepared != nil {
			return prepared.Normalize(r)
		}
		return r, err
	}
	sel := c.Selection
	if usesDecisionJudge(op, payload) {
		choice := ResolveActionJudge(sess.Provider)
		if choice.Checker.Reason != "" {
			return nil, &Error{Code: CodeModelNotReady, Message: choice.Checker.Reason}
		}
		start := time.Now()
		defer func() {
			outcome := "ok"
			if requestErr != nil {
				outcome = invocationCode(requestErr)
			}
			lmstrace.Emit(trace.Record{SessionID: sess.SessionID, Provider: sess.Provider,
				RequestID: req.ID, Stage: "lms.client", Outcome: outcome, Summary: op,
				DurMS:  float64(time.Since(start).Microseconds()) / 1000,
				Detail: map[string]any{"provider": choice.Checker.Provider, "model": choice.Checker.Model}})
		}()
		return decideWithJev(ctx, choice, op, payload, prepared)
	}
	if sel == (Selection{}) {
		sel = sess.Selection
	}
	if sel == (Selection{}) {
		sel = ResolveChecker(ctx, sess.Provider)
	}
	if op == OpStatus {
		s := StatusResult{State: CodeModelNotReady, Reason: sel.Reason, ProtocolVersion: ProtocolVersion}
		if sel.Provider != "" {
			st := providerStatus(ctx, sel)
			s.State, s.Reason = st.State, st.Reason
			s.Model = &ModelIdentity{DisplayName: sel.Model, Variant: sel.Model, Provider: sel.Provider, Effort: sel.Effort, Served: st.Served}
		}
		data, err := json.Marshal(s)
		return Result(data), err
	}
	if sel.Reason != "" || sel.Provider == "" {
		return nil, &Error{Code: CodeModelNotReady, Message: sel.Reason}
	}
	b := prepared
	if b == nil {
		b, err = Prepare(op, payload)
	}
	if err != nil {
		return nil, err
	}
	record := trace.Record{SessionID: sess.SessionID, Provider: sess.Provider, RequestID: req.ID, Stage: "lms.client", Outcome: "start", Summary: b.Name, Detail: map[string]any{"provider": sel.Provider, "model": sel.Model, "effort": sel.Effort, "operation": b.Name, "revision": sess.PromptRevision, "budget_ms": req.BudgetMS}}
	start := time.Now()
	lmstrace.Emit(record)
	defer func() {
		record.Outcome = "ok"
		record.DurMS = float64(time.Since(start).Microseconds()) / 1000
		if requestErr != nil {
			record.Outcome = "error"
			record.Err = requestErr.Error()
			if finopsOp(op) || b.Name == FamilyAdjudication || op == OpATRSecurity {
				record.Err = invocationCode(requestErr)
			}
		}
		lmstrace.Emit(record)
	}()
	observation, _ := ctx.Value(invocationObserverKey{}).(invocationObservation)
	attempt := observation.identity.AttemptOffset
	if finopsOp(op) && (attempt < 0 || attempt >= FinopsMaxAttempts) {
		return nil, &Error{Code: CodeBusy, Message: "FinOps attempt limit reached"}
	}
	return schedule(ctx, sess, b, func(ctx context.Context, started func(int) error) (Result, error) {
		if finopsOp(op) && attempt >= FinopsMaxAttempts {
			return nil, &Error{Code: CodeBusy, Message: "FinOps attempt limit reached"}
		}
		attempt++
		reply, err := observeExecution(ctx, req.ID, sel, attempt, func(ctx context.Context) (modelReply, error) { return executeCLI(ctx, sel, b, started) })
		if reply.Executable != "" && !finopsOp(op) {
			record.Detail["executable"] = reply.Executable
		}
		if ctx.Err() == nil {
			RecordProviderAvailability(sel, err)
		}
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.last = Invocation{Served: reply.Served, Usage: reply.Usage, Cost: reply.Cost}
		c.mu.Unlock()
		if reply.Served != "" && !finopsOp(op) {
			recordServed(sel, reply.Served)
		}
		if !finopsOp(op) {
			record.Detail["served_model"] = reply.Served
			if reply.Usage != nil {
				record.Detail["usage"] = reply.Usage
			}
		}
		r, err := b.Normalize(reply.Answer)
		if err == nil && !finopsOp(op) && b.Name != FamilyAdjudication {
			record.Detail["result"] = json.RawMessage(r)
		}
		return r, err
	})
}
func (c *Client) Status(ctx context.Context) (StatusResult, error) {
	var s StatusResult
	r, err := c.Do(ctx, Session{}, OpStatus, StatusPayload{})
	if err != nil {
		return s, err
	}
	err = r.Decode(&s)
	return s, err
}

// Extract asks for one session's goal and constraints.
func (c *Client) Extract(ctx context.Context, sess Session, p ExtractPayload) (ExtractResult, error) {
	var out ExtractResult
	r, err := c.Do(ctx, sess, OpExtract, p)
	if err != nil {
		return out, err
	}
	err = r.Decode(&out)
	return out, err
}

func writeFile0600(path string, data []byte) error {
	if err := setuptransaction.BeforeWrite(path, data, 0600); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".inference-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after the rename
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
