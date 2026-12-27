package telemetry

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type launchTestKey struct{}

func TestTimelineLaunchHeaderBecomesOnlyRequestContext(t *testing.T) {
	calls := 0
	alias := pathAlias{launchContext: func(ctx context.Context, value string) context.Context {
		calls++
		return context.WithValue(ctx, launchTestKey{}, value == strings.Repeat("a", 64))
	}}
	wrap, err := alias.GetHTTPHandler(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var hasContext bool
	handler, err := wrap(context.Background(), http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-OpenBox-Launch") != "" {
			t.Error("bearer reached downstream handler")
		}
		if r.URL.Path != "/v1/logs" {
			t.Error("path alias lost")
		}
		hasContext, _ = r.Context().Value(launchTestKey{}).(bool)
	}))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://"+DefaultAddr+MuseLogsPath, nil)
	req.Header.Set("X-OpenBox-Launch", strings.Repeat("a", 64))
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if !hasContext || calls != 1 {
		t.Fatal("request context missing")
	}
	if req.Header.Get("X-OpenBox-Launch") == "" || req.URL.Path != MuseLogsPath {
		t.Fatal("caller request mutated")
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "http://"+DefaultAddr+MuseLogsPath, nil))
	if hasContext || calls != 1 {
		t.Fatal("another request inherited launch context")
	}
	req.Header.Add("X-OpenBox-Launch", strings.Repeat("b", 64))
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if hasContext || calls != 1 {
		t.Fatal("ambiguous bearer accepted")
	}
}

func TestTimelineLaunchContextReachesCollectorEmitter(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	got := make(chan bool, 32)
	receiver, err := New(Config{Addr: addr}, WithLogWriter(io.Discard), WithLaunchContext(func(ctx context.Context, value string) context.Context {
		return context.WithValue(ctx, launchTestKey{}, value == strings.Repeat("a", 64))
	}), WithEmitter(emitterFunc(func(ctx context.Context, rec Record) error {
		yes, _ := ctx.Value(launchTestKey{}).(bool)
		got <- yes
		if _, ok := rec.Attrs["X-OpenBox-Launch"]; ok {
			t.Error("bearer became event metadata")
		}
		return nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err = receiver.StartStandalone(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer receiver.Shutdown(context.Background())
	hc := &http.Client{Timeout: time.Second}
	defer hc.CloseIdleConnections()
	for _, present := range []bool{true, false} {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/logs", bytes.NewReader(museFixtureProto(t)))
		req.Header.Set("Content-Type", "application/x-protobuf")
		if present {
			req.Header.Set("X-OpenBox-Launch", strings.Repeat("a", 64))
		}
		response, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatal(response.StatusCode)
		}
		for range 6 {
			select {
			case yes := <-got:
				if yes != present {
					t.Fatal("collector lost or leaked per-request context")
				}
			case <-time.After(time.Second):
				t.Fatal("no collector emission")
			}
		}
	}
}
