package rawdevice

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/metrics"
	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
)

func newRateLimitServer(t *testing.T, cfg Config) *httptest.Server {
	t.Helper()
	allowAll := func(*http.Request) bool { return true }
	mgr := newManager(cfg)
	handler := newHandler(cfg, mgr, &fakePublisher{}, &fakeSubscriber{}, newUpgrader(allowAll), allowAll)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func getStatus(t *testing.T, url, forwardedFor string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func TestConnectionRateLimitReturns429(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConnectionsPerSecond = 1
	server := newRateLimitServer(t, cfg)

	// The first plain HTTP request passes the limiter and reaches the upgrader.
	require.Equal(t, http.StatusBadRequest, getStatus(t, server.URL, ""))
	// The second attempt within the same second is rejected before upgrading.
	require.Equal(t, http.StatusTooManyRequests, getStatus(t, server.URL, ""))
}

func TestPerIPConnectionRateLimitReturns429(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConnectionsPerIPPerSecond = 1
	cfg.TrustForwardedFor = true
	server := newRateLimitServer(t, cfg)

	require.Equal(t, http.StatusBadRequest, getStatus(t, server.URL, "203.0.113.1"))
	require.Equal(t, http.StatusTooManyRequests, getStatus(t, server.URL, "203.0.113.1, 10.0.0.1"))
	require.Equal(t, http.StatusBadRequest, getStatus(t, server.URL, "203.0.113.2"))
}

func TestClientIPUsesForwardedHeaderOnlyWhenTrusted(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/socket", nil)
	r.RemoteAddr = "10.0.0.9:12345"
	r.Header.Set("X-Forwarded-For", "203.0.113.5, 10.0.0.1")
	require.Equal(t, "10.0.0.9", clientIP(r, false))
	require.Equal(t, "203.0.113.5", clientIP(r, true))
}

func TestPerConnectionMessageRateLimitCloses(t *testing.T) {
	cfg := testConfig()
	cfg.MaxUpstreamMessagesPerSecond = 1
	cfg.MaxUpstreamMessageBurst = 1
	pub := &fakePublisher{}
	c := newFakeConnection(cfg, pub)

	require.True(t, c.handleFrame(websocket.TextMessage, []byte(`{"m":1}`)))
	require.True(t, c.session.stateValue() == sessionStateAuthenticating)
	require.False(t, c.handleFrame(websocket.TextMessage, []byte(`{"m":2}`)))
	require.Equal(t, closeReasonMessageRateLimit, c.closeReason())
	require.Len(t, pub.messages, 1)
}

func TestConfigDerivesMessageBurstOne(t *testing.T) {
	rd := validRawDeviceTypes()
	rd.MaxUpstreamMessagesPerSecond = 5
	rd.MaxUpstreamMessageBurst = 0
	cfg, err := configFromTypes(rd)
	require.NoError(t, err)
	require.Equal(t, 1, cfg.MaxUpstreamMessageBurst)
}

func startClientReader(conn *websocket.Conn) {
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
}

func TestSilentClientIsClosedByPongTimeout(t *testing.T) {
	cfg := testConfig()
	cfg.PingInterval = 20 * time.Millisecond
	cfg.PongTimeout = 80 * time.Millisecond
	cfg.IdleTimeout = time.Hour
	cfg.ReadTimeout = time.Hour
	env := newM2EnvWithConfig(t, cfg)
	conn := env.dial(t)
	conn.SetPingHandler(func([]byte) error { return nil })
	startClientReader(conn)
	id := env.requestAuth(t, conn, []byte(`{"token":"abc"}`), 1)

	waitUntil(t, 2*time.Second, func() bool {
		return env.mgr.get(id) == nil
	}, "expected silent client to be closed by pong timeout")
}

func TestResponsiveClientSurvivesPing(t *testing.T) {
	cfg := testConfig()
	cfg.PingInterval = 20 * time.Millisecond
	cfg.PongTimeout = 150 * time.Millisecond
	cfg.IdleTimeout = time.Hour
	cfg.ReadTimeout = time.Hour
	env := newM2EnvWithConfig(t, cfg)
	conn := env.dial(t)
	startClientReader(conn)
	id := env.requestAuth(t, conn, []byte(`{"token":"abc"}`), 1)

	// Longer than several ping/pong cycles: the default client ping handler
	// responds with pong, so the connection must stay alive.
	time.Sleep(400 * time.Millisecond)
	require.NotNil(t, env.mgr.get(id))
}

func TestPingDisabledSendsNoPing(t *testing.T) {
	env := newM2Env(t) // testConfig has PingInterval 0
	conn := env.dial(t)
	var pings atomic.Int64
	conn.SetPingHandler(func([]byte) error {
		pings.Add(1)
		return nil
	})
	startClientReader(conn)
	id := env.requestAuth(t, conn, []byte(`{"token":"abc"}`), 1)

	time.Sleep(150 * time.Millisecond)
	require.Equal(t, int64(0), pings.Load())
	require.NotNil(t, env.mgr.get(id))
}

func TestShutdownWithActiveConnections(t *testing.T) {
	env := newM2Env(t)
	conn1 := env.dial(t)
	id1 := env.authenticate(t, conn1, "dev1", 1)
	conn2 := env.dial(t)
	id2 := env.authenticate(t, conn2, "dev2", 2)
	baseline := runtime.NumGoroutine()

	env.mgr.closeAll(closeReasonShutdown)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, env.mgr.waitEmpty(ctx))
	require.NoError(t, env.node.Shutdown(context.Background()))

	total, unauthenticated := env.mgr.connectionCounts()
	require.Equal(t, 0, total)
	require.Equal(t, 0, unauthenticated)
	require.Nil(t, env.mgr.get(id1))
	require.Nil(t, env.mgr.get(id2))
	require.Nil(t, env.mgr.deviceConnection("dev1"))
	require.Nil(t, env.mgr.deviceConnection("dev2"))
	require.Equal(t, 0, env.dec.refCount(env.cfg.commandChannel("dev1")))
	require.Equal(t, 0, env.dec.refCount(env.cfg.commandChannel("dev2")))
	require.Equal(t, 0, env.dec.refCount(env.cfg.responseChannel(id1)))
	require.Equal(t, 0, env.dec.refCount(env.cfg.responseChannel(id2)))

	// Both connections must observe the close.
	for _, conn := range []*websocket.Conn{conn1, conn2} {
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
		_, _, err := conn.ReadMessage()
		require.Error(t, err)
	}

	// Goroutines created for the handlers must fall back to the baseline.
	waitUntil(t, 3*time.Second, func() bool {
		return runtime.NumGoroutine() <= baseline+2
	}, "goroutine count did not fall back after shutdown")
}

func TestShutdownAfterNodeClosedIsTolerated(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)
	id := env.authenticate(t, conn, "dev-after-node-close", 1)

	// Simulate lifecycle ordering where the node/broker is closed before the
	// raw device OnStop hook runs; unsubscription must be tolerated.
	require.NoError(t, env.node.Shutdown(context.Background()))
	env.mgr.closeAll(closeReasonShutdown)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, env.mgr.waitEmpty(ctx))
	total, unauthenticated := env.mgr.connectionCounts()
	require.Equal(t, 0, total)
	require.Equal(t, 0, unauthenticated)
	require.Nil(t, env.mgr.get(id))
}

func gatherValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			if metricLabelsEqual(metric.GetLabel(), labels) {
				if metric.Gauge != nil {
					return metric.Gauge.GetValue()
				}
				if metric.Counter != nil {
					return metric.Counter.GetValue()
				}
			}
		}
	}
	t.Fatalf("metric %q with labels %v not found", name, labels)
	return 0
}

func metricLabelsEqual(pairs []*dto.LabelPair, labels map[string]string) bool {
	if len(pairs) != len(labels) {
		return false
	}
	for _, pair := range pairs {
		value, ok := labels[pair.GetName()]
		if !ok || value != pair.GetValue() {
			return false
		}
	}
	return true
}

func TestRawDeviceMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	require.NoError(t, metrics.Init(metrics.Config{Registerer: reg}))

	cfg := testConfig()
	mgr := newManager(cfg)
	require.True(t, mgr.reserve())
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_connections", nil))
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_unauthenticated_connections", nil))

	c := newFakeConnection(cfg, &fakePublisher{})
	c.mgr = mgr
	c.subscriber = &fakeSubscriber{}
	require.True(t, mgr.add(c))
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_connections_total", nil))

	require.True(t, c.session.markAuthenticating())
	mgr.markAuthenticated(c)
	require.Equal(t, 0.0, gatherValue(t, reg, "centrifugo_raw_device_unauthenticated_connections", nil))

	// Successful authentication increments auth_total{result=success} and the
	// command subscription gauge; cleanup releases the latter.
	c2 := newFakeConnection(cfg, &fakePublisher{})
	c2.id = "cid2"
	c2.session = newSession("cid2")
	c2.mgr = mgr
	c2.subscriber = &fakeSubscriber{}
	require.True(t, mgr.reserve())
	require.True(t, mgr.add(c2))
	require.True(t, c2.session.markAuthenticating())
	success := true
	env := Envelope{ConnectionID: "cid2", Success: &success, DeviceID: "dev1", MessageType: websocket.TextMessage, Payload: []byte(`{"ok":true}`)}
	c2.handleAuthResponse(env)
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_auth_total", map[string]string{"result": "success"}))
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_command_subscriptions", nil))
	c2.releaseCommandSubscription()
	require.Equal(t, 0.0, gatherValue(t, reg, "centrifugo_raw_device_command_subscriptions", nil))

	// Failure and invalid outcomes.
	c3 := newFakeConnection(cfg, &fakePublisher{})
	c3.id = "cid3"
	c3.session = newSession("cid3")
	c3.mgr = mgr
	c3.subscriber = &fakeSubscriber{}
	require.True(t, mgr.reserve())
	require.True(t, mgr.add(c3))
	require.True(t, c3.session.markAuthenticating())
	failure := false
	c3.handleAuthResponse(Envelope{ConnectionID: "cid3", Success: &failure, MessageType: websocket.TextMessage, Payload: []byte(`{"error":true}`)})
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_auth_total", map[string]string{"result": "failure"}))

	c4 := newFakeConnection(cfg, &fakePublisher{})
	c4.id = "cid4"
	c4.session = newSession("cid4")
	c4.mgr = mgr
	c4.subscriber = &fakeSubscriber{}
	require.True(t, mgr.reserve())
	require.True(t, mgr.add(c4))
	require.True(t, c4.session.markAuthenticating())
	c4.handleAuthResponse(Envelope{ConnectionID: "cid4"})
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_auth_total", map[string]string{"result": "invalid"}))

	// Auth timeout outcome.
	timeoutCfg := cfg
	timeoutCfg.AuthTimeout = 20 * time.Millisecond
	timeoutCfg.IdleTimeout = time.Hour
	c5 := newFakeConnection(timeoutCfg, &fakePublisher{})
	c5.mgr = mgr
	c5.startTimers()
	select {
	case <-c5.closeCh:
	case <-time.After(time.Second):
		t.Fatal("expected auth timeout")
	}
	c5.stopTimers()
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_auth_total", map[string]string{"result": "timeout"}))

	// Upstream message counter.
	c6 := newFakeConnection(cfg, &fakePublisher{})
	c6.mgr = mgr
	require.True(t, c6.handleFrame(websocket.TextMessage, []byte(`{"event":true}`)))
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_messages_total", map[string]string{"direction": "upstream"}))

	// Slow consumer and dropped reason counters.
	slowCfg := cfg
	slowCfg.WriteQueueSize = 1
	slow := newFakeConnection(slowCfg, &fakePublisher{})
	slow.enqueue([]byte("one"))
	slow.enqueue([]byte("two"))
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_slow_consumer_closed_total", nil))
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_dropped_total", map[string]string{"reason": "write_queue_full"}))
}

func TestRawDeviceMetricsIntegration(t *testing.T) {
	reg := prometheus.NewRegistry()
	require.NoError(t, metrics.Init(metrics.Config{Registerer: reg}))
	env := newM2Env(t)
	conn := env.dial(t)
	env.authenticate(t, conn, "metrics-dev", 1)

	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_connections", nil))
	require.Equal(t, 0.0, gatherValue(t, reg, "centrifugo_raw_device_unauthenticated_connections", nil))
	require.Equal(t, 1.0, gatherValue(t, reg, "centrifugo_raw_device_connections_total", nil))
	require.GreaterOrEqual(t, gatherValue(t, reg, "centrifugo_raw_device_messages_total", map[string]string{"direction": "downstream"}), 1.0)
	require.GreaterOrEqual(t, gatherValue(t, reg, "centrifugo_raw_device_command_subscriptions", nil), 1.0)

	// Closing the connection releases the command subscription and drops the
	// current connection gauges.
	env.mgr.closeAll(closeReasonShutdown)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, env.mgr.waitEmpty(ctx))
	require.Equal(t, 0.0, gatherValue(t, reg, "centrifugo_raw_device_connections", nil))
	require.Equal(t, 0.0, gatherValue(t, reg, "centrifugo_raw_device_command_subscriptions", nil))
}

func TestMetricsAreNilSafe(t *testing.T) {
	// raw device unit tests may run without metrics.Init.
	oldConn := metrics.RawDeviceConnections
	oldUnauth := metrics.RawDeviceUnauthenticatedConnections
	oldTotal := metrics.RawDeviceConnectionsTotal
	oldAuth := metrics.RawDeviceAuthTotal
	oldMessages := metrics.RawDeviceMessagesTotal
	oldDropped := metrics.RawDeviceDroppedTotal
	oldSlow := metrics.RawDeviceSlowConsumerClosedTotal
	oldSubs := metrics.RawDeviceCommandSubscriptions
	metrics.RawDeviceConnections = nil
	metrics.RawDeviceUnauthenticatedConnections = nil
	metrics.RawDeviceConnectionsTotal = nil
	metrics.RawDeviceAuthTotal = nil
	metrics.RawDeviceMessagesTotal = nil
	metrics.RawDeviceDroppedTotal = nil
	metrics.RawDeviceSlowConsumerClosedTotal = nil
	metrics.RawDeviceCommandSubscriptions = nil
	defer func() {
		metrics.RawDeviceConnections = oldConn
		metrics.RawDeviceUnauthenticatedConnections = oldUnauth
		metrics.RawDeviceConnectionsTotal = oldTotal
		metrics.RawDeviceAuthTotal = oldAuth
		metrics.RawDeviceMessagesTotal = oldMessages
		metrics.RawDeviceDroppedTotal = oldDropped
		metrics.RawDeviceSlowConsumerClosedTotal = oldSlow
		metrics.RawDeviceCommandSubscriptions = oldSubs
	}()

	cfg := testConfig()
	cfg.WriteQueueSize = 1
	mgr := newManager(cfg)
	require.True(t, mgr.reserve())
	c := newFakeConnection(cfg, &fakePublisher{})
	c.mgr = mgr
	c.subscriber = &fakeSubscriber{}
	require.True(t, mgr.add(c))
	c.enqueue([]byte("one"))
	c.enqueue([]byte("two"))
	require.True(t, c.session.markAuthenticating())
	mgr.markAuthenticated(c)
	require.NoError(t, c.subscribeCommandChannel("$device:dev1:cmd"))
	c.releaseCommandSubscription()
	mgr.remove(c)
	metricsAuthResult("success")
	metricsMessage("upstream")
	metricsDropped("test")
	metricsSlowConsumerClosed()
}

func TestLogsDoNotContainPayload(t *testing.T) {
	var buf bytes.Buffer
	oldLogger := log.Logger
	oldLevel := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.DebugLevel)
	log.Logger = zerolog.New(&buf)
	defer func() {
		log.Logger = oldLogger
		zerolog.SetGlobalLevel(oldLevel)
	}()

	const secret = "SUPER-SECRET-TOKEN-42"
	cfg := testConfig()
	pub := &fakePublisher{}
	c := newFakeConnection(cfg, pub)
	c.mgr = newManager(cfg)
	c.subscriber = &fakeSubscriber{}
	require.True(t, c.mgr.add(c))
	require.True(t, c.handleFrame(websocket.TextMessage, []byte(`{"token":"`+secret+`"}`)))

	success := true
	c.handleAuthResponse(Envelope{
		ConnectionID: "cid",
		Success:      &success,
		DeviceID:     "dev1",
		MessageType:  websocket.TextMessage,
		Payload:      []byte(`{"auth":"` + secret + `"}`),
	})
	require.NotContains(t, buf.String(), secret)
}
