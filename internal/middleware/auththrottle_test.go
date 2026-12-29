package middleware

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// goodPassword is accepted by the test handler; anything else returns 400.
const goodPassword = "correct"

func throttleTestHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pw") == goodPassword {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "bad", http.StatusBadRequest)
	})
}

func doReq(h http.Handler, ip, pw string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/auth?pw="+pw, nil)
	r.RemoteAddr = "10.0.0.1:12345" // trusted local proxy peer, so X-Forwarded-For is honored.
	r.Header.Set("X-Forwarded-For", ip)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAuthThrottle_LimitsFailuresPerIP(t *testing.T) {
	h := NewAuthThrottle(3, time.Minute, nil).Middleware(throttleTestHandler())

	// First 3 wrong attempts from an IP reach the handler and return its status.
	for i := 0; i < 3; i++ {
		require.Equal(t, http.StatusBadRequest, doReq(h, "1.1.1.1", "wrong").Code, "attempt %d", i)
	}
	// The 4th is rejected before the handler runs, with a Retry-After hint.
	resp := doReq(h, "1.1.1.1", "wrong")
	require.Equal(t, http.StatusTooManyRequests, resp.Code)
	require.Equal(t, strconv.Itoa(60), resp.Header().Get("Retry-After"))

	// Even a correct password from the throttled IP is rejected with 429, so the
	// response does not reveal that the credentials were valid.
	require.Equal(t, http.StatusTooManyRequests, doReq(h, "1.1.1.1", goodPassword).Code)
}

func TestAuthThrottle_DoesNotBlockOtherIPsOrSuccess(t *testing.T) {
	h := NewAuthThrottle(3, time.Minute, nil).Middleware(throttleTestHandler())

	// Exhaust the limit for the attacker's IP.
	for i := 0; i < 5; i++ {
		_ = doReq(h, "9.9.9.9", "wrong")
	}
	require.Equal(t, http.StatusTooManyRequests, doReq(h, "9.9.9.9", "wrong").Code)

	// A legitimate admin on a different IP still logs in while the attack runs.
	require.Equal(t, http.StatusOK, doReq(h, "2.2.2.2", goodPassword).Code)

	// Success never accrues against the limit: many valid logins stay allowed.
	for i := 0; i < 20; i++ {
		require.Equal(t, http.StatusOK, doReq(h, "3.3.3.3", goodPassword).Code, "login %d", i)
	}
}

func TestAuthThrottle_PublicPeerCannotSpoofHeader(t *testing.T) {
	h := NewAuthThrottle(3, time.Minute, nil).Middleware(throttleTestHandler())
	// A direct public client rotating X-Forwarded-For cannot evade the limit: the
	// header is untrusted (peer is not a local proxy), so every attempt keys on the
	// real socket peer and the IP is throttled after the limit regardless of it.
	req := func(spoofedIP string) int {
		r := httptest.NewRequest(http.MethodPost, "/auth?pw=wrong", nil)
		r.RemoteAddr = "203.0.113.5:9999" // public peer.
		r.Header.Set("X-Forwarded-For", spoofedIP)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	require.Equal(t, http.StatusBadRequest, req("1.1.1.1"))
	require.Equal(t, http.StatusBadRequest, req("2.2.2.2"))
	require.Equal(t, http.StatusBadRequest, req("3.3.3.3"))
	require.Equal(t, http.StatusTooManyRequests, req("4.4.4.4"))
}

func TestAuthThrottle_ClientEntriesBehindProxy(t *testing.T) {
	h := NewAuthThrottle(3, time.Minute, nil).Middleware(throttleTestHandler())
	// Behind a local proxy which appends the address it saw, entries a client
	// puts into X-Forwarded-For itself don't change the key: attempts are
	// counted under the address the proxy appended.
	req := func(clientEntry string) int {
		r := httptest.NewRequest(http.MethodPost, "/auth?pw=wrong", nil)
		r.RemoteAddr = "10.0.0.1:12345" // local proxy.
		r.Header.Set("X-Forwarded-For", clientEntry+", 203.0.113.5")
		r.Header.Set("X-Real-IP", clientEntry)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	require.Equal(t, http.StatusBadRequest, req("1.1.1.1"))
	require.Equal(t, http.StatusBadRequest, req("2.2.2.2"))
	require.Equal(t, http.StatusBadRequest, req("3.3.3.3"))
	require.Equal(t, http.StatusTooManyRequests, req("4.4.4.4"))
}

func TestAuthThrottle_WindowReset(t *testing.T) {
	h := NewAuthThrottle(2, 50*time.Millisecond, nil).Middleware(throttleTestHandler())

	require.Equal(t, http.StatusBadRequest, doReq(h, "1.2.3.4", "wrong").Code)
	require.Equal(t, http.StatusBadRequest, doReq(h, "1.2.3.4", "wrong").Code)
	require.Equal(t, http.StatusTooManyRequests, doReq(h, "1.2.3.4", "wrong").Code)

	// After the window elapses the count resets and the IP may try again.
	time.Sleep(70 * time.Millisecond)
	require.Equal(t, http.StatusBadRequest, doReq(h, "1.2.3.4", "wrong").Code)
}

func TestAuthThrottle_ConcurrentRequests(t *testing.T) {
	const limit = 3
	started := make(chan struct{}, limit)
	proceed := make(chan struct{})
	h := NewAuthThrottle(limit, time.Minute, nil).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pw") == "slow" {
			started <- struct{}{}
			<-proceed
			return // success.
		}
		throttleTestHandler().ServeHTTP(w, r)
	}))

	// Requests which are still in the handler take all the attempts of the IP.
	codes := make(chan int, limit)
	for i := 0; i < limit; i++ {
		go func() { codes <- doReq(h, "1.1.1.1", "slow").Code }()
	}
	for i := 0; i < limit; i++ {
		<-started
	}
	got := doReq(h, "1.1.1.1", "wrong").Code
	gotOther := doReq(h, "2.2.2.2", goodPassword).Code
	close(proceed)
	for i := 0; i < limit; i++ {
		require.Equal(t, http.StatusOK, <-codes)
	}
	require.Equal(t, http.StatusTooManyRequests, got)
	require.Equal(t, http.StatusOK, gotOther)

	// They succeeded, so all the attempts are available again.
	for i := 0; i < limit; i++ {
		require.Equal(t, http.StatusBadRequest, doReq(h, "1.1.1.1", "wrong").Code)
	}
	require.Equal(t, http.StatusTooManyRequests, doReq(h, "1.1.1.1", "wrong").Code)
}

func TestAuthThrottle_ReleaseAfterWindowRollover(t *testing.T) {
	tr := NewAuthThrottle(2, time.Minute, nil)
	oldWindow, ok := tr.acquire("1.1.1.1")
	require.True(t, ok)

	tr.mu.Lock()
	tr.windowEnd = time.Now().Add(-time.Second) // the window is over.
	tr.mu.Unlock()
	_, ok = tr.acquire("1.1.1.1")
	require.True(t, ok)

	// An attempt of the previous window does not reduce the count of this one.
	tr.release("1.1.1.1", oldWindow)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	require.Equal(t, 1, tr.attempts["1.1.1.1"])
}

func TestAuthThrottle_MapBounded(t *testing.T) {
	tr := NewAuthThrottle(2, time.Minute, nil)
	// Track an IP, then flood the map with unique addresses past its capacity.
	_, ok := tr.acquire("10.0.0.1")
	require.True(t, ok)
	for i := 0; i < authThrottleMapCap+100; i++ {
		tr.acquire("10.9." + strconv.Itoa(i/256) + "." + strconv.Itoa(i%256))
	}
	// The already-tracked IP keeps counting even though the map is now full.
	_, ok = tr.acquire("10.0.0.1")
	require.True(t, ok)
	_, ok = tr.acquire("10.0.0.1")
	require.False(t, ok)

	tr.mu.Lock()
	size := len(tr.attempts)
	pretrackedCount := tr.attempts["10.0.0.1"]
	tr.mu.Unlock()
	require.LessOrEqual(t, size, authThrottleMapCap, "map must stay bounded")
	require.Equal(t, 2, pretrackedCount, "already-tracked IP keeps counting")
}

func TestAuthThrottle_IPv6Network(t *testing.T) {
	h := NewAuthThrottle(3, time.Minute, nil).Middleware(throttleTestHandler())
	req := func(remote string) int {
		r := httptest.NewRequest(http.MethodPost, "/auth?pw=wrong", nil)
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	// Changing the address inside one /64 does not evade the limit.
	require.Equal(t, http.StatusBadRequest, req("[2001:db8:0:1::1]:1"))
	require.Equal(t, http.StatusBadRequest, req("[2001:db8:0:1::2]:1"))
	require.Equal(t, http.StatusBadRequest, req("[2001:db8:0:1:ffff::3]:1"))
	require.Equal(t, http.StatusTooManyRequests, req("[2001:db8:0:1:aaaa::4]:1"))
	// The same when the address comes from a local proxy.
	require.Equal(t, http.StatusTooManyRequests, doReq(h, "2001:db8:0:1::5", "wrong").Code)
	// Another /64 is counted separately.
	require.Equal(t, http.StatusBadRequest, req("[2001:db8:0:2::1]:1"))
}

func TestThrottleKey(t *testing.T) {
	require.Equal(t, "1.2.3.4", throttleKey("1.2.3.4"))
	require.Equal(t, "1.2.3.4", throttleKey("::ffff:1.2.3.4"))
	require.Equal(t, "2001:db8:0:1::/64", throttleKey("2001:db8:0:1:2:3:4:5"))
	require.Equal(t, "fe80::/64", throttleKey("fe80::1%eth0"))
	require.Equal(t, "raw-addr", throttleKey("raw-addr"))
}

func TestClientIP(t *testing.T) {
	newReq := func(remote string, xff ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = remote
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}

	// Trusted local proxy peer (private / loopback): the address the proxy
	// appended (rightmost entry) is used.
	require.Equal(t, "1.1.1.1", clientIP(newReq("10.0.0.9:1", "1.1.1.1")))
	require.Equal(t, "8.8.8.8", clientIP(newReq("127.0.0.1:1", "8.8.8.8")))

	// Entries left of it can come from the client and are not used.
	require.Equal(t, "2.2.2.2", clientIP(newReq("10.0.0.9:1", "1.1.1.1, 2.2.2.2")))
	require.Equal(t, "2.2.2.2", clientIP(newReq("10.0.0.9:1", "1.1.1.1", "2.2.2.2")))
	// Even when the appended address is private (a client on the private
	// network, an SNAT hop, a previous proxy): no further entries are used.
	require.Equal(t, "10.5.5.5", clientIP(newReq("10.0.0.9:1", "8.8.8.8, 10.5.5.5")))
	require.Equal(t, "10.0.0.2", clientIP(newReq("10.0.0.9:1", "1.1.1.1, 2.2.2.2, 10.0.0.2")))
	// No header: the proxy itself.
	require.Equal(t, "10.0.0.9", clientIP(newReq("10.0.0.9:1")))

	// Ports and IPv6 are understood, addresses canonicalized.
	require.Equal(t, "2.2.2.2", clientIP(newReq("10.0.0.9:1", "2.2.2.2:4567")))
	require.Equal(t, "2001:db8::1", clientIP(newReq("[::1]:1", "[2001:DB8::1]:443")))
	require.Equal(t, "2.2.2.2", clientIP(newReq("10.0.0.9:1", "::ffff:2.2.2.2")))

	// A value which is not an address falls back to the peer, so junk cannot
	// inflate map keys or fragment the keyspace.
	require.Equal(t, "10.0.0.9", clientIP(newReq("10.0.0.9:1", "not-an-ip")))
	require.Equal(t, "10.0.0.9", clientIP(newReq("10.0.0.9:1", "1.1.1.1, "+strings.Repeat("x", 5000))))

	// X-Real-IP is not used.
	r := newReq("10.0.0.9:1", "2.2.2.2")
	r.Header.Set("X-Real-IP", "5.5.5.5")
	require.Equal(t, "2.2.2.2", clientIP(r))

	// Direct public peer: forwarded headers are client-controlled, so ignored.
	require.Equal(t, "9.9.9.9", clientIP(newReq("9.9.9.9:12345")))
	require.Equal(t, "9.9.9.9", clientIP(newReq("9.9.9.9:12345", "1.2.3.4")))

	require.Equal(t, "raw-addr", clientIP(newReq("raw-addr")))
}
