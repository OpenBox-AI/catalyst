package cloudlink

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Server answers cloud machines. It can read rules, record a question and
// store history. It has no request that approves anything.
type Server struct {
	Store    Store
	TraceDir string
	// Capture is this computer's content capture setting. While it is off, a
	// record keeps no text from the cloud machine. Nil is on.
	Capture func() bool
	// Poll is how often a held ask looks for an answer, which another process
	// records.
	Poll time.Duration

	// Requests with the key and without it have limits of their own, so
	// someone who only knows the address cannot use up the thread's.
	known, unknown bucket
}

const (
	ratePerSecond = 20
	rateBurst     = 80
)

type bucket struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

// Handler serves the three requests.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// Version 1 was in v0.4.0-rc.1 and listed names. Its connector takes "not
	// found" for a computer that is away and keeps its old rules, but it blocks
	// when it is refused.
	mux.HandleFunc("GET /v1/rules", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, http.StatusUnauthorized, "update the Catalyst Cloud plugin")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, notServed, http.StatusNotFound)
	})
	mux.HandleFunc("GET /v2/rules", s.guard(s.getRules))
	mux.HandleFunc("POST /v1/asks", s.guard(s.postAsk))
	mux.HandleFunc("POST /v1/history", s.guard(s.postHistory))
	return mux
}

// Serve listens on addr, which must be loopback, until ctx ends.
func (s *Server) Serve(ctx context.Context, addr string, ready func(net.Addr)) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("the cloud link listens on this computer only; use a loopback address such as " + DefaultAddr)
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second,
		WriteTimeout: MaxWait + 20*time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	if ready != nil {
		ready(l.Addr())
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(stop)
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}

func (s *bucket) allow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.last.IsZero() {
		s.tokens = rateBurst
	} else {
		s.tokens = min(rateBurst, s.tokens+now.Sub(s.last).Seconds()*ratePerSecond)
	}
	s.last = now
	if s.tokens < 1 {
		return false
	}
	s.tokens--
	return true
}

func (s *Server) guard(next func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if ok {
			var err error
			if ok, err = s.Store.authorize(strings.TrimSpace(key)); err != nil {
				fail(w, http.StatusInternalServerError, "the cloud link could not be read")
				return
			}
		}
		limit := &s.unknown
		if ok {
			limit = &s.known
		}
		if !limit.allow() {
			fail(w, http.StatusTooManyRequests, "too many requests")
			return
		}
		if !ok {
			fail(w, http.StatusUnauthorized, "the key is not accepted")
			return
		}
		s.Store.used(r.Context())
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next(w, r)
	}
}

func (s *Server) getRules(w http.ResponseWriter, r *http.Request) {
	// A name that is not connected, or is no name at all, gets no rules.
	rules, err := s.Store.rules(r.URL.Query()["repo"])
	if err != nil {
		// The error can name a local path, so it stays here.
		fail(w, http.StatusInternalServerError, "the saved rules could not be read")
		return
	}
	rules.NoText = !s.keepsText()
	reply(w, rules)
}

func (s *Server) postAsk(w http.ResponseWriter, r *http.Request) {
	var req AskRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := s.Store.ask(r.Context(), req)
	switch {
	case errors.Is(err, ErrTooMany):
		fail(w, http.StatusTooManyRequests, err.Error())
		return
	case errors.Is(err, errInvalid):
		fail(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		fail(w, http.StatusInternalServerError, "the question could not be saved")
		return
	}
	poll := s.Poll
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	end := time.Now().Add(min(max(time.Duration(req.WaitMS)*time.Millisecond, 0), MaxWait))
	for a.Status(s.Store.now()) == StatusWaiting && time.Now().Before(end) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(poll):
		}
		now, ok, err := s.Store.find(a.Key, s.Store.now())
		if err != nil || !ok {
			break
		}
		a = now
	}
	reply(w, AskReply{ID: a.ID, Status: a.Status(s.Store.now())})
}

func (s *Server) keepsText() bool { return s.Capture == nil || s.Capture() }

func (s *Server) postHistory(w http.ResponseWriter, r *http.Request) {
	var req HistoryRequest
	if !decode(w, r, &req) {
		return
	}
	next, err := s.Store.history(r.Context(), s.TraceDir, s.keepsText(), req)
	switch {
	case errors.Is(err, errInvalid):
		fail(w, http.StatusBadRequest, err.Error())
	case err != nil:
		fail(w, http.StatusInternalServerError, "the history could not be saved")
	default:
		reply(w, HistoryReply{Next: next})
	}
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			fail(w, http.StatusRequestEntityTooLarge, "the request is too large")
			return false
		}
		fail(w, http.StatusBadRequest, errInvalid.Error())
		return false
	}
	return true
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, text string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": text})
}
