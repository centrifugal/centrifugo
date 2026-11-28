package rawdevice

import (
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// handler is the HTTP handler of the raw device endpoint.
type handler struct {
	cfg         Config
	mgr         *manager
	publisher   publisher
	subscriber  subscriber
	upgrader    *websocket.Upgrader
	checkOrigin func(*http.Request) bool

	connectionLimiter *tokenBucket
	ipLimiter         *ipRateLimiter
}

func newHandler(cfg Config, mgr *manager, pub publisher, sub subscriber, upgrader *websocket.Upgrader, checkOrigin func(*http.Request) bool) *handler {
	return &handler{
		cfg:               cfg,
		mgr:               mgr,
		publisher:         pub,
		subscriber:        sub,
		upgrader:          upgrader,
		checkOrigin:       checkOrigin,
		connectionLimiter: newTokenBucket(cfg.MaxConnectionsPerSecond, cfg.MaxConnectionsPerSecond, time.Now()),
		ipLimiter:         newIPRateLimiter(cfg.MaxConnectionsPerIPPerSecond),
	}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.checkOrigin(r) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	now := time.Now()
	if !h.connectionLimiter.Allow(now) {
		metricsDropped("connection_rate_limit")
		log.Warn().Str("remote_addr", r.RemoteAddr).Msg("raw device connection rate limit exceeded")
		http.Error(w, "too many connection attempts", http.StatusTooManyRequests)
		return
	}
	ip := clientIP(r, h.cfg.TrustForwardedFor)
	if !h.ipLimiter.Allow(ip, now) {
		metricsDropped("connection_rate_limit_ip")
		log.Warn().Str("remote_addr", r.RemoteAddr).Str("client_ip", ip).Msg("raw device per-IP connection rate limit exceeded")
		http.Error(w, "too many connection attempts", http.StatusTooManyRequests)
		return
	}
	if !h.mgr.reserve() {
		metricsDropped("connection_limit")
		http.Error(w, "connection limit reached", http.StatusServiceUnavailable)
		return
	}
	id, err := uuid.NewRandom()
	if err != nil {
		h.mgr.release()
		log.Error().Err(err).Msg("error generating raw device connection id")
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	connectionID := id.String()
	responseChannel := h.cfg.responseChannel(connectionID)

	// Subscribe before upgrading so a broker error can still be reported with
	// an HTTP status. The manager is not registered yet, so publications in
	// this short window are dropped by Dispatch.
	if err := h.subscriber.Subscribe(responseChannel); err != nil {
		h.mgr.release()
		log.Error().Err(err).Str("connection_id", connectionID).Msg("error subscribing raw device response channel")
		http.Error(w, "subscription error", http.StatusInternalServerError)
		return
	}

	wsConn, _, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		h.mgr.release()
		_ = h.subscriber.Unsubscribe(responseChannel)
		return
	}

	conn := newConnection(connectionID, wsConn, h.cfg, h.mgr, h.publisher, h.subscriber)
	if !h.mgr.add(conn) {
		h.mgr.release()
		_ = h.subscriber.Unsubscribe(responseChannel)
		_ = wsConn.Close()
		return
	}
	conn.run()
}

// clientIP returns the address used for per-IP connection rate limiting. The
// forwarded header is only trusted when explicitly configured because clients
// can spoof it.
func clientIP(r *http.Request, trustForwardedFor bool) string {
	if trustForwardedFor {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if idx := strings.IndexByte(xff, ','); idx >= 0 {
				xff = xff[:idx]
			}
			if xff = strings.TrimSpace(xff); xff != "" {
				return xff
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
