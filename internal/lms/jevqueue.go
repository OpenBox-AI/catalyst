package lms

import (
	"bufio"
	"context"
	wire "encoding/binary"
	"io"
	"net"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

const jevQueueLimit = 32

type jevRequest struct {
	conn    net.Conn
	ctx     context.Context
	cancel  context.CancelFunc
	payload []byte
	// challenge is the caller's, which the answer is signed over.
	challenge approvalsig.Challenge
	audit     *securityAuditJob
}

func (r *jevRequest) close() {
	r.cancel()
	_ = r.conn.Close()
}

func readJevRequest(conn net.Conn, large bool) *jevRequest {
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	var header [9]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil || header[8] != jevAuditFrame && (header[8] > 1 || (header[8] == 1) != large) {
		return nil
	}
	deadline := time.Unix(0, int64(wire.BigEndian.Uint64(header[:])))
	if deadline.Before(time.Now()) || deadline.After(time.Now().Add(DefaultDeadline)) {
		return nil
	}
	challenge, err := proveJev(conn)
	if err != nil {
		return nil
	}
	_ = conn.SetDeadline(deadline)
	frame, err := bufio.NewReaderSize(conn, jevMaxRequestBytes+1).ReadSlice('\n')
	if err != nil || len(frame) < 2 {
		return nil
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	req := &jevRequest{conn: conn, ctx: ctx, cancel: cancel, payload: frame[:len(frame)-1], challenge: challenge}
	if header[8] == jevAuditFrame {
		// Confirm the submitting home before accepting responsibility for
		// the observation. A rejected frame counts as a caller-side miss.
		req.audit = readSecurityAudit(req.payload)
		if req.audit == nil {
			cancel()
			return nil
		}
		if err := req.answer(jevAuditAccepted); err != nil {
			cancel()
			return nil
		}
		req.payload = nil
		return req
	}
	go func() {
		var b [1]byte
		_, _ = conn.Read(b[:])
		cancel()
	}()
	return req
}

// One reader per admitted connection keeps a partial header from holding
// up another provider. The scheduler counts readers against its queue cap.
type jevIncoming struct {
	conn net.Conn
	err  error
}

func acceptJev(l net.Listener, stop <-chan struct{}, incoming chan<- jevIncoming) {
	conn, err := l.Accept()
	select {
	case incoming <- jevIncoming{conn, err}:
	case <-stop:
		if conn != nil {
			_ = conn.Close()
		}
	}
}
