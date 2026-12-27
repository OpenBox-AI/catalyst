package gateway

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// LocalOnly refuses a request a web page could have sent to a listener on this
// computer: one whose Host is another name (a page can rebind its own name to
// 127.0.0.1), or whose Origin is a page from elsewhere. It guards a listener's
// own endpoints. It must never wrap an intercepted call, which carries the
// provider's Host and the provider page's Origin. listenAddr's host is accepted
// too, because a developer may listen on a name of their own.
//
// internal/telemetry has its own copy: it imports nothing from this repository.
func LocalOnly(listenAddr string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localRequest(listenAddr, r) {
			http.Error(w, "refused: not a request from this computer", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func localRequest(listenAddr string, r *http.Request) bool {
	if r.Host != "" && !localHost(listenAddr, r.Host) {
		return false
	}
	for _, origin := range r.Header.Values("Origin") {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !localHost(listenAddr, u.Host) {
			return false
		}
	}
	return true
}

func localHost(listenAddr, hostport string) bool {
	host := bareHost(hostport)
	if strings.EqualFold(host, "localhost") || strings.EqualFold(host, bareHost(listenAddr)) {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func bareHost(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
}
