package rawdevice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/stretchr/testify/require"
)

// integrationSink records broker publications and forwards them to the
// manager, which is what the production decorator wiring does.
type integrationSink struct {
	recordingSink
	manager *manager
}

func (s *integrationSink) Dispatch(channel string, data []byte) {
	s.recordingSink.Dispatch(channel, data)
	s.manager.Dispatch(channel, data)
}

func (s *integrationSink) waitFor(channel string, timeout time.Duration) []byte {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		for _, p := range s.publications {
			if p.channel == channel {
				data := append([]byte(nil), p.data...)
				s.mu.Unlock()
				return data
			}
		}
		s.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

func TestBidirectionalIntegration(t *testing.T) {
	cfg := testConfig()

	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	memoryBroker, err := centrifuge.NewMemoryBroker(node, centrifuge.MemoryBrokerConfig{})
	require.NoError(t, err)

	mgr := newManager(cfg)
	sink := &integrationSink{manager: mgr}
	decorator := newBrokerDecorator(memoryBroker, sink)
	node.SetBroker(decorator)
	require.NoError(t, node.Run())

	t.Cleanup(func() {
		mgr.closeAll(closeReasonShutdown)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = mgr.waitEmpty(ctx)
		_ = node.Shutdown(context.Background())
	})

	allowAll := func(*http.Request) bool { return true }
	handler := newHandler(cfg, mgr, node, decorator, newUpgrader(allowAll), allowAll)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + cfg.Path
	conn, _, _, err := (&websocket.Dialer{}).Dial(wsURL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	// The first device message becomes the auth request payload and must be
	// published to the auth channel with its bytes unchanged.
	payload := []byte(`{"token":"abc", "n":  1e3, "s":"中文 😀 <&>", "esc":"\u4e2d\n\"q\""}`)
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, payload))

	authData := sink.waitFor(cfg.AuthChannel, 2*time.Second)
	require.NotNil(t, authData)
	authEnvelope, err := decodeEnvelope(authData)
	require.NoError(t, err)
	require.NotEmpty(t, authEnvelope.ConnectionID)
	require.Equal(t, websocket.TextMessage, authEnvelope.MessageType)
	require.Equal(t, string(payload), string(authEnvelope.Payload))

	// A publication to the connection response channel must reach the device
	// with exactly the same payload bytes.
	responsePayload := []byte("{ \"ok\" : true , \"n\": 1.0e+3, \"s\": \"中文 😀 \\u00e9\" }")
	responseEnvelope := buildTestEnvelope(t, authEnvelope.ConnectionID, "dev1", true, websocket.TextMessage, responsePayload)
	_, err = node.Publish(cfg.responseChannel(authEnvelope.ConnectionID), responseEnvelope)
	require.NoError(t, err)

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	messageType, data, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, websocket.TextMessage, messageType)
	require.Equal(t, responsePayload, data)
}

func TestIntegrationDropsMismatchedConnectionID(t *testing.T) {
	cfg := testConfig()

	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	memoryBroker, err := centrifuge.NewMemoryBroker(node, centrifuge.MemoryBrokerConfig{})
	require.NoError(t, err)
	mgr := newManager(cfg)
	sink := &integrationSink{manager: mgr}
	decorator := newBrokerDecorator(memoryBroker, sink)
	node.SetBroker(decorator)
	require.NoError(t, node.Run())
	t.Cleanup(func() {
		mgr.closeAll(closeReasonShutdown)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = mgr.waitEmpty(ctx)
		_ = node.Shutdown(context.Background())
	})

	allowAll := func(*http.Request) bool { return true }
	handler := newHandler(cfg, mgr, node, decorator, newUpgrader(allowAll), allowAll)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + cfg.Path
	conn, _, _, err := (&websocket.Dialer{}).Dial(wsURL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"token":"abc"}`)))

	authData := sink.waitFor(cfg.AuthChannel, 2*time.Second)
	require.NotNil(t, authData)
	authEnvelope, err := decodeEnvelope(authData)
	require.NoError(t, err)

	// A correct channel with a wrong connection_id must not be written.
	wrong := buildTestEnvelope(t, "other-connection", "", true, websocket.TextMessage, []byte(`{"leak":true}`))
	_, err = node.Publish(cfg.responseChannel(authEnvelope.ConnectionID), wrong)
	require.NoError(t, err)

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(200*time.Millisecond)))
	_, _, err = conn.ReadMessage()
	require.Error(t, err)
}

func buildTestEnvelope(t *testing.T, connectionID, deviceID string, success bool, messageType int, payload []byte) []byte {
	t.Helper()
	encodedID, err := json.Marshal(connectionID)
	require.NoError(t, err)
	buf := make([]byte, 0, len(payload)+len(encodedID)+64)
	buf = append(buf, `{"connection_id":`...)
	buf = append(buf, encodedID...)
	if deviceID != "" {
		encodedDeviceID, err := json.Marshal(deviceID)
		require.NoError(t, err)
		buf = append(buf, `,"device_id":`...)
		buf = append(buf, encodedDeviceID...)
	}
	buf = append(buf, `,"success":`...)
	if success {
		buf = append(buf, "true"...)
	} else {
		buf = append(buf, "false"...)
	}
	buf = append(buf, `,"message_type":`...)
	buf = strconv.AppendInt(buf, int64(messageType), 10)
	buf = append(buf, `,"payload":`...)
	buf = append(buf, payload...)
	buf = append(buf, '}')
	return buf
}

// Ensure integrationSink still satisfies publicationSink through the embedding.
var _ publicationSink = (*integrationSink)(nil)
