package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func allowOrigin(allowed string) OriginCheck {
	return func(r *http.Request) bool {
		o := r.Header.Get("Origin")
		return o == "" || o == allowed
	}
}

func TestCORS(t *testing.T) {
	t.Parallel()
	const allowed = "https://app.example.com"

	testCases := []struct {
		name               string
		method             string
		header             map[string]string
		checkFetchMetadata bool
		wantStatus         int
		wantACAO           string
	}{
		{
			name:       "allowed_origin",
			method:     http.MethodPost,
			header:     map[string]string{"Origin": allowed},
			wantStatus: http.StatusOK,
			wantACAO:   allowed,
		},
		{
			name:       "disallowed_origin_text_plain_post",
			method:     http.MethodPost,
			header:     map[string]string{"Origin": "https://evil.example.com", "Content-Type": "text/plain"},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "disallowed_origin_post_without_content_type",
			method:     http.MethodPost,
			header:     map[string]string{"Origin": "https://evil.example.com"},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "null_origin",
			method:     http.MethodPost,
			header:     map[string]string{"Origin": "null"},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "disallowed_origin_preflight",
			method:     http.MethodOptions,
			header:     map[string]string{"Origin": "https://evil.example.com"},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "allowed_origin_preflight",
			method:     http.MethodOptions,
			header:     map[string]string{"Origin": allowed, "Access-Control-Request-Headers": "content-type"},
			wantStatus: http.StatusOK,
			wantACAO:   allowed,
		},
		{
			name:       "no_origin",
			method:     http.MethodPost,
			wantStatus: http.StatusOK,
		},
		{
			name:               "cross_site_navigation",
			method:             http.MethodGet,
			header:             map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "cross-site"},
			checkFetchMetadata: true,
			wantStatus:         http.StatusForbidden,
		},
		{
			name:               "same_site_no_cors_load",
			method:             http.MethodGet,
			header:             map[string]string{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Site": "same-site"},
			checkFetchMetadata: true,
			wantStatus:         http.StatusForbidden,
		},
		{
			name:               "cross_site_navigation_fetch_metadata_off",
			method:             http.MethodGet,
			header:             map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "cross-site"},
			checkFetchMetadata: false,
			wantStatus:         http.StatusOK,
		},
		{
			name:               "typed_url_navigation",
			method:             http.MethodGet,
			header:             map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "none"},
			checkFetchMetadata: true,
			wantStatus:         http.StatusOK,
		},
		{
			name:               "same_origin_navigation",
			method:             http.MethodGet,
			header:             map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "same-origin"},
			checkFetchMetadata: true,
			wantStatus:         http.StatusOK,
		},
		{
			name:               "same_origin_event_source",
			method:             http.MethodGet,
			header:             map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Site": "same-origin"},
			checkFetchMetadata: true,
			wantStatus:         http.StatusOK,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reached bool
			h := NewCORS(allowOrigin(allowed), tc.checkFetchMetadata).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
			}))
			req := httptest.NewRequest(tc.method, "/connection/http_stream", strings.NewReader(`{"id":1,"connect":{}}`))
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Equal(t, tc.wantStatus != http.StatusForbidden, reached)
			require.Equal(t, tc.wantACAO, rec.Header().Get("Access-Control-Allow-Origin"))
		})
	}
}
