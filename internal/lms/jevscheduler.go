package lms

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"time"
)

const jevOverflowIdle = 10 * time.Second

type jevLane struct {
	session *jevNativeSession
	busy    bool
	overlap jevOverlap
}

func (l *jevLane) release() {
	if l.session != nil {
		l.session.close()
		l.session = nil
	}
}

type jevResult struct {
	lane    *jevLane
	req     *jevRequest
	backend string
	elapsed time.Duration
	raw     []byte
	err     error
	cold    bool
}

func (l *jevLane) start(req *jevRequest, executable string, large, overflow bool, results chan<- jevResult) {
	cold := l.session == nil
	if cold {
		l.session = &jevNativeSession{ctx: context.Background(), executable: executable, large: large, overflow: overflow}
	}
	l.busy = true
	session := l.session
	judge := jevStyleActionJudge{executable: session.executable, large: large, gpu: session.executable != executable}
	backend := "cpu"
	if judge.gpu {
		backend = "gpu"
	} else if overflow {
		backend = "overflow"
	}
	go func() {
		start := time.Now()
		raw, err := session.score(req.ctx, judge, req.payload)
		if err == nil {
			_, err = decodeJevStyleScore(raw)
		}
		results <- jevResult{l, req, backend, time.Since(start), raw, err, cold}
	}()
}

// The event loop exclusively owns the sessions between frames. No scorer
// sees a second request until its previous result has been consumed.
func serveJevRequests(listener net.Listener, executable string, large bool, idle time.Duration, gpu *jevGPU, sinks ...SecurityAuditSink) error {
	var sink SecurityAuditSink
	if len(sinks) > 0 {
		sink = sinks[0]
	}
	var main, extra jevLane
	var metal jevMetal
	defer metal.close()
	metalTimer := time.NewTimer(jevOverflowIdle)
	metalTimer.Stop()
	defer metalTimer.Stop()
	var routing jevRouting
	var throughput jevThroughput
	defer gpu.close()
	defer main.release()
	defer extra.release()
	incoming := make(chan jevIncoming)
	stop := make(chan struct{})
	defer close(stop)
	defer listener.Close()
	accepting := false
	frames := make(chan *jevRequest, jevQueueLimit)
	results := make(chan jevResult, 3)
	var queue []*jevRequest
	var audit *jevRequest
	var auditLane *jevLane
	var retireAudit bool
	var readers int
	var serveErr error
	idleTimer := time.NewTimer(idle)
	defer idleTimer.Stop()
	overflowTimer := time.NewTimer(jevOverflowIdle)
	overflowTimer.Stop()
	defer overflowTimer.Stop()
	for {
		queue = slices.DeleteFunc(queue, func(req *jevRequest) bool {
			if req.ctx.Err() == nil {
				return false
			}
			req.close()
			return true
		})
		if serveErr != nil && readers == 0 && !main.busy && !extra.busy && !metal.busy && len(queue) == 0 {
			if errors.Is(serveErr, net.ErrClosed) || errors.Is(serveErr, io.ErrClosedPipe) {
				return nil
			}
			return serveErr
		}
		if !extra.busy && extra.session != nil && (!gpu.canOverflow(true) || main.session == nil) {
			extra.release()
		}
		if !main.busy && len(queue) > 0 {
			gpu.prepare(&main.session)
			// A retiring overflow scorer must release its slot before CPU fallback.
			if main.session == nil && !extra.busy {
				extra.release()
			}
			if main.session != nil || (!extra.busy && !metal.busy) {
				main.start(queue[0], executable, large, false, results)
				queue = slices.Delete(queue, 0, 1)
			}
		}
		metal.prepare(gpu, len(queue))
		if main.busy && main.session.executable != executable && !metal.busy && metal.session != nil && throughput.remaining == 0 && len(queue) > 0 {
			metalTimer.Stop()
			metal.start(queue[0], executable, large, false, results)
			queue = slices.Delete(queue, 0, 1)
		}
		if auditLane != &metal.jevLane && main.busy && metal.busy && main.overlap.since.IsZero() {
			main.overlap.since = time.Now()
			metal.overlap.since = main.overlap.since
		}
		if main.busy && main.session.executable != executable && !extra.busy && len(queue) > 1 && (metal.ready == nil || extra.session != nil) {
			if i := routing.overflowIndex(queue, extra.session == nil, time.Now()); i >= 0 && gpu.canOverflow(extra.session != nil) {
				routing.credit = 0
				overflowTimer.Stop()
				extra.start(queue[i], executable, large, true, results)
				queue = slices.Delete(queue, i, i+1)
			}
		}
		if !accepting && serveErr == nil && readers+len(queue) < jevQueueLimit {
			accepting = true
			go acceptJev(listener, stop, incoming)
		}
		var ready <-chan *jevNativeSession
		if !main.busy {
			ready = gpu.ready
		}
		var timeout <-chan time.Time
		if readers == 0 && len(queue) == 0 && !main.busy &&
			(!extra.busy || auditLane == &extra) && (!metal.busy || auditLane == &metal.jevLane) {
			timeout = idleTimer.C
		}
		select {
		case <-timeout:
			if audit != nil {
				audit.cancel()
				result := <-results
				result.lane.busy = false
			}
			return nil
		case candidate := <-metal.ready:
			metal.promote(gpu, candidate)
			metalTimer.Reset(jevOverflowIdle)
		case <-metalTimer.C:
			if auditLane == &metal.jevLane {
				retireAudit = true
				audit.cancel()
			}
			metal.retire()
		case <-overflowTimer.C:
			if auditLane == &extra {
				retireAudit = true
				audit.cancel()
			} else {
				extra.release()
			}
		case candidate := <-ready:
			gpu.promote(candidate, &main.session)
		case in := <-incoming:
			accepting = false
			if in.err != nil {
				serveErr = in.err
				continue
			}
			readers++
			go func() {
				req := readJevRequest(in.conn, large)
				if req == nil {
					_ = in.conn.Close()
				}
				frames <- req
				if req != nil && req.audit != nil {
					req.audit.record(sink)
				}
			}()
		case req := <-frames:
			readers--
			if req == nil {
				continue
			}
			if req.audit != nil {
				switch {
				case audit != nil || readers > 0 || len(queue) > 0 || main.busy || extra.busy || metal.busy:
					req.finishAudit("busy", "")
				case !gpu.canOverflow(true):
					req.finishAudit("no_spare_stream", "")
				default:
					if spare := auditSpare(&main, &extra, &metal.jevLane); spare != nil {
						audit, auditLane = req, spare
						spare.startAudit(req, executable, results)
					} else {
						req.finishAudit("no_spare_stream", "")
					}
				}
				continue
			}
			if audit != nil {
				audit.cancel()
			}
			queue = append(queue, req)
		case result := <-results:
			if result.req.audit != nil {
				audit, auditLane = nil, nil
				l := result.lane
				l.busy = false
				if result.err != nil || retireAudit {
					if l == &metal.jevLane {
						metal.retire()
					} else {
						l.release()
					}
				}
				retireAudit = false
				continue
			}
			var shared time.Duration
			if result.backend == "gpu" && auditLane != &metal.jevLane {
				peer := &main
				if result.lane == &main {
					peer = &metal.jevLane
				}
				shared = result.lane.overlap.finish(&peer.overlap, time.Now(), result.elapsed)
			}
			if gpu.observe != nil {
				gpu.observe(result)
			}
			l := result.lane
			l.busy = false
			if result.err != nil {
				l.release()
				if l == &metal.jevLane {
					metal.retire()
					delay := jevRetryDelay
					var failure *Error
					if errors.As(result.err, &failure) && failure.Code == CodeTimeout {
						delay = jevPressureCooldown
					}
					metal.retry = gpu.now().Add(delay)
				} else if result.backend == "gpu" {
					var failure *Error
					if errors.As(result.err, &failure) && failure.Code == CodeTimeout {
						// A timed-out stream is unusable. Require stable headroom before
						// rebuilding it. A canceled client, or a request that reached the
						// GPU with little time left, says nothing about the device.
						if deadline, _ := result.req.ctx.Deadline(); result.elapsed >= jevGPUHang && !time.Now().Before(deadline) {
							gpu.timedOut()
						} else {
							gpu.cooldown()
						}
					} else {
						gpu.recordFailure(jevRetryDelay)
					}
				}
			} else {
				service := result.elapsed
				if result.backend == "gpu" {
					gpu.timeouts = 0
					service = throughput.observe(len(result.req.payload), service, shared)
				}
				routing.record(result.backend, len(result.req.payload), service, result.cold)
				if l == &metal.jevLane {
					metalTimer.Reset(jevOverflowIdle)
				}
				if l == &extra {
					overflowTimer.Reset(jevOverflowIdle)
				}
			}
			if result.err == nil {
				_ = result.req.answer(result.raw)
			}
			result.req.close()
			idleTimer.Reset(idle)
		}
	}
}
