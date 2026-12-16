package scanner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

// Client deadlines (REQ-PERF-001, REQ-PERF-004): the hook may spend 2 ms
// handing over inline text and 50 ms when a block names a file.
const (
	InlineDeadline = 2 * time.Millisecond
	FileDeadline   = 50 * time.Millisecond
	ackDeadline    = 50 * time.Millisecond
)

// sendBuffer is the client socket's send buffer.
const sendBuffer = 1 << 20

// ErrUnreachable means nothing answered on the socket.
var ErrUnreachable = errors.New("scanner: unreachable")

// ErrCoverageUnknown means this peer does not provide per-admission coverage.
var ErrCoverageUnknown = errors.New("scanner: coverage is not available on this peer")

// Client talks to a scanner over its socket.
type Client struct {
	Socket string
	// Deadline overrides the per-request dial and write deadline (0: the
	// protocol defaults above). The CLI widens it; the hook does not.
	Deadline time.Duration
	// AckWait overrides how long to wait for the acknowledgement.
	AckWait time.Duration
	// ExpectedWindowsPID pins a task readiness probe to its scanner process.
	// Zero keeps the usual Windows account check.
	ExpectedWindowsPID uint32
}

func (c *Client) deadline(req Request) time.Duration {
	if c.Deadline > 0 {
		return c.Deadline
	}
	for _, b := range req.Blocks {
		if b.File != "" {
			return FileDeadline
		}
	}
	return InlineDeadline
}

// roundTrip sends one request and reads its reply.
func (c *Client) roundTrip(ctx context.Context, req Request, sendWithin, ackWithin time.Duration) (Reply, error) {
	if req.V == 0 {
		req.V = ProtocolVersion
	}
	if req.ID == "" {
		req.ID = NewRequestID()
	}
	if err := req.Validate(); err != nil {
		return Reply{}, fmt.Errorf("scanner: %w", err)
	}
	line, err := json.Marshal(req)
	if err != nil {
		return Reply{}, fmt.Errorf("scanner: encode: %w", err)
	}
	d := net.Dialer{Timeout: sendWithin}
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return Reply{}, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer conn.Close()
	if err := c.writeRequest(conn, line, sendWithin); err != nil {
		return Reply{}, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(ackWithin))
	raw, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return Reply{}, fmt.Errorf("scanner: no acknowledgement: %w", err)
	}
	var rep Reply
	if err := json.Unmarshal(raw, &rep); err != nil {
		return Reply{}, fmt.Errorf("scanner: bad reply: %w", err)
	}
	if rep.ID != req.ID {
		return rep, fmt.Errorf("scanner: reply for %q, sent %q", rep.ID, req.ID)
	}
	if !rep.OK {
		code, msg := "", ""
		if rep.Error != nil {
			code, msg = rep.Error.Code, rep.Error.Message
		}
		return rep, fmt.Errorf("scanner: %s: %s", code, msg)
	}
	return rep, nil
}

func (c *Client) writeRequest(conn net.Conn, line []byte, sendWithin time.Duration) error {
	if uc, ok := conn.(*net.UnixConn); ok {
		if err := verifyScannerPeer(uc, c.ExpectedWindowsPID); err != nil {
			return fmt.Errorf("%w: %v", ErrUnreachable, err)
		}
		// A macOS unix stream defaults to an 8 KiB send buffer. Queue the whole
		// inline request even if the scanner has not started reading yet.
		_ = uc.SetWriteBuffer(sendBuffer)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(sendWithin))
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("scanner: send: %w", err)
	}
	return nil
}

// Enqueue hands content to the scanner and reads only the acknowledgement.
func (c *Client) Enqueue(ctx context.Context, req Request) (Reply, error) {
	req.Op = OpEnqueue
	req.WantCoverage = true
	ack := c.AckWait
	if ack <= 0 {
		ack = ackDeadline
	}
	return c.roundTrip(ctx, req, c.deadline(req), ack)
}

// Coverage waits for one admission and may return pending at the deadline.
func (c *Client) Coverage(ctx context.Context, session, ref string, deadline time.Duration) (ScanOutcome, error) {
	if !coverageRefPattern.MatchString(ref) {
		return ScanOutcome{}, errors.New("scanner: invalid coverage reference")
	}
	ms := max(1, int(deadline/time.Millisecond))
	req := Request{Op: OpDrain, SessionRef: session, CoverageRef: ref, DeadlineMS: ms}
	rep, err := c.roundTrip(ctx, req, c.deadline(req), deadline+ackDeadline)
	if err != nil {
		return ScanOutcome{}, err
	}
	if rep.Coverage == nil || rep.Coverage.Ref != ref {
		return ScanOutcome{}, ErrCoverageUnknown
	}
	return *rep.Coverage, nil
}

// Status asks for the scanner's state.
func (c *Client) Status(ctx context.Context) (Status, error) {
	ack := c.AckWait
	if ack <= 0 {
		ack = time.Second
	}
	rep, err := c.roundTrip(ctx, Request{Op: OpStatus}, c.deadline(Request{}), ack)
	if err != nil {
		return Status{}, err
	}
	if rep.Status == nil {
		return Status{}, errors.New("scanner: status reply without a status")
	}
	return *rep.Status, nil
}

// Drain waits up to deadline for the work queued before it to finish. id is
// the drain request's id ("" for a fresh one).
func (c *Client) Drain(ctx context.Context, id string, deadline time.Duration) error {
	ms := int(deadline / time.Millisecond)
	if ms < 1 {
		ms = 1
	}
	_, err := c.roundTrip(ctx, Request{Op: OpDrain, ID: id, DeadlineMS: ms}, c.deadline(Request{}), deadline+time.Second)
	return err
}
