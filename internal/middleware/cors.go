package middleware

import "net/http"

type OriginCheck func(r *http.Request) bool

// CORS middleware. It rejects requests whose Origin is not allowed, and sets
// CORS headers for allowed ones.
type CORS struct {
	originCheck        OriginCheck
	checkFetchMetadata bool
}

// NewCORS creates CORS middleware. Requests failing originCheck get 403 and
// never reach the wrapped handler: a browser sends CORS-simple requests (such
// as a text/plain POST) without a preflight, so leaving out CORS headers alone
// does not stop the server from processing them.
//
// When checkFetchMetadata is true, requests a browser makes on behalf of
// another site without an Origin header (a navigation, or an img/script/iframe
// load) are rejected too, based on Sec-Fetch-Mode and Sec-Fetch-Site. Real
// clients connect with fetch, EventSource, WebSocket or WebTransport, which a
// browser marks with their own Sec-Fetch-Mode.
func NewCORS(originCheck OriginCheck, checkFetchMetadata bool) *CORS {
	return &CORS{originCheck: originCheck, checkFetchMetadata: checkFetchMetadata}
}

func (c *CORS) Middleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.originCheck(r) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		if c.checkFetchMetadata && isCrossSiteResourceRequest(r) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			header := w.Header()
			header.Set("Access-Control-Allow-Origin", origin)
			if allowHeaders := r.Header.Get("Access-Control-Request-Headers"); allowHeaders != "" && allowHeaders != "null" {
				header.Add("Access-Control-Allow-Headers", allowHeaders)
			}
			header.Set("Access-Control-Allow-Credentials", "true")
		}
		h.ServeHTTP(w, r)
	})
}

// isCrossSiteResourceRequest reports whether a browser made the request for a
// navigation or a no-cors resource load started by a page of another origin.
// Such requests carry no Origin header but do carry the user's cookies.
func isCrossSiteResourceRequest(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Mode") {
	case "navigate", "nested-navigate", "no-cors":
	default:
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-site", "cross-site":
		return true
	default:
		return false
	}
}
