package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalOnlyRefusesAnotherHostOrPage(t *testing.T) {
	h := LocalOnly("dev.box:8788", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, c := range []struct {
		host, origin string
		want         int
	}{
		{"127.0.0.1:8788", "", 200},
		{"localhost:8788", "", 200},
		{"[::1]:8788", "", 200},
		{"dev.box:8788", "", 200},
		{"", "", 200},
		{"127.0.0.1:8788", "http://localhost:3000", 200},
		{"rebound.example:8788", "", 403},
		{"127.0.0.1.rebound.example", "", 403},
		{"127.0.0.1:8788", "https://page.example", 403},
		{"127.0.0.1:8788", "null", 403},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Host = c.host
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("Host %q Origin %q = %d, want %d", c.host, c.origin, rec.Code, c.want)
		}
	}
}
