package lms

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// InvocationIdentity fences persisted attempts to the caller's immutable job.
// AttemptOffset is the number of starts already persisted for this revision.
type InvocationIdentity struct {
	Epoch         string `json:"epoch"`
	JobID         string `json:"job_id"`
	Revision      int    `json:"revision"`
	AttemptOffset int    `json:"attempt_offset"`
}

// InvocationEvent never contains prompts or model answers. UsageKnown false
// means unavailable usage, not zero. A start without a finish after a crash
// remains unknown; consumers must not discard it.
type InvocationEvent struct {
	Phase          string             `json:"phase"`
	Identity       InvocationIdentity `json:"identity"`
	RequestID      string             `json:"request_id"`
	AttemptID      string             `json:"attempt_id"`
	Attempt        int                `json:"attempt"`
	Provider       string             `json:"provider"`
	RequestedModel string             `json:"requested_model"`
	Invocation     Invocation         `json:"invocation"`
	UsageKnown     bool               `json:"usage_known"`
	ErrorCode      string             `json:"error_code,omitempty"`
	At             time.Time          `json:"at"`
}

// InvocationObserver persists starts synchronously before executing a provider.
// An error prevents dispatch. Finish errors fail the request, leaving the
// persisted start available for recovery as unknown. Observers for separate
// requests can run concurrently and must protect any state they share.
type InvocationObserver func(InvocationEvent) error

type invocationObserverKey struct{}
type beforeExecuteKey struct{}
type invocationObservation struct {
	identity InvocationIdentity
	observe  InvocationObserver
}

func WithInvocationObserver(ctx context.Context, identity InvocationIdentity, observe InvocationObserver) context.Context {
	return context.WithValue(ctx, invocationObserverKey{}, invocationObservation{identity, observe})
}

func invocationCode(err error) string {
	if err == nil {
		return ""
	}
	var failure *Error
	if errors.As(err, &failure) {
		return failure.Code
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return CodeTimeout
	}
	return CodeModelNotReady
}

func observeExecution(ctx context.Context, requestID string, sel Selection, attempt int, run func(context.Context) (modelReply, error)) (modelReply, error) {
	observation, _ := ctx.Value(invocationObserverKey{}).(invocationObservation)
	if observation.observe == nil {
		return run(ctx)
	}
	event := InvocationEvent{Phase: "start", Identity: observation.identity, RequestID: requestID, AttemptID: uuid.NewString(), Attempt: attempt, Provider: sel.Provider, RequestedModel: sel.Model}
	started := false
	ctx = context.WithValue(ctx, beforeExecuteKey{}, func() error {
		event.At = time.Now().UTC()
		if err := observation.observe(event); err != nil {
			return &Error{Code: CodeModelNotReady, Message: "cannot persist invocation start"}
		}
		started = true
		return nil
	})
	reply, err := run(ctx)
	if started {
		event.Phase, event.At = "finish", time.Now().UTC()
		event.Invocation = Invocation{Served: reply.Served, Usage: reply.Usage, Cost: reply.Cost}
		event.UsageKnown = len(reply.Usage) > 0 && string(reply.Usage) != "null"
		event.ErrorCode = invocationCode(err)
		if observeErr := observation.observe(event); observeErr != nil {
			return reply, &Error{Code: CodeModelNotReady, Message: "cannot persist invocation finish"}
		}
	}
	return reply, err
}
