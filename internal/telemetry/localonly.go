package telemetry

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// ListenerProofPath answers a challenge that shows which program holds the
// receiver's port (WithListenerProof).
const ListenerProofPath = "/openbox/listener"

// refusalLogEvery spaces the log lines of refused requests: a page can send
// thousands, and a refused exporter's data is otherwise lost without a trace.
const refusalLogEvery = time.Minute

// localRequest reports whether r came from a program on this computer rather
// than a web page. A page can rebind its own name to 127.0.0.1, which Host then
// carries, or post here directly, which Origin then names. listenAddr's host is
// accepted too, because a developer may listen on a name of their own.
//
// It repeats the rule of gateway.LocalOnly: this package imports nothing from
// this repository, and a check handed in from outside could be left out.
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

// refusals logs at most one refused request per refusalLogEvery.
type refusals struct{ last atomic.Int64 }

func (l *refusals) log(warn func(string, ...any), r *http.Request) {
	now, last := time.Now().UnixNano(), l.last.Load()
	if warn == nil || last != 0 && now-last < int64(refusalLogEvery) || !l.last.CompareAndSwap(last, now) {
		return
	}
	warn("openbox telemetry: refused a request that did not come from a program on this computer (Host %.100q, Origin %.100q)",
		r.Host, r.Header.Get("Origin"))
}
