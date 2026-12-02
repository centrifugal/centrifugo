package app

import (
	"net/http"
	"sync"

	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/origin"

	"github.com/rs/zerolog/log"
)

var warnAllowedOriginsOnce sync.Once

// getCheckOrigin returns the origin check of connection endpoints. An error
// is logged before it is returned.
//
// A request the browser marks as same-origin with Sec-Fetch-Site is always
// allowed: the browser sets that header and page scripts cannot change it, so
// it cannot come from a page of another origin. This lets a page served from
// the same origin as Centrifugo connect without listing that origin in
// allowed_origins, even with a POST, for which browsers send Origin too.
func getCheckOrigin(cfg config.Config) (func(r *http.Request) bool, error) {
	check, err := getAllowedOriginsCheck(cfg)
	if err != nil {
		return nil, err
	}
	return func(r *http.Request) bool {
		if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
			return true
		}
		return check(r)
	}, nil
}

// getAllowedOriginsCheck returns the check of the request Origin against
// client.allowed_origins.
func getAllowedOriginsCheck(cfg config.Config) (func(r *http.Request) bool, error) {
	allowedOrigins := cfg.Client.AllowedOrigins
	if len(allowedOrigins) == 0 {
		return func(r *http.Request) bool {
			// Only allow connections without Origin in this case.
			originHeader := r.Header.Get("Origin")
			if originHeader == "" {
				return true
			}
			log.Info().Str("origin", originHeader).Msg("request Origin is not authorized due to empty allowed_origins")
			return false
		}, nil
	}
	originChecker, err := origin.NewPatternChecker(allowedOrigins)
	if err != nil {
		return nil, logFatal(err, "error creating origin checker")
	}
	if allowsAnyOrigin(cfg) {
		// Fast path for *.
		warnAllowedOriginsOnce.Do(func() {
			log.Warn().Msg(`client.allowed_origins is set to "*": browser connections are accepted from any website. ` +
				`If connections are authenticated with cookies (for example, the connect proxy forwards the Cookie header), ` +
				`any website can connect on behalf of a logged-in user and act as them. ` +
				`Set the exact origins of your application instead.`)
		})
		return func(r *http.Request) bool {
			return true
		}, nil
	}
	return func(r *http.Request) bool {
		ok := originChecker.Check(r)
		if !ok {
			log.Info().Str("origin", r.Header.Get("Origin")).Strs("allowed_origins", allowedOrigins).Msg("request Origin is not authorized")
			return false
		}
		return true
	}, nil
}

// allowsAnyOrigin reports whether allowed_origins is set to "*".
func allowsAnyOrigin(cfg config.Config) bool {
	allowedOrigins := cfg.Client.AllowedOrigins
	return len(allowedOrigins) == 1 && allowedOrigins[0] == "*"
}
