package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A page in the developer's browser can reach this port, directly or by
// rebinding its own name to this computer. Its requests carry that name in Host
// or in Origin, and no coding tool's export does.
func TestTheReceiverRefusesRequestsFromWebPages(t *testing.T) {
	served, logged := 0, []string{}
	wrap, err := pathAlias{warn: func(f string, _ ...any) { logged = append(logged, f) }}.GetHTTPHandler(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h, err := wrap(context.Background(), http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served++ }))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		host, origin string
		want         int
	}{
		{"127.0.0.1:8789", "", http.StatusOK},
		{"localhost:8789", "", http.StatusOK},
		{"LocalHost", "", http.StatusOK},
		{"[::1]:8789", "", http.StatusOK},
		{"127.0.0.1:8789", "http://127.0.0.1:8789", http.StatusOK},
		{"rebound.example:8789", "", http.StatusForbidden},
		{"rebound.example", "", http.StatusForbidden},
		{"127.0.0.1.rebound.example:8789", "", http.StatusForbidden},
		{"192.0.2.1:8789", "", http.StatusForbidden},
		{"127.0.0.1:8789", "https://page.example", http.StatusForbidden},
		{"127.0.0.1:8789", "null", http.StatusForbidden},
		{"rebound.example:8789", "http://rebound.example:8789", http.StatusForbidden},
	} {
		for _, path := range []string{"/v1/logs", "/v1/traces", "/v1/metrics", MuseLogsPath, MuseTracesPath} {
			served = 0
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Host = c.host
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want || (served == 1) != (c.want == http.StatusOK) {
				t.Errorf("%s Host %q Origin %q = %d, served %d; want %d", path, c.host, c.origin, rec.Code, served, c.want)
			}
		}
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "refused") {
		t.Errorf("a burst of refusals logged %q, want one line", logged)
	}
}
