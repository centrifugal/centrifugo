package rawdevice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/stretchr/testify/require"
)

// m2Env is a full in-process raw device endpoint: a real centrifuge node, a
// MemoryBroker wrapped by the decorator and a real WebSocket server.
type m2Env struct {
	cfg    Config
	node   *centrifuge.Node
	broker *centrifuge.MemoryBroker
	mgr    *manager
	sink   *integrationSink
	dec    *brokerDecorator
	server *httptest.Server
	wsURL  string
}

func newM2Env(t *testing.T) *m2Env {
	t.Helper()
	return newM2EnvWithConfig(t, testConfig())
}

func newM2EnvWithConfig(t *testing.T, cfg Config) *m2Env {
	t.Helper()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	memoryBroker, err := centrifuge.NewMemoryBroker(node, centrifuge.MemoryBrokerConfig{})
	require.NoError(t, err)

	mgr := newManager(cfg)
	sink := &integrationSink{manager: mgr}
	dec := newBrokerDecorator(memoryBroker, sink)
	node.SetBroker(dec)
	require.NoError(t, node.Run())

	allowAll := func(*http.Request) bool { return true }
	handler := newHandler(cfg, mgr, node, dec, newUpgrader(allowAll), allowAll)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		mgr.closeAll(closeReasonShutdown)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = mgr.waitEmpty(ctx)
		_ = node.Shutdown(context.Background())
	})

	return &m2Env{
		cfg:    cfg,
		node:   node,
		broker: memoryBroker,
		mgr:    mgr,
		sink:   sink,
		dec:    dec,
		server: server,
		wsURL:  "ws" + strings.TrimPrefix(server.URL, "http") + cfg.Path,
	}
}

func (e *m2Env) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	conn, _, _, err := (&websocket.Dialer{}).Dial(e.wsURL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// waitForChannelCount waits until channel has at least n publications and
// returns the n-th one.
func (s *integrationSink) waitForChannelCount(t *testing.T, channel string, n int, timeout time.Duration) []byte {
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

func (s *integrationSink) publicationsOn(channel string) [][]byte {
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

func (d *brokerDecorator) refCount(channel string) int {
	d.refsMu.Lock()
	defer d.refsMu.Unlock()
	return d.refs[channel]
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(message)
}

// requestAuth sends the first device message which becomes the auth request
// and returns the connection id from the published envelope.
func (e *m2Env) requestAuth(t *testing.T, conn *websocket.Conn, authPayload []byte, nth int) string {
	t.Helper()
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, authPayload))
	authData := e.sink.waitForChannelCount(t, e.cfg.AuthChannel, nth, 2*time.Second)
	authEnvelope, err := decodeEnvelope(authData)
	require.NoError(t, err)
	require.Equal(t, string(authPayload), string(authEnvelope.Payload))
	return authEnvelope.ConnectionID
}

// authenticate performs a full successful login and returns the connection id.
func (e *m2Env) authenticate(t *testing.T, conn *websocket.Conn, deviceID string, nth int) string {
	t.Helper()
	connectionID := e.requestAuth(t, conn, []byte(`{"token":"abc","n":1}`), nth)
	responsePayload := []byte(`{"auth":"ok"}`)
	response := buildTestEnvelope(t, connectionID, deviceID, true, websocket.TextMessage, responsePayload)
	_, err := e.node.Publish(e.cfg.responseChannel(connectionID), response)
	require.NoError(t, err)
	e.readMessage(t, conn, responsePayload)
	return connectionID
}

func (e *m2Env) readMessage(t *testing.T, conn *websocket.Conn, want []byte) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	messageType, data, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, websocket.TextMessage, messageType)
	require.Equal(t, string(want), string(data))
}

func TestM2AuthSuccessEventAndCommand(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := env.requestAuth(t, conn, []byte(`{"token":"abc"}`), 1)
	require.Equal(t, 0, env.dec.refCount(env.cfg.commandChannel("dev1")))

	// Authentication success payload is written back and the command channel
	// subscription is established.
	responsePayload := []byte(`{ "auth" : "ok" , "n": 1.0e+3 }`)
	response := buildTestEnvelope(t, connectionID, "dev1", true, websocket.TextMessage, responsePayload)
	_, err := env.node.Publish(env.cfg.responseChannel(connectionID), response)
	require.NoError(t, err)
	env.readMessage(t, conn, responsePayload)
	require.Equal(t, 1, env.dec.refCount(env.cfg.commandChannel("dev1")))

	// A command envelope payload is written to the device unchanged, without
	// the envelope wrapper.
	commandPayload := []byte(`{ "cmd" : "open", "n": 1.0e3, "s": "中文 😀 <&>" }`)
	command := buildCommandEnvelope("dev1", connectionID, string(commandPayload))
	_, err = env.node.Publish(env.cfg.commandChannel("dev1"), command)
	require.NoError(t, err)
	env.readMessage(t, conn, commandPayload)

	// A device business message is published to the event channel with the
	// trusted device id and the payload bytes unchanged.
	eventPayload := []byte(`{"event":"sale", "n":  2, "esc":"\u4e2d\n\"q\""}`)
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, eventPayload))
	eventData := env.sink.waitForChannelCount(t, env.cfg.eventChannel("dev1"), 1, 2*time.Second)
	eventEnvelope, err := decodeEnvelope(eventData)
	require.NoError(t, err)
	require.Equal(t, connectionID, eventEnvelope.ConnectionID)
	require.Equal(t, "dev1", eventEnvelope.DeviceID)
	require.Equal(t, websocket.TextMessage, eventEnvelope.MessageType)
	require.Equal(t, string(eventPayload), string(eventEnvelope.Payload))

	// The device must not receive an event envelope back.
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(150*time.Millisecond)))
	_, _, err = conn.ReadMessage()
	require.Error(t, err)

	stats := env.mgr.stats()
	require.Equal(t, int64(1), stats.AuthSuccess)
	require.Equal(t, int64(1), stats.UpstreamPublished)
	require.Equal(t, int64(1), stats.CommandsDelivered)
}

func TestM2CommandBeforeAuthNotDelivered(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)
	env.requestAuth(t, conn, []byte(`{"token":"abc"}`), 1)

	require.Nil(t, env.mgr.deviceConnection("dev1"))
	require.Equal(t, 0, env.dec.refCount(env.cfg.commandChannel("dev1")))

	preAuthCommand := buildCommandEnvelope("dev1", "", `{"should":"not-arrive"}`)
	_, err := env.node.Publish(env.cfg.commandChannel("dev1"), preAuthCommand)
	require.NoError(t, err)

	// No event may be published before authentication and no command may be
	// written to the device. The read timeout intentionally ends the test.
	require.Empty(t, env.sink.publicationsOn(env.cfg.eventChannel("dev1")))
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(150*time.Millisecond)))
	_, _, err = conn.ReadMessage()
	require.Error(t, err)
}

func TestM2AuthDropsMessagesWhileAuthenticating(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := env.requestAuth(t, conn, []byte(`{"token":"abc"}`), 1)
	// A second message before the auth response is dropped, not published.
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"early":true}`)))
	waitUntil(t, time.Second, func() bool {
		return env.mgr.stats().DroppedMessages == 1
	}, "expected message during authentication to be dropped")
	require.Empty(t, env.sink.publicationsOn(env.cfg.eventChannel("dev1")))

	response := buildTestEnvelope(t, connectionID, "dev1", true, websocket.TextMessage, []byte(`{"auth":"ok"}`))
	_, err := env.node.Publish(env.cfg.responseChannel(connectionID), response)
	require.NoError(t, err)
	env.readMessage(t, conn, []byte(`{"auth":"ok"}`))
}

func TestM2AuthFailureWritesPayloadThenCloses(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := env.requestAuth(t, conn, []byte(`{"token":"bad"}`), 1)
	failurePayload := []byte(`{ "error" : "invalid token" }`)
	response := buildTestEnvelope(t, connectionID, "", false, websocket.TextMessage, failurePayload)
	_, err := env.node.Publish(env.cfg.responseChannel(connectionID), response)
	require.NoError(t, err)

	// The payload must be written before the close frame.
	env.readMessage(t, conn, failurePayload)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, _, err = conn.ReadMessage()
	closeErr, ok := err.(*websocket.CloseError)
	require.True(t, ok, "expected close error, got %v", err)
	require.Equal(t, closeCodeAuthFailed, closeErr.Code)

	require.Equal(t, 0, env.dec.refCount(env.cfg.commandChannel("dev1")))
	waitUntil(t, time.Second, func() bool {
		return env.mgr.deviceConnection("dev1") == nil && env.mgr.get(connectionID) == nil
	}, "expected failed connection to be removed")
	require.Equal(t, int64(1), env.mgr.stats().AuthFailure)
	require.Equal(t, int64(0), env.mgr.stats().AuthSuccess)
}

func TestM2SecondConnectionReplacesFirst(t *testing.T) {
	env := newM2Env(t)
	conn1 := env.dial(t)
	id1 := env.authenticate(t, conn1, "dev1", 1)

	conn2 := env.dial(t)
	id2 := env.authenticate(t, conn2, "dev1", 2)
	require.NotEqual(t, id1, id2)

	// The old connection is closed with the replaced reason.
	require.NoError(t, conn1.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, _, err := conn1.ReadMessage()
	closeErr, ok := err.(*websocket.CloseError)
	require.True(t, ok, "expected close error, got %v", err)
	require.Equal(t, closeCodeReplaced, closeErr.Code)

	require.Same(t, env.mgr.get(id2), env.mgr.deviceConnection("dev1"))
	waitUntil(t, 2*time.Second, func() bool {
		return env.mgr.get(id1) == nil
	}, "expected replaced connection to be removed")

	// Commands are delivered only to the new connection.
	commandPayload := []byte(`{"cmd":"after-replace"}`)
	command := buildCommandEnvelope("dev1", id2, string(commandPayload))
	_, err = env.node.Publish(env.cfg.commandChannel("dev1"), command)
	require.NoError(t, err)
	env.readMessage(t, conn2, commandPayload)

	// A command addressed to the closed connection id is dropped.
	dropped := buildCommandEnvelope("dev1", id1, `{"cmd":"stale"}`)
	_, err = env.node.Publish(env.cfg.commandChannel("dev1"), dropped)
	require.NoError(t, err)
	require.Equal(t, int64(1), env.mgr.stats().CommandsDropped)
	require.Equal(t, int64(1), env.mgr.stats().Replaced)

	// Closing the new connection cleans subscriptions and mappings.
	require.NoError(t, conn2.Close())
	waitUntil(t, 2*time.Second, func() bool {
		return env.mgr.deviceConnection("dev1") == nil && env.mgr.get(id2) == nil
	}, "expected device mapping and connection to be cleaned up")
	waitUntil(t, 2*time.Second, func() bool {
		return env.dec.refCount(env.cfg.commandChannel("dev1")) == 0 &&
			env.dec.refCount(env.cfg.responseChannel(id2)) == 0
	}, "expected broker subscription reference counts to drop to zero")
}

func TestM2DisconnectCleansUp(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)
	id := env.authenticate(t, conn, "dev1", 1)
	require.Equal(t, 1, env.dec.refCount(env.cfg.commandChannel("dev1")))

	require.NoError(t, conn.Close())
	waitUntil(t, 2*time.Second, func() bool {
		return env.mgr.get(id) == nil && env.mgr.deviceConnection("dev1") == nil
	}, "expected connection to be removed on disconnect")
	waitUntil(t, 2*time.Second, func() bool {
		return env.dec.refCount(env.cfg.commandChannel("dev1")) == 0 &&
			env.dec.refCount(env.cfg.responseChannel(id)) == 0
	}, "expected subscriptions to be released")
}

func buildCommandEnvelope(deviceID, connectionID, payload string) []byte {
	buf := make([]byte, 0, len(payload)+64)
	buf = append(buf, '{')
	if connectionID != "" {
		buf = append(buf, `"connection_id":`...)
		buf = appendJSONString(buf, connectionID)
		buf = append(buf, ',')
	}
	buf = append(buf, `"device_id":`...)
	buf = appendJSONString(buf, deviceID)
	buf = append(buf, `,"message_type":1,"payload":`...)
	buf = append(buf, payload...)
	buf = append(buf, '}')
	return buf
}
