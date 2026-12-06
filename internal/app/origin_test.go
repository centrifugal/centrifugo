package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const originTestConfig = `{
	"client": {"token": {"hmac_secret_key": "secret"}, "allowed_origins": ["https://app.example.com"]},
	"http_api": {"key": "api-key"},
	"usage_stats": {"disabled": true}
}`

// connectionEndpoints are the endpoints that accept browser connections and
// must enforce client.allowed_origins.
var connectionEndpoints = []struct {
	flag HandlerFlag
	path string
	// method a cross-site request would use, the only one init accepts.
	method string
	// probeMethod makes the handler answer at once instead of starting a
	// connection, so an allowed origin can be shown to reach it.
	probeMethod string
}{
	{HandlerWebsocket, "/connection/websocket", http.MethodPost, http.MethodPut},
	{HandlerHTTPStream, "/connection/http_stream", http.MethodPost, http.MethodPut},
	{HandlerSSE, "/connection/sse", http.MethodPost, http.MethodPut},
	{HandlerEmulation, "/emulation", http.MethodPost, http.MethodPut},
	{HandlerUniWebsocket, "/connection/uni_websocket", http.MethodPost, http.MethodPut},
	{HandlerUniSSE, "/connection/uni_sse", http.MethodPost, http.MethodPut},
	{HandlerUniHTTPStream, "/connection/uni_http_stream", http.MethodPost, http.MethodPut},
	{HandlerInit, "/connection/init", http.MethodGet, http.MethodGet},
}

func TestConnectionEndpointsEnforceAllowedOrigins(t *testing.T) {
	a, err := newTestApp(t, originTestConfig)
	require.NoError(t, err)

	var flags HandlerFlag
	for _, e := range connectionEndpoints {
		flags |= e.flag
	}
	mux, _, err := a.Mux(flags, nil, nil)
	require.NoError(t, err)

	// A connect followed by a publish, sent as a CORS-simple request.
	const body = "{\"id\":1,\"connect\":{}}\n{\"id\":2,\"publish\":{\"channel\":\"ch\",\"data\":{}}}"

	do := func(method, path string, header map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	for _, e := range connectionEndpoints {
		t.Run(e.path, func(t *testing.T) {
			for _, h := range []map[string]string{
				{"Origin": "https://evil.example.com", "Content-Type": "text/plain"},
				{"Origin": "https://evil.example.com"},
				{"Origin": "null", "Content-Type": "text/plain"},
			} {
				rec := do(e.method, e.path, h)
				require.Equal(t, http.StatusForbidden, rec.Code, "headers: %v", h)
				require.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
			}

			// A cross-site navigation or resource load carries cookies but no Origin.
			rec := do(http.MethodGet, e.path, map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "cross-site"})
			require.Equal(t, http.StatusForbidden, rec.Code)
			rec = do(http.MethodGet, e.path, map[string]string{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Site": "same-site"})
			require.Equal(t, http.StatusForbidden, rec.Code)

			// An allowed origin reaches the transport handler.
			rec = do(e.probeMethod, e.path, map[string]string{"Origin": "https://app.example.com"})
			require.NotEqual(t, http.StatusForbidden, rec.Code)
			require.Equal(t, "https://app.example.com", rec.Header().Get("Access-Control-Allow-Origin"))
		})
	}
}

func TestConnectionEndpointsAllowAnyOrigin(t *testing.T) {
	a, err := newTestApp(t, strings.Replace(originTestConfig, `["https://app.example.com"]`, `["*"]`, 1))
	require.NoError(t, err)
	mux, _, err := a.Mux(HandlerHTTPStream|HandlerUniSSE, nil, nil)
	require.NoError(t, err)

	for _, header := range []map[string]string{
		{"Origin": "https://evil.example.com"},
		{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "cross-site"},
	} {
		for _, path := range []string{"/connection/http_stream", "/connection/uni_sse"} {
			req := httptest.NewRequest(http.MethodPut, path, nil)
			for k, v := range header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			require.NotEqual(t, http.StatusForbidden, rec.Code, "path %s, headers %v", path, header)
		}
	}
}

func TestConnectionEndpointsAllowSameOriginRequests(t *testing.T) {
	// No allowed_origins: only requests without Origin, or marked same-origin
	// by the browser, are accepted.
	a, err := newTestApp(t, strings.Replace(originTestConfig, `, "allowed_origins": ["https://app.example.com"]`, ``, 1))
	require.NoError(t, err)
	var flags HandlerFlag
	for _, e := range connectionEndpoints {
		flags |= e.flag
	}
	mux, _, err := a.Mux(flags, nil, nil)
	require.NoError(t, err)

	for _, e := range connectionEndpoints {
		t.Run(e.path, func(t *testing.T) {
			do := func(header map[string]string) int {
				req := httptest.NewRequest(e.probeMethod, e.path, nil)
				for k, v := range header {
					req.Header.Set(k, v)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				return rec.Code
			}
			// A same-origin POST from a page served by Centrifugo's own origin.
			require.NotEqual(t, http.StatusForbidden, do(map[string]string{
				"Origin": "https://centrifugo.example.com", "Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors",
			}))
			// Without Sec-Fetch-Site (an older browser) the Origin decides.
			require.Equal(t, http.StatusForbidden, do(map[string]string{
				"Origin": "https://centrifugo.example.com",
			}))
			// A sibling subdomain is same-site, not same-origin.
			require.Equal(t, http.StatusForbidden, do(map[string]string{
				"Origin": "https://evil.example.com", "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "cors",
			}))
		})
	}
}

func TestWebsocketHandshakeSameOrigin(t *testing.T) {
	a, err := newTestApp(t, strings.Replace(originTestConfig, `, "allowed_origins": ["https://app.example.com"]`, ``, 1))
	require.NoError(t, err)
	mux, _, err := a.Mux(HandlerWebsocket|HandlerUniWebsocket, nil, nil)
	require.NoError(t, err)

	handshake := func(path string, header map[string]string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, path := range []string{"/connection/websocket", "/connection/uni_websocket"} {
		require.Equal(t, http.StatusForbidden, handshake(path, map[string]string{
			"Origin": "https://centrifugo.example.com",
		}), path)
		// The recorder cannot be hijacked, so a handshake that passes the
		// origin check fails later, with a status other than 403.
		require.NotEqual(t, http.StatusForbidden, handshake(path, map[string]string{
			"Origin": "https://centrifugo.example.com", "Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "websocket",
		}), path)
	}
}
