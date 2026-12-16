package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Org-mode authored constraints: the wire types Core's constraint leg
// returns on /evaluate, and the three developer-agent endpoints beside it.
// Every call carries the same workload credentials as /evaluate.

const (
	constraintPackPath     = "/api/v3/governance/constraints/pack"
	acknowledgementsPath   = "/api/v3/governance/acknowledgements"
	claimNoncePath         = "/api/v3/governance/claim-nonce"
	maxConstraintRespBytes = 1 << 20
)

// ConstraintFinding is one finding Core recorded, named by its opaque ID.
type ConstraintFinding struct {
	FindingID       string   `json:"finding_id"`
	RuleUID         string   `json:"rule_uid"`
	RuleRevisionUID string   `json:"rule_revision_uid"`
	Label           string   `json:"label"`
	Result          string   `json:"result"`
	CheckKind       string   `json:"check_kind"`
	Path            string   `json:"path,omitempty"`
	Approver        string   `json:"approver"`
	Replies         []string `json:"replies"`
	Reason          string   `json:"reason,omitempty"`
}

// ConstraintDecision is the response's constraint_decision: the immutable
// decision this attempt produced.
type ConstraintDecision struct {
	DecisionID   string              `json:"decision_id"`
	AttemptID    string              `json:"attempt_id,omitempty"`
	Readiness    string              `json:"readiness"`
	Retryable    bool                `json:"retryable,omitempty"`
	Reason       string              `json:"reason,omitempty"`
	Unresolved   []ConstraintFinding `json:"unresolved"`
	Advisory     []ConstraintFinding `json:"advisory,omitempty"`
	CoverageLost int                 `json:"coverage_lost,omitempty"`
}

// ApprovalRoute is the response's approval: who resolves a REQUIRE_APPROVAL.
type ApprovalRoute struct {
	Approver        string `json:"approver"`
	RuleUID         string `json:"rule_uid,omitempty"`
	RuleRevisionUID string `json:"rule_revision_uid,omitempty"`
	FindingID       string `json:"finding_id,omitempty"`
}

// SelfApproval reports whether a REQUIRE_APPROVAL is the developer's own to
// resolve by acknowledgement: it has no admin approval to wait for, so the
// approval hold must not poll for one.
func (e Evaluation) SelfApproval() bool {
	return e.Verdict == VerdictRequireApproval && e.Approval != nil && e.Approval.Approver == "self"
}

// ConstraintPack is one pack response. NotModified is a 304 for the ETag the
// caller sent; Unready is a 503 the caller retries after a refresh.
type ConstraintPack struct {
	Body        []byte
	ETag        string
	NotModified bool
	Unready     bool
	Readiness   string
}

// FetchConstraintPack fetches the agent's pack for one canonical repo and,
// when ticket is set, that (ticket, repo) lineage's shared context,
// conditionally on the cached representation's ETag.
func (c *Client) FetchConstraintPack(ctx context.Context, repo, ticket, etag string) (ConstraintPack, error) {
	headers := http.Header{}
	if etag != "" {
		headers.Set("If-None-Match", etag)
	}
	q := "?repo=" + url.QueryEscape(repo)
	if ticket != "" {
		q += "&ticket=" + url.QueryEscape(ticket)
	}
	status, h, body, err := c.request(ctx, http.MethodGet, constraintPackPath+q, nil, headers)
	if err != nil {
		return ConstraintPack{}, err
	}
	switch status {
	case http.StatusOK:
		return ConstraintPack{Body: body, ETag: strongETag(h.Get("ETag"))}, nil
	case http.StatusNotModified:
		return ConstraintPack{ETag: etag, NotModified: true}, nil
	case http.StatusServiceUnavailable:
		var r struct {
			Readiness string `json:"readiness"`
		}
		_ = json.Unmarshal(body, &r)
		return ConstraintPack{Unready: true, Readiness: r.Readiness}, nil
	}
	return ConstraintPack{}, &httpError{path: constraintPackPath, status: status, body: string(body)}
}

// strongETag returns the pack's ETag in the strong form Core issues. A proxy
// that compresses the response in transit (the hosted environments sit
// behind one) re-labels it weak, W/"…"; the pack bytes are unchanged, but
// the facts schema accepts only the strong form, so a weak tag carried into
// the facts makes Core refuse them as malformed and every rule's
// unavailable policy decide instead of the check.
func strongETag(etag string) string {
	return strings.TrimPrefix(etag, "W/")
}

// AckItem names one finding and the reply.
type AckItem struct {
	FindingID     string `json:"finding_id"`
	Type          string `json:"type"`
	FeedbackLabel string `json:"feedback_label,omitempty"`
}

// AckRequest is one acknowledgement request; RequestID makes it idempotent.
type AckRequest struct {
	RequestID string    `json:"request_id"`
	SessionID string    `json:"session_id"`
	Channel   string    `json:"channel"`
	Reason    string    `json:"reason,omitempty"`
	Items     []AckItem `json:"items"`
}

// AckOutcome is what one item earned.
type AckOutcome struct {
	FindingID         string `json:"finding_id"`
	AcknowledgementID string `json:"acknowledgement_id"`
	Type              string `json:"type"`
	Grant             string `json:"grant"`
	Replayed          bool   `json:"replayed,omitempty"`
}

// AckResponse is the request's result. Continuation is the single-use token
// the retry of a once-granted action presents.
type AckResponse struct {
	RequestID             string       `json:"request_id"`
	Acknowledgements      []AckOutcome `json:"acknowledgements"`
	Continuation          string       `json:"continuation,omitempty"`
	ContinuationExpiresAt string       `json:"continuation_expires_at,omitempty"`
}

// AckRefusal is a refused request: Core's fixed code, never request text.
type AckRefusal struct {
	Status    int    `json:"-"`
	Code      string `json:"error"`
	FindingID string `json:"finding_id,omitempty"`
}

func (r *AckRefusal) Error() string {
	return fmt.Sprintf("acknowledgement refused (%d %s)", r.Status, r.Code)
}

// Acknowledge submits one acknowledgement request.
func (c *Client) Acknowledge(ctx context.Context, req AckRequest) (AckResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return AckResponse{}, err
	}
	status, _, rb, err := c.request(ctx, http.MethodPost, acknowledgementsPath, body, nil)
	if err != nil {
		return AckResponse{}, err
	}
	if status != http.StatusOK {
		refusal := &AckRefusal{Status: status}
		if json.Unmarshal(rb, refusal) != nil || refusal.Code == "" {
			refusal.Code = http.StatusText(status)
		}
		return AckResponse{}, refusal
	}
	var out AckResponse
	if err := json.Unmarshal(rb, &out); err != nil {
		return AckResponse{}, fmt.Errorf("decode acknowledgement response: %w", err)
	}
	return out, nil
}

// ClaimNonce is a one-time nonce Core issued to this agent's workload.
type ClaimNonce struct {
	AgentID   string `json:"agent_id"`
	Nonce     string `json:"nonce"`
	ExpiresAt string `json:"expires_at"`
}

// IssueClaimNonce asks Core for a claim nonce bound to this agent.
func (c *Client) IssueClaimNonce(ctx context.Context) (ClaimNonce, error) {
	status, _, rb, err := c.request(ctx, http.MethodPost, claimNoncePath, []byte("{}"), nil)
	if err != nil {
		return ClaimNonce{}, err
	}
	if status != http.StatusOK {
		return ClaimNonce{}, &httpError{path: claimNoncePath, status: status, body: string(rb)}
	}
	var out ClaimNonce
	if err := json.Unmarshal(rb, &out); err != nil || out.Nonce == "" {
		return ClaimNonce{}, errors.New("claim nonce: malformed response")
	}
	return out, nil
}

// request sends one authenticated request and returns any status: the
// callers above give each status its own meaning. A 401 gets the same one
// cold retry /evaluate's post gives it.
func (c *Client) request(ctx context.Context, method, path string, body []byte, headers http.Header) (int, http.Header, []byte, error) {
	status, h, rb, err := c.requestOnce(ctx, method, path, body, headers)
	if err == nil && status == http.StatusUnauthorized && ctx.Err() == nil {
		_ = c.tokens.Invalidate()
		status, h, rb, err = c.requestOnce(ctx, method, path, body, headers)
	}
	return status, h, rb, err
}

func (c *Client) requestOnce(ctx context.Context, method, path string, body []byte, headers http.Header) (int, http.Header, []byte, error) {
	token, _, err := c.tokens.Token(ctx)
	if err != nil {
		return 0, nil, nil, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.setWorkloadHeaders(req.Header, token)
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, maxConstraintRespBytes))
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, resp.Header, rb, nil
}
