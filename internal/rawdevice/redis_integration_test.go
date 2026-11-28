//go:build integration

package rawdevice

// These tests use a real Redis and two real centrifuge nodes in one process:
//
//	Node A: raw device endpoint + broker decorator + raw manager.
//	Node B: the node the PHP backend would live on, only a decorator with an
//	        observation sink (no raw endpoint) unless a test says otherwise.
//
// Redis PUB/SUB is an at-most-once transport: a publication may be lost (for
// example when nobody is subscribed yet or a connection breaks). The tests
// never retry a publish or replay history to hide a loss; every wait is bounded
// and a missing publication fails the test instead of being masked.

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/google/uuid"
	"github.com/redis/rueidis"
	"github.com/stretchr/testify/require"
)

// redisNodeSink records all publications a node receives and, when it is the
// node holding raw devices, forwards them to the raw manager.
type redisNodeSink struct {
	mu           sync.Mutex
	publications []publishedMessage
	mgr          *manager
}

func (s *redisNodeSink) Dispatch(channel string, data []byte) {
	s.mu.Lock()
	s.publications = append(s.publications, publishedMessage{channel: channel, data: append([]byte(nil), data...)})
	s.mu.Unlock()
	if s.mgr != nil {
		s.mgr.Dispatch(channel, data)
	}
}

func (s *redisNodeSink) publicationsOn(channel string) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result [][]byte
	for _, p := range s.publications {
		if p.channel == channel {
			result = append(result, append([]byte(nil), p.data...))
		}
	}
	return result
}

func (s *redisNodeSink) waitForChannelCount(t *testing.T, channel string, n int, timeout time.Duration) []byte {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		var matches [][]byte
		for _, p := range s.publications {
			if p.channel == channel {
				matches = append(matches, append([]byte(nil), p.data...))
			}
		}
		s.mu.Unlock()
		if len(matches) >= n {
			return matches[n-1]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("did not observe %d publications on channel %q", n, channel)
	return nil
}

// redisNodeEnv is one centrifuge node backed by its own Redis shard/broker.
type redisNodeEnv struct {
	cfg    Config
	node   *centrifuge.Node
	shard  *centrifuge.RedisShard
	broker *centrifuge.RedisBroker
	dec    *brokerDecorator
	sink   *redisNodeSink
	mgr    *manager
	server *httptest.Server
	wsURL  string

	closeOnce sync.Once
}

// newRedisNodeEnv starts a node against the shared Redis prefix. withRaw also
// installs the raw device manager, broker sink dispatch and an HTTP endpoint so
// devices can connect to this node.
func newRedisNodeEnv(t *testing.T, redisAddr, prefix, name string, cfg Config, withRaw bool) *redisNodeEnv {
	t.Helper()

	node, err := centrifuge.New(centrifuge.Config{Name: name})
	require.NoError(t, err)
	shard, err := centrifuge.NewRedisShard(node, centrifuge.RedisShardConfig{Address: redisAddr})
	require.NoError(t, err)
	redisBroker, err := centrifuge.NewRedisBroker(node, centrifuge.RedisBrokerConfig{
		Prefix: prefix,
		Shards: []*centrifuge.RedisShard{shard},
	})
	if err != nil {
		shard.Close()
		require.NoError(t, err)
	}

	env := &redisNodeEnv{
		cfg:    cfg,
		node:   node,
		shard:  shard,
		broker: redisBroker,
	}
	if withRaw {
		env.mgr = newManager(cfg)
		env.sink = &redisNodeSink{mgr: env.mgr}
	} else {
		env.sink = &redisNodeSink{}
	}
	env.dec = newBrokerDecorator(redisBroker, env.sink)
	node.SetBroker(env.dec)
	require.NoError(t, node.Run())

	if withRaw {
		allowAll := func(*http.Request) bool { return true }
		h := newHandler(cfg, env.mgr, node, env.dec, newUpgrader(allowAll), allowAll)
		env.server = httptest.NewServer(h)
		env.wsURL = "ws" + strings.TrimPrefix(env.server.URL, "http") + cfg.Path
	}
	t.Cleanup(env.close)
	return env
}

// close mirrors the app shutdown order: devices first, then the HTTP server,
// then the node (which closes the decorator and the Redis broker), then the
// Redis shard.
func (e *redisNodeEnv) close() {
	e.closeOnce.Do(func() {
		if e.mgr != nil {
			e.mgr.closeAll(closeReasonShutdown)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = e.mgr.waitEmpty(ctx)
			cancel()
		}
		if e.server != nil {
			e.server.Close()
		}
		_ = e.node.Shutdown(context.Background())
		e.shard.Close()
	})
}

func (e *redisNodeEnv) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	conn, _, _, err := (&websocket.Dialer{}).Dial(e.wsURL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func redisTestAddress(t *testing.T) string {
	t.Helper()
	addr := os.Getenv("CENTRIFUGO_REDIS_TEST_ADDR")
	if addr == "" {
		addr = "127.0.0.1:6379"
	}
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Skipf("Redis is not reachable at %s: %v\n"+
			"start Redis with: redis-server --port 6379 (or docker run --rm -p 6379:6379 redis:7)\n"+
			"or set CENTRIFUGO_REDIS_TEST_ADDR to a running instance", addr, err)
	}
	_ = conn.Close()
	return addr
}

func logRedisServerInfo(t *testing.T, addr string) {
	t.Helper()
	client, err := rueidis.NewClient(rueidis.ClientOption{InitAddress: []string{addr}})
	if err != nil {
		t.Logf("could not create Redis client for version info: %v", err)
		return
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	info, err := client.Do(ctx, client.B().Info().Section("server").Build()).ToString()
	if err != nil {
		t.Logf("could not read Redis INFO from %s: %v", addr, err)
		return
	}
	for _, line := range strings.Split(info, "\r\n") {
		if strings.HasPrefix(line, "redis_version:") || strings.HasPrefix(line, "redis_mode:") {
			t.Logf("Redis %s at %s", line, addr)
		}
	}
}

func redisTestPrefix() string {
	return "rawdev-m3-" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

// observeAuthRequest sends the first device message and returns the connection
// id and envelope observed by the given sink (the PHP side subscription).
func observeAuthRequest(t *testing.T, sink *redisNodeSink, cfg Config, conn *websocket.Conn, payload []byte, nth int) (string, Envelope) {
	t.Helper()
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, payload))
	data := sink.waitForChannelCount(t, cfg.AuthChannel, nth, 3*time.Second)
	env, err := decodeEnvelope(data)
	require.NoError(t, err)
	require.Equal(t, string(payload), string(env.Payload))
	require.Equal(t, websocket.TextMessage, env.MessageType)
	require.NotEmpty(t, env.ConnectionID)
	return env.ConnectionID, env
}

// waitForAuthEnvelopeExcept waits for an auth envelope whose connection id is
// not exclude. It is used when two devices authenticate around the same time
// and Redis delivers their publications in an unspecified order.
func waitForAuthEnvelopeExcept(t *testing.T, sink *redisNodeSink, cfg Config, exclude string, timeout time.Duration) Envelope {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, data := range sink.publicationsOn(cfg.AuthChannel) {
			env, err := decodeEnvelope(data)
			if err != nil || env.ConnectionID == exclude {
				continue
			}
			return env
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("did not observe an auth envelope with connection id other than %q", exclude)
	return Envelope{}
}

// redisPublishAuthResponse plays the PHP role: publish the auth response from
// the node that does not hold the device.
func redisPublishAuthResponse(t *testing.T, node *centrifuge.Node, cfg Config, connectionID, deviceID string, payload []byte) {
	t.Helper()
	envelope := buildTestEnvelope(t, connectionID, deviceID, true, websocket.TextMessage, payload)
	_, err := node.Publish(cfg.responseChannel(connectionID), envelope)
	require.NoError(t, err)
}

// redisPublishCommand plays the PHP role: publish a command envelope.
func redisPublishCommand(t *testing.T, node *centrifuge.Node, cfg Config, deviceID, connectionID string, payload []byte) {
	t.Helper()
	envelope := buildCommandEnvelope(deviceID, connectionID, string(payload))
	_, err := node.Publish(cfg.commandChannel(deviceID), envelope)
	require.NoError(t, err)
}

func readDevicePayload(t *testing.T, conn *websocket.Conn, want []byte) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	messageType, data, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, websocket.TextMessage, messageType)
	require.Equal(t, string(want), string(data))
}

func expectNoDeviceMessage(t *testing.T, conn *websocket.Conn, timeout time.Duration) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(timeout)))
	_, _, err := conn.ReadMessage()
	require.Error(t, err, "device must not receive a message")
}

// TestRedisCrossNodeDeviceFlow covers the core M3 link: a device on Node A
// authenticates through PHP on Node B, receives commands published by Node B
// and its upstream events reach the PHP subscription on Node B.
func TestRedisCrossNodeDeviceFlow(t *testing.T) {
	redisAddr := redisTestAddress(t)
	logRedisServerInfo(t, redisAddr)
	prefix := redisTestPrefix()
	cfg := testConfig()

	nodeA := newRedisNodeEnv(t, redisAddr, prefix, "rd-a-"+uuid.NewString(), cfg, true)
	nodeB := newRedisNodeEnv(t, redisAddr, prefix, "rd-b-"+uuid.NewString(), cfg, false)

	// The PHP consumer subscribes to the auth and event channels on Node B.
	require.NoError(t, nodeB.dec.Subscribe(cfg.AuthChannel, cfg.eventChannel("394")))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeB.dec.refCount(cfg.AuthChannel) == 1 && nodeB.dec.refCount(cfg.eventChannel("394")) == 1
	}, "PHP subscriptions on Node B were not established")

	device := nodeA.dial(t)
	authPayload := []byte(`{ "token" : "abc", "n": 1.0e3, "s":"中文 😀 <&>", "esc":"\u4e2d\n\"q\"" }`)
	connectionID, _ := observeAuthRequest(t, nodeB.sink, cfg, device, authPayload, 1)
	// The observed connection id must belong to the Node A connection, and the
	// payload bytes must be unchanged (Envelope payload is raw JSON bytes).
	require.NotNil(t, nodeA.mgr.get(connectionID), "auth envelope connection_id must match the Node A connection")

	// Auth response published on Node B is delivered to the device on Node A.
	responsePayload := []byte(`{ "auth" : "ok" , "n": 1.0e+3, "s": "中文 😀 \u00e9" }`)
	redisPublishAuthResponse(t, nodeB.node, cfg, connectionID, "394", responsePayload)
	readDevicePayload(t, device, responsePayload)
	require.Same(t, nodeA.mgr.get(connectionID), nodeA.mgr.deviceConnection("394"))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeA.dec.refCount(cfg.commandChannel("394")) == 1
	}, "Node A did not subscribe the command channel after authentication")

	// A command published on Node B reaches the device on Node A unchanged.
	commandPayload := []byte(`{ "cmd" : "open", "n": 1.0e3, "s": "中文 😀 <&>" }`)
	redisPublishCommand(t, nodeB.node, cfg, "394", connectionID, commandPayload)
	readDevicePayload(t, device, commandPayload)

	// An upstream event is observed by the PHP subscription on Node B.
	eventPayload := []byte(`{"event":"sale", "n":  2, "esc":"\u4e2d\n\"q\""}`)
	require.NoError(t, device.WriteMessage(websocket.TextMessage, eventPayload))
	eventData := nodeB.sink.waitForChannelCount(t, cfg.eventChannel("394"), 1, 3*time.Second)
	eventEnvelope, err := decodeEnvelope(eventData)
	require.NoError(t, err)
	require.Equal(t, connectionID, eventEnvelope.ConnectionID)
	require.Equal(t, "394", eventEnvelope.DeviceID)
	require.Equal(t, websocket.TextMessage, eventEnvelope.MessageType)
	require.Equal(t, string(eventPayload), string(eventEnvelope.Payload))

	require.Equal(t, int64(1), nodeA.mgr.stats().AuthSuccess)
	require.Equal(t, int64(1), nodeA.mgr.stats().CommandsDelivered)
	require.Equal(t, int64(1), nodeA.mgr.stats().UpstreamPublished)

	// Disconnect cleanup: both broker reference counts and manager mappings go
	// back to zero, and every wait below is bounded.
	require.NoError(t, device.Close())
	waitUntil(t, 5*time.Second, func() bool {
		return nodeA.mgr.get(connectionID) == nil && nodeA.mgr.deviceConnection("394") == nil
	}, "Node A did not clean up the disconnected device")
	waitUntil(t, 5*time.Second, func() bool {
		return nodeA.dec.refCount(cfg.responseChannel(connectionID)) == 0 &&
			nodeA.dec.refCount(cfg.commandChannel("394")) == 0
	}, "Node A broker subscription reference counts did not drop to zero")
	total, unauthenticated := nodeA.mgr.connectionCounts()
	require.Zero(t, total)
	require.Zero(t, unauthenticated)

	// The PHP subscriptions are independent of the device connection: release
	// them explicitly and verify the reference counts reach zero.
	require.NoError(t, nodeB.dec.Unsubscribe(cfg.AuthChannel, cfg.eventChannel("394")))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeB.dec.refCount(cfg.AuthChannel) == 0 && nodeB.dec.refCount(cfg.eventChannel("394")) == 0
	}, "Node B PHP subscription reference counts did not drop to zero")
}

// TestRedisCommandWithoutLocalDevice verifies that a node subscribed to a
// command channel with no local device for it ignores the publication without
// an error and without writing to unrelated devices.
func TestRedisCommandWithoutLocalDevice(t *testing.T) {
	redisAddr := redisTestAddress(t)
	logRedisServerInfo(t, redisAddr)
	prefix := redisTestPrefix()
	cfg := testConfig()

	nodeA := newRedisNodeEnv(t, redisAddr, prefix, "rd-a-"+uuid.NewString(), cfg, true)
	nodeB := newRedisNodeEnv(t, redisAddr, prefix, "rd-b-"+uuid.NewString(), cfg, false)

	require.NoError(t, nodeB.dec.Subscribe(cfg.AuthChannel))
	// Force Node A to be subscribed to the command channel of a device that has
	// no local connection, so the Redis fan-out actually reaches Node A.
	ghostDevice := "ghost1"
	require.NoError(t, nodeA.dec.Subscribe(cfg.commandChannel(ghostDevice)))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeA.dec.refCount(cfg.commandChannel(ghostDevice)) == 1
	}, "Node A did not subscribe the ghost command channel")

	// Authenticate a real device so a command accidentally routed to it would
	// be observable.
	device := nodeA.dial(t)
	connectionID, _ := observeAuthRequest(t, nodeB.sink, cfg, device, []byte(`{"token":"abc"}`), 1)
	redisPublishAuthResponse(t, nodeB.node, cfg, connectionID, "394", []byte(`{"auth":"ok"}`))
	readDevicePayload(t, device, []byte(`{"auth":"ok"}`))

	before := nodeA.mgr.stats()
	redisPublishCommand(t, nodeB.node, cfg, ghostDevice, "", []byte(`{"cmd":"nobody"}`))

	// Wait until Node A observed the publication on the ghost channel. The sink
	// records before dispatching, so by now the manager has already ignored it.
	ghostData := nodeA.sink.waitForChannelCount(t, cfg.commandChannel(ghostDevice), 1, 3*time.Second)
	require.Contains(t, string(ghostData), "nobody")
	expectNoDeviceMessage(t, device, 300*time.Millisecond)

	after := nodeA.mgr.stats()
	require.Equal(t, before.CommandsDelivered, after.CommandsDelivered, "no device must receive the ghost command")
	require.Equal(t, before.CommandsDropped, after.CommandsDropped, "a missing local device must not count as a dropped command")

	require.NoError(t, nodeA.dec.Unsubscribe(cfg.commandChannel(ghostDevice)))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeA.dec.refCount(cfg.commandChannel(ghostDevice)) == 0
	}, "Node A did not release the ghost command channel")
}

// TestRedisSameDeviceOnTwoNodes documents the duplicate-command consequence of
// node-local replacement: when the same device is connected to Node A and Node
// B, one command publication is fanned out to both nodes and each node writes
// it to its own connection. Replacement is implemented inside a single
// manager, so it can not deduplicate connections across nodes.
func TestRedisSameDeviceOnTwoNodes(t *testing.T) {
	redisAddr := redisTestAddress(t)
	logRedisServerInfo(t, redisAddr)
	prefix := redisTestPrefix()
	cfg := testConfig()

	nodeA := newRedisNodeEnv(t, redisAddr, prefix, "rd-a-"+uuid.NewString(), cfg, true)
	nodeB := newRedisNodeEnv(t, redisAddr, prefix, "rd-b-"+uuid.NewString(), cfg, true)

	// Both nodes need the auth channel to learn the connection ids.
	require.NoError(t, nodeA.dec.Subscribe(cfg.AuthChannel))
	require.NoError(t, nodeB.dec.Subscribe(cfg.AuthChannel))

	connA := nodeA.dial(t)
	idA, _ := observeAuthRequest(t, nodeA.sink, cfg, connA, []byte(`{"token":"a"}`), 1)
	redisPublishAuthResponse(t, nodeB.node, cfg, idA, "394", []byte(`{"auth":"a-ok"}`))
	readDevicePayload(t, connA, []byte(`{"auth":"a-ok"}`))

	connB := nodeB.dial(t)
	authPayloadB := []byte(`{"token":"b"}`)
	require.NoError(t, connB.WriteMessage(websocket.TextMessage, authPayloadB))
	// Do not rely on publication order: wait for the auth envelope that is not
	// connA's connection id.
	authEnvelopeB := waitForAuthEnvelopeExcept(t, nodeB.sink, cfg, idA, 3*time.Second)
	require.Equal(t, string(authPayloadB), string(authEnvelopeB.Payload))
	idB := authEnvelopeB.ConnectionID
	require.NotEqual(t, idA, idB)
	redisPublishAuthResponse(t, nodeA.node, cfg, idB, "394", []byte(`{"auth":"b-ok"}`))
	readDevicePayload(t, connB, []byte(`{"auth":"b-ok"}`))

	require.Same(t, nodeA.mgr.get(idA), nodeA.mgr.deviceConnection("394"))
	require.Same(t, nodeB.mgr.get(idB), nodeB.mgr.deviceConnection("394"))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeA.dec.refCount(cfg.commandChannel("394")) == 1 &&
			nodeB.dec.refCount(cfg.commandChannel("394")) == 1
	}, "both nodes must subscribe the shared command channel")

	// One publish, no connection_id: both nodes deliver to their local
	// connection, so the device receives the same command twice.
	commandPayload := []byte(`{"cmd":"both"}`)
	redisPublishCommand(t, nodeA.node, cfg, "394", "", commandPayload)
	readDevicePayload(t, connA, commandPayload)
	readDevicePayload(t, connB, commandPayload)
	require.Equal(t, int64(1), nodeA.mgr.stats().CommandsDelivered)
	require.Equal(t, int64(1), nodeB.mgr.stats().CommandsDelivered)

	// Cleanup both sides: each node-local replacement state and broker refs
	// must clear independently.
	require.NoError(t, connA.Close())
	require.NoError(t, connB.Close())
	waitUntil(t, 5*time.Second, func() bool {
		return nodeA.mgr.get(idA) == nil && nodeA.mgr.deviceConnection("394") == nil
	}, "Node A did not clean up its connection")
	waitUntil(t, 5*time.Second, func() bool {
		return nodeB.mgr.get(idB) == nil && nodeB.mgr.deviceConnection("394") == nil
	}, "Node B did not clean up its connection")
	waitUntil(t, 5*time.Second, func() bool {
		return nodeA.dec.refCount(cfg.responseChannel(idA)) == 0 &&
			nodeA.dec.refCount(cfg.commandChannel("394")) == 0
	}, "Node A subscription reference counts did not drop to zero")
	waitUntil(t, 5*time.Second, func() bool {
		return nodeB.dec.refCount(cfg.responseChannel(idB)) == 0 &&
			nodeB.dec.refCount(cfg.commandChannel("394")) == 0
	}, "Node B subscription reference counts did not drop to zero")
}

// TestRedisNodeRestartKeepsDeviceConnected replaces Node B with Node B2 on the
// same Redis prefix: the device on Node A must stay connected and keep working
// for both directions after PHP reconnects on the new node.
func TestRedisNodeRestartKeepsDeviceConnected(t *testing.T) {
	redisAddr := redisTestAddress(t)
	logRedisServerInfo(t, redisAddr)
	prefix := redisTestPrefix()
	cfg := testConfig()

	nodeA := newRedisNodeEnv(t, redisAddr, prefix, "rd-a-"+uuid.NewString(), cfg, true)
	nodeB := newRedisNodeEnv(t, redisAddr, prefix, "rd-b-"+uuid.NewString(), cfg, false)

	require.NoError(t, nodeB.dec.Subscribe(cfg.AuthChannel, cfg.eventChannel("394")))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeB.dec.refCount(cfg.AuthChannel) == 1 && nodeB.dec.refCount(cfg.eventChannel("394")) == 1
	}, "PHP subscriptions on Node B were not established")

	device := nodeA.dial(t)
	connectionID, _ := observeAuthRequest(t, nodeB.sink, cfg, device, []byte(`{"token":"abc"}`), 1)
	redisPublishAuthResponse(t, nodeB.node, cfg, connectionID, "394", []byte(`{"auth":"ok"}`))
	readDevicePayload(t, device, []byte(`{"auth":"ok"}`))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeA.dec.refCount(cfg.commandChannel("394")) == 1
	}, "Node A did not subscribe the command channel")

	redisPublishCommand(t, nodeB.node, cfg, "394", connectionID, []byte(`{"cmd":"before-restart"}`))
	readDevicePayload(t, device, []byte(`{"cmd":"before-restart"}`))
	require.NoError(t, device.WriteMessage(websocket.TextMessage, []byte(`{"event":"before"}`)))
	nodeB.sink.waitForChannelCount(t, cfg.eventChannel("394"), 1, 3*time.Second)

	// Stop Node B completely. Node A and the device connection must survive.
	nodeB.close()
	require.NotNil(t, nodeA.mgr.get(connectionID), "device connection on Node A must survive a Node B shutdown")
	require.Same(t, nodeA.mgr.get(connectionID), nodeA.mgr.deviceConnection("394"))

	nodeB2 := newRedisNodeEnv(t, redisAddr, prefix, "rd-b2-"+uuid.NewString(), cfg, false)
	require.NoError(t, nodeB2.dec.Subscribe(cfg.AuthChannel, cfg.eventChannel("394")))
	waitUntil(t, 3*time.Second, func() bool {
		return nodeB2.dec.refCount(cfg.AuthChannel) == 1 && nodeB2.dec.refCount(cfg.eventChannel("394")) == 1
	}, "PHP subscriptions on Node B2 were not established")

	// Command downlink still works through the new node.
	redisPublishCommand(t, nodeB2.node, cfg, "394", connectionID, []byte(`{"cmd":"after-restart"}`))
	readDevicePayload(t, device, []byte(`{"cmd":"after-restart"}`))

	// Uplink is observed by the new node's sink.
	require.NoError(t, device.WriteMessage(websocket.TextMessage, []byte(`{"event":"after"}`)))
	eventData := nodeB2.sink.waitForChannelCount(t, cfg.eventChannel("394"), 1, 3*time.Second)
	eventEnvelope, err := decodeEnvelope(eventData)
	require.NoError(t, err)
	require.Equal(t, connectionID, eventEnvelope.ConnectionID)
	require.Equal(t, "394", eventEnvelope.DeviceID)
	require.Equal(t, string([]byte(`{"event":"after"}`)), string(eventEnvelope.Payload))
}
