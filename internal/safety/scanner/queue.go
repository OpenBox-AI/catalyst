package scanner

import (
	"context"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

// Queue bounds (REQ-PERF-003).
const (
	MaxQueueJobs  = 64
	MaxQueueBytes = 32 << 20
)

// job is one accepted enqueue, its content resolved.
type job struct {
	req    Request
	blocks []atr.Block
	size   int
	seq    int64
	claim  *scanClaim
}

// queue is a FIFO bounded by job count and text size. Pushing past either
// bound drops the oldest jobs, which the caller records.
type queue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	jobs   []*job
	bytes  int
	closed bool
}

func newQueue() *queue {
	q := &queue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// push appends j and returns the jobs dropped to make room, oldest first.
func (q *queue) push(j *job) (dropped []*job, depth int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, j)
	q.bytes += j.size
	for len(q.jobs) > 1 && (len(q.jobs) > MaxQueueJobs || q.bytes > MaxQueueBytes) {
		old := q.jobs[0]
		q.jobs[0] = nil // the backing array must not keep the dropped job's text
		q.jobs = q.jobs[1:]
		q.bytes -= old.size
		dropped = append(dropped, old)
	}
	q.cond.Signal()
	return dropped, len(q.jobs)
}

// pop blocks for the next job; it returns nil once the queue is closed and
// empty, or ctx is done.
func (q *queue) pop(ctx context.Context) *job {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.jobs) == 0 && !q.closed && ctx.Err() == nil {
		q.cond.Wait()
	}
	if len(q.jobs) == 0 {
		return nil
	}
	j := q.jobs[0]
	q.jobs[0] = nil // the backing array must not keep a finished job's text
	q.jobs = q.jobs[1:]
	q.bytes -= j.size
	return j
}

func (q *queue) depth() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.jobs)
}

// close stops pop from waiting once the queue is empty.
func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

// wake wakes a waiting pop (after ctx is cancelled).
func (q *queue) wake() {
	q.mu.Lock()
	q.cond.Broadcast()
	q.mu.Unlock()
}
