package middleware

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AuthThrottle limits repeated failing requests per client IP (per /64 network
// for IPv6) within a time window. It is meant for authentication-style endpoints
// (admin password auth, and any other endpoint where a caller repeatedly retries
// credentials) to slow brute-force without counting requests that succeed.
//
// A request takes one of the attempts of its IP before the wrapped handler runs
// and gives it back if it did not fail. This gives three properties that matter
// for auth endpoints:
//
//   - Successful requests do not accrue against the limit, and each source IP is
//     counted independently, so a caller presenting valid credentials is not
//     affected by a different source actively brute-forcing.
//   - Concurrent requests cannot get past the limit: the ones still in progress
//     count too. So more than max simultaneous requests from one IP are rejected
//     even if all of them would succeed.
//   - Once an IP is over the limit its requests are rejected before the handler
//     runs, so the response cannot reveal whether the submitted credentials were
//     valid.
//
// It is safe for concurrent use. Wrap a handler with Middleware:
//
//	throttle := middleware.NewAuthThrottle(10, time.Minute, nil)
//	mux.Handle(path, throttle.Middleware(handler))
type AuthThrottle struct {
	max       int
	window    time.Duration
	isFailure func(status int) bool

	mu        sync.Mutex
	attempts  map[string]int // failed and in-progress requests per IP.
	windowEnd time.Time
}

// authThrottleMapCap bounds the number of tracked IPs so a flood of requests with
// varying source addresses cannot grow the map without limit.
const authThrottleMapCap = 10000

// NewAuthThrottle creates an AuthThrottle allowing at most max failing requests
// per client IP within window, after which further requests from that IP are
// rejected with 429 until the window rolls over. isFailure decides, from the
// status the wrapped handler wrote, whether a request counts as a failure; if
// nil, any status >= 400 counts.
func NewAuthThrottle(max int, window time.Duration, isFailure func(status int) bool) *AuthThrottle {
	if isFailure == nil {
		isFailure = func(status int) bool { return status >= 400 }
	}
	return &AuthThrottle{
		max:       max,
		window:    window,
		isFailure: isFailure,
		attempts:  make(map[string]int),
	}
}

// Middleware wraps h with per-IP failure throttling.
func (t *AuthThrottle) Middleware(h http.Handler) http.Handler {
	retryAfter := strconv.Itoa(int(t.window.Seconds()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := throttleKey(clientIP(r))
		window, ok := t.acquire(ip)
		if !ok {
			w.Header().Set("Retry-After", retryAfter)
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
		sw := &statusResponseWriter{ResponseWriter: w, status: http.StatusOK}
		h.ServeHTTP(sw, r)
		if !t.isFailure(sw.Status()) {
			t.release(ip, window)
		}
	})
}

// acquire takes one attempt of ip and reports whether the request may reach the
// handler. The check and the count are one atomic step, so concurrent requests
// cannot all pass on the same count. It rolls the window over, discarding
// accumulated counts once the window elapses, and returns the end of the window
// the attempt belongs to, to be passed to release.
//
// New IPs are not tracked once the map is at capacity, keeping memory bounded
// under an address-varying flood. The zero time is returned for them.
func (t *AuthThrottle) acquire(ip string) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if now := time.Now(); now.After(t.windowEnd) {
		t.attempts = make(map[string]int)
		t.windowEnd = now.Add(t.window)
	}
	n, tracked := t.attempts[ip]
	if n >= t.max {
		return time.Time{}, false
	}
	if !tracked && len(t.attempts) >= authThrottleMapCap {
		return time.Time{}, true
	}
	t.attempts[ip] = n + 1
	return t.windowEnd, true
}

// release gives back an attempt taken by acquire. It does nothing if the window
// of the attempt is over, as its count is already discarded.
func (t *AuthThrottle) release(ip string, window time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !window.Equal(t.windowEnd) {
		return
	}
	if t.attempts[ip] <= 1 {
		delete(t.attempts, ip)
		return
	}
	t.attempts[ip]--
}

// throttleKey returns the key under which attempts from the address are counted.
// IPv6 addresses are grouped by /64: it is usually the smallest network given to
// one client, which can use any address inside it. IPv4 addresses, and values
// which are not an address, are used as is.
func throttleKey(host string) string {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return host
	}
	return prefix.String()
}

// clientIP derives the client address from which the throttle key is made.
//
// Forwarded headers are only trusted when the immediate socket peer is a private
// or loopback address, i.e. a local reverse proxy or load balancer (Centrifugo is
// commonly deployed behind one). For a direct public client the headers are
// client-controlled and ignored.
//
// Behind such a proxy the last (rightmost) X-Forwarded-For entry is used: it is
// the address the proxy in front of Centrifugo appended for the connection it
// received, while entries further left can come from the client. With several
// proxies in a row this is the address of the previous proxy, so their clients
// share one key - coarse, but not something a client can choose. Proxies must
// append to (or overwrite) X-Forwarded-For rather than pass a client's value on
// unchanged. X-Real-IP is not used. A value which is not an address falls back
// to the peer, so junk cannot inflate map keys or fragment the keyspace.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil || !isInternalIP(peer) {
		return host
	}
	// Peer is a trusted local proxy: use the address it appended.
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return peer.String()
	}
	last := values[len(values)-1]
	if i := strings.LastIndexByte(last, ','); i >= 0 {
		last = last[i+1:]
	}
	if ip := parseForwardedIP(last); ip != nil {
		return ip.String()
	}
	return peer.String()
}

func isInternalIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate()
}

// parseForwardedIP parses one X-Forwarded-For entry: an address, optionally
// with a port ("1.2.3.4:5678", "[2001:db8::1]:443"). It returns nil for
// anything else.
func parseForwardedIP(s string) net.IP {
	s = strings.TrimSpace(s)
	if ip := net.ParseIP(s); ip != nil {
		return ip
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return net.ParseIP(host)
	}
	return nil
}
