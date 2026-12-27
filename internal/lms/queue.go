package lms

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gofrs/flock"
	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const queueTick = 12 * time.Millisecond
const pendingLimit = 32
const starvation = 10 * time.Second

// maxGoalReadings is how many sessions' goals are read at once. A reading
// mostly waits for the provider, so the limit protects the account's rate
// limit and small computers, not the processor.
const maxGoalReadings = 3

// Each caller holds an OS lock for its lifetime. The queue journal contains
// scheduling metadata only. A process death releases its lease automatically.
type queueEntry struct {
	ID                 string
	Session            string `json:",omitempty"`
	Revision           int    `json:",omitempty"`
	Priority           int
	Expires            time.Time
	ClassificationWait time.Time `json:",omitzero"`
	FirstPreemption    time.Time `json:",omitzero"`
	Audit              bool      `json:",omitempty"`
	Running            bool      `json:",omitempty"`
	Preempt            bool      `json:",omitempty"`
	Child              int       `json:",omitempty"`
	ChildBirth         uint64    `json:",omitempty"`
}

// goalReading reports a reading of a session's goal. Only those carry a
// session. They have their own slots: they neither wait for the other calls
// nor hold them up.
func (e queueEntry) goalReading() bool { return e.Session != "" }

type lane struct {
	dir string
	id  string
}
type dispatch func(context.Context, func(int) error) (Result, error)

type workDirKey struct{}
type backgroundClassificationKey struct{}

// WithBackgroundClassification gives detached session rule classification an
// opportunity to dispatch after waiting behind other requests.
func WithBackgroundClassification(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundClassificationKey{}, true)
}

func profileDir(id string) string { return filepath.Join(os.TempDir(), "openbox-inference-"+id) }

func (l lane) lease(id string) string { return filepath.Join(l.dir, id+".lock") }
func (l lane) change(ctx context.Context, fn func(*[]queueEntry) error) error {
	lock := flock.New(filepath.Join(l.dir, "queue.lock"))
	ok, err := lock.TryLockContext(ctx, queueTick)
	if err != nil {
		return err
	}
	if !ok {
		return context.DeadlineExceeded
	}
	defer lock.Unlock()
	path := filepath.Join(l.dir, "queue.json")
	var entries []queueEntry
	b, err := devconfig.ReadRegular(path, 64<<10)
	if err == nil {
		if err = json.Unmarshal(b, &entries); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	old := slices.Clone(entries)
	now := time.Now()
	entries = slices.DeleteFunc(entries, func(e queueEntry) bool {
		if e.ID == l.id {
			return false
		}
		if uuid.Validate(e.ID) != nil {
			return true
		}
		lease := flock.New(l.lease(e.ID))
		free, err := lease.TryLock()
		if err != nil || !free {
			return !e.Running && !e.Expires.After(now)
		}
		// A PID can be recycled while an abandoned journal sits on disk.
		if e.Child > 0 && e.ChildBirth != 0 && processBirth(e.Child) == e.ChildBirth {
			killTree(e.Child)
		}
		_ = os.RemoveAll(profileDir(e.ID))
		_ = lease.Unlock()
		_ = os.Remove(l.lease(e.ID))
		return true
	})
	if err = fn(&entries); err != nil {
		return err
	}
	if slices.Equal(entries, old) {
		return nil
	}
	b, err = json.Marshal(entries)
	if err != nil {
		return err
	}
	return writeFile0600(path, b)
}

// nextGoalReading is the longest waiting goal reading that may start, or -1.
func nextGoalReading(entries []queueEntry, now time.Time) int {
	pick, running := -1, 0
	for i, e := range entries {
		switch {
		case !e.goalReading():
		case e.Running:
			running++
		case pick < 0 && e.Expires.After(now):
			pick = i
		}
	}
	if running >= maxGoalReadings {
		return -1
	}
	return pick
}

// winner is the next of the other calls, which run one at a time, or -1.
func winner(entries []queueEntry, now time.Time) int {
	for _, e := range entries {
		if e.Running && !e.goalReading() && !(e.Audit && e.Preempt) {
			return -1
		}
	}
	pick := -1
	for i, e := range entries {
		if e.goalReading() {
			continue
		}
		if e.Audit && len(entries) > 1 || !e.Expires.After(now) {
			continue
		}
		if (!e.ClassificationWait.IsZero() && now.Sub(e.ClassificationWait) >= starvation) ||
			(!e.FirstPreemption.IsZero() && now.Sub(e.FirstPreemption) >= starvation) {
			return i
		}
		if pick < 0 || e.Priority < entries[pick].Priority {
			pick = i
		}
	}
	return pick
}

func schedule(ctx context.Context, s Session, op *Operation, run dispatch) (Result, error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	l := lane{filepath.Join(home, "inference-queue"), uuid.NewString()}
	if err = os.MkdirAll(l.dir, 0700); err != nil {
		return nil, err
	}
	lease := flock.New(l.lease(l.id))
	if err = lease.Lock(); err != nil {
		return nil, err
	}
	defer func() { _ = lease.Unlock(); _ = os.Remove(l.lease(l.id)) }()
	e := queueEntry{ID: l.id, Priority: 2}
	switch op.Name {
	case OpSecurityAudit:
		e.Priority, e.Audit = 2, true
	case "criterion", "component", "batch", FamilyAdjudication, OpATRSecurity:
		e.Priority = 0
	case "drift", OpDriftReply:
		e.Priority = 1
	case RuleCompileSchema:
		e.FirstPreemption, _ = ctx.Value(compilationPreemptionKey{}).(time.Time)
	case SchemaConstraintCheck:
		if ctx.Value(backgroundClassificationKey{}) == true {
			e.ClassificationWait = time.Now()
		}
	case SchemaSessionGoal:
		e.Revision = s.PromptRevision
		e.Session = s.Provider + "\x00" + s.AgentID + "\x00" + s.CheckoutKey + "\x00" + s.SessionID
	}
	// A goal reading's time to wait is apart from its time to read.
	waiting := ctx
	if e.goalReading() {
		var stop context.CancelFunc
		waiting, stop = context.WithTimeout(ctx, ExtractionWait)
		defer stop()
	}
	e.Expires, _ = waiting.Deadline()
	pressure := &Error{Code: CodeQueuePressure, Message: "expired before dispatch"}
	if err = l.change(waiting, func(entries *[]queueEntry) error {
		q := *entries
		if e.Audit && len(q) != 0 {
			return &Error{Code: CodeQueuePressure, Message: "live work has priority"}
		}
		if e.Session != "" {
			for _, p := range q {
				if p.Session == e.Session && p.Revision > e.Revision {
					return &Error{Code: CodeBusy, Message: "superseded extraction revision"}
				}
			}
			q = slices.DeleteFunc(q, func(p queueEntry) bool { return !p.Running && p.Session == e.Session })
		}
		pending := 0
		for i := range q {
			// Each kind of call has its own limit, so a burst of new sessions
			// cannot refuse a check.
			if q[i].goalReading() == e.goalReading() && !q[i].Running && !q[i].Audit {
				pending++
			}
			// The newer reading covers every prompt the older one reads.
			if e.goalReading() && q[i].Running && q[i].Session == e.Session && q[i].Revision < e.Revision {
				q[i].Preempt = true
			}
			// An audit owns a disposable spare stream. Live jobs can
			// proceed before its cancellation cleanup completes.
			if q[i].Audit {
				q[i].Preempt = true
			}
			if e.Priority == 0 && q[i].Running && q[i].Priority == 2 && !q[i].goalReading() &&
				(q[i].FirstPreemption.IsZero() || time.Since(q[i].FirstPreemption) < starvation) {
				q[i].Preempt = true
			}
		}
		if pending >= pendingLimit {
			return &Error{Code: CodeQueuePressure, Message: "inference queue is full"}
		}
		*entries = append(q, e)
		return nil
	}); err != nil {
		if waiting.Err() != nil {
			return nil, pressure
		}
		return nil, err
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = l.change(clean, func(q *[]queueEntry) error {
			*q = slices.DeleteFunc(*q, func(p queueEntry) bool { return p.ID == l.id })
			return nil
		})
	}()
	tick := time.NewTicker(queueTick)
	defer tick.Stop()
	for waiting.Err() == nil {
		started := false
		err = l.change(waiting, func(q *[]queueEntry) error {
			next := winner
			if e.goalReading() {
				next = nextGoalReading
			}
			pick := next(*q, time.Now())
			for i := range *q {
				p := &(*q)[i]
				if p.ID == l.id {
					if p.Audit && p.Preempt {
						return &Error{Code: CodeQueuePressure}
					}
					if i == pick {
						p.Running = true
						started = true
					}
					return nil
				}
			}
			return &Error{Code: CodeBusy, Message: "superseded by another extraction"}
		})
		if err != nil {
			if waiting.Err() != nil {
				return nil, pressure
			}
			return nil, err
		}
		if started {
			ctx := ctx
			if e.goalReading() {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, ExtractionDeadline)
				defer stop()
			}
			compilation := compileState(ctx)
			if err := compilation.launch(); err != nil {
				return nil, err
			}
			compilation.emit("compiling", "", 0)
			child, cancel := context.WithCancel(context.WithValue(ctx, workDirKey{}, profileDir(l.id)))
			type reply struct {
				res Result
				err error
			}
			finished := make(chan reply, 1)
			go func() {
				r, err := run(child, func(pid int) error {
					return l.change(child, func(q *[]queueEntry) error {
						for i := range *q {
							if (*q)[i].ID == l.id {
								(*q)[i].Child = pid
								(*q)[i].ChildBirth = processBirth(pid)
								return nil
							}
						}
						return &Error{Code: CodeBusy}
					})
				})
				finished <- reply{r, err}
			}()
			preempted := false
			for {
				select {
				case v := <-finished:
					cancel()
					if ctx.Err() != nil {
						return nil, &Error{Code: CodeTimeout}
					}
					if e.Audit || !preempted || v.err == nil {
						return v.res, v.err
					}
					// Let the compilation owner retry with a fresh request deadline.
					// Returning also releases this lane entry before retry backoff.
					if compilation != nil {
						at := e.FirstPreemption
						if at.IsZero() {
							at = time.Now()
						}
						return nil, &compilationPreempted{at: at}
					}
					err = l.change(ctx, func(q *[]queueEntry) error {
						for i, p := range *q {
							if p.ID == l.id {
								p.Running, p.Preempt, p.Child, p.ChildBirth = false, false, 0, 0
								// Let urgent work go first after preempting a classifier.
								if !p.ClassificationWait.IsZero() {
									p.ClassificationWait = time.Now()
								} else if p.FirstPreemption.IsZero() {
									p.FirstPreemption = time.Now()
								}
								for _, other := range *q {
									if other.ID != p.ID && p.Session != "" && other.Session == p.Session && other.Revision >= p.Revision {
										return &Error{Code: CodeBusy, Message: "superseded extraction revision"}
									}
								}
								(*q)[i] = p
								return nil
							}
						}
						return &Error{Code: CodeBusy}
					})
					if err != nil {
						return nil, err
					}
					goto wait
				case <-ctx.Done():
					cancel()
					<-finished
					return nil, &Error{Code: CodeTimeout}
				case <-tick.C:
					err = l.change(ctx, func(q *[]queueEntry) error {
						for _, p := range *q {
							if p.ID == l.id && p.Preempt {
								preempted = true
								cancel()
							}
						}
						return nil
					})
					if err != nil {
						cancel()
						<-finished
						if ctx.Err() != nil {
							return nil, &Error{Code: CodeTimeout}
						}
						return nil, err
					}
				}
			}
		}
	wait:
		select {
		case <-waiting.Done():
			return nil, pressure
		case <-tick.C:
		}
	}
	return nil, pressure
}
