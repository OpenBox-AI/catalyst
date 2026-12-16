//go:build darwin || linux

package lane

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/discover"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// StatusHandler answers /status from a view it refreshes in the background:
// the machine's memory and what heavy work is running. It holds no leases and
// acts on nothing; it is what the lane serves before the resource manager
// takes over.
type StatusHandler struct {
	Version string        // the binary's version, reported as DaemonVersion
	Every   time.Duration // how often the view is refreshed; 0 means 5s

	// Read and Discover are the sources, variables for tests.
	Read     func() sysinfo.MemStats
	Discover func(model.Config) discover.Result

	once    sync.Once
	mu      sync.Mutex
	started time.Time
	cfg     model.Config
	view    api.Status
	ready   chan struct{}
}

func (s *StatusHandler) init() {
	s.once.Do(func() {
		s.started = time.Now()
		s.ready = make(chan struct{})
		if s.Every <= 0 {
			s.Every = 5 * time.Second
		}
		if s.Read == nil {
			s.Read = sysinfo.ReadMem
		}
		if s.Discover == nil {
			s.Discover = func(cfg model.Config) discover.Result {
				procs := sysinfo.ListProcs()
				return discover.Discover(cfg, procs)
			}
		}
		s.cfg = model.DefaultConfig()
	})
}

// Run refreshes the view until ctx ends. The first refresh happens at once.
func (s *StatusHandler) Run(ctx context.Context) {
	s.init()
	t := time.NewTicker(s.Every)
	defer t.Stop()
	for {
		s.refresh()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *StatusHandler) refresh() {
	mem := s.Read()
	res := s.Discover(s.cfg)
	byID := make(map[string]*model.Resource, len(res.Resources))
	for _, r := range res.Resources {
		byID[r.ID] = r
	}
	sources := map[string]string{discover.SrcDocker: "", discover.SrcSimctl: "", discover.SrcProcs: ""}
	for src, err := range res.Failed {
		sources[src] = err.Error()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	first := s.view.LastSweep.IsZero()
	s.view = api.Status{
		APIVersion: api.Version, DaemonVersion: s.Version, Mem: mem, Config: s.cfg,
		Resources: byID, Sources: sources, LastSweep: time.Now(), StartedAt: s.started,
	}
	if first {
		close(s.ready)
	}
}

// HandleCtx implements Handler. Only /status is served; everything else is
// refused, so a client built for the resource manager is told plainly.
func (s *StatusHandler) HandleCtx(ctx context.Context, path string, _ int, _ api.Req) (any, error) {
	s.init()
	if path != "/status" {
		return nil, fmt.Errorf("%s is not served yet: this lane only reports status", path)
	}
	select {
	case <-s.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.view
	return v, nil
}
