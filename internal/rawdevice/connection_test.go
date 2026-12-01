package rawdevice

import (
	"errors"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/centrifugo/v6/internal/websocket"
	"github.com/google/uuid"

	"github.com/stretchr/testify/require"
)

func testConfig() Config {
	return Config{
		Path:                     "/socket",
		MaxMessageSize:           65536,
		WriteQueueSize:           4,
		ReadTimeout:              10 * time.Second,
		WriteTimeout:             2 * time.Second,
		IdleTimeout:              30 * time.Second,
		AuthTimeout:              10 * time.Second,
		AuthChannel:              "$device:auth",
		EventChannelPrefix:       "$device:",
		CommandChannelSuffix:     ":cmd",
		ConnectionResponsePrefix: "$connection:",
		AggregateChannel:         "$device:events",
	}
}

type publishedMessage struct {
	channel string
	data    []byte
}

type fakePublisher struct {
	messages   []publishedMessage
	err        error
	errChannel string
}

func (f *fakePublisher) Publish(channel string, data []byte, _ ...centrifuge.PublishOption) (centrifuge.PublishResult, error) {
	f.messages = append(f.messages, publishedMessage{channel: channel, data: append([]byte(nil), data...)})
	if f.errChannel == "" || channel == f.errChannel {
		return centrifuge.PublishResult{}, f.err
	}
	return centrifuge.PublishResult{}, nil
}

func newFakeConnection(cfg Config, pub publisher) *connection {
	return &connection{
		id:         "cid",
		cfg:        cfg,
		session:    newSession("cid"),
		publisher:  pub,
		mgr:        newManager(cfg),
		writeCh:    make(chan []byte, cfg.WriteQueueSize),
		closeCh:    make(chan struct{}),
		gracefulCh: make(chan struct{}),
		writerDone: make(chan struct{}),
		done:       make(chan struct{}),
		reason:     closeReasonNormal,
		msgLimiter: newTokenBucket(cfg.MaxUpstreamMessagesPerSecond, cfg.MaxUpstreamMessageBurst, time.Now()),
	}
}

func TestHandleFramePublishesFirstMessageOnly(t *testing.T) {
	cfg := testConfig()
	pub := &fakePublisher{}
	c := newFakeConnection(cfg, pub)

	payload := []byte(`{"token":"abc", "n": 1}`)
	require.True(t, c.handleFrame(1, payload))
	require.Len(t, pub.messages, 1)
	require.Equal(t, cfg.AuthChannel, pub.messages[0].channel)

	env, err := decodeEnvelope(pub.messages[0].data)
	require.NoError(t, err)
	require.Equal(t, "cid", env.ConnectionID)
	require.Equal(t, 1, env.MessageType)
	require.Equal(t, string(payload), string(env.Payload))

	// The authenticated state machine is M2; in M1 further messages are dropped.
	require.True(t, c.handleFrame(1, []byte(`{"another":true}`)))
	require.Len(t, pub.messages, 1)
}

func TestHandleAuthenticatedMessageDualPublish(t *testing.T) {
	cfg := testConfig()
	pub := &fakePublisher{}
	c := newFakeConnection(cfg, pub)
	require.True(t, c.session.markAuthenticating())
	require.True(t, c.session.completeAuth("cid", "dev1"))

	payload := []byte(`{"event":"sale"}`)
	require.True(t, c.handleAuthenticatedMessage(payload))

	require.Len(t, pub.messages, 2)
	require.Equal(t, cfg.eventChannel("dev1"), pub.messages[0].channel)
	require.Equal(t, cfg.AggregateChannel, pub.messages[1].channel)
	require.Equal(t, pub.messages[0].data, pub.messages[1].data)

	env, err := decodeEnvelope(pub.messages[0].data)
	require.NoError(t, err)
	require.NotEmpty(t, env.EventID)
	id, err := uuid.Parse(env.EventID)
	require.NoError(t, err)
	require.Equal(t, uuid.Version(7), id.Version())
	require.Equal(t, "dev1", env.DeviceID)
	require.Equal(t, string(payload), string(env.Payload))

	stats := c.mgr.stats()
	require.Equal(t, int64(1), stats.UpstreamPublished)
	require.Equal(t, int64(1), stats.AggregatePublished)
}

func TestHandleAuthenticatedMessageAggregateDisabled(t *testing.T) {
	cfg := testConfig()
	cfg.AggregateChannel = ""
	pub := &fakePublisher{}
	c := newFakeConnection(cfg, pub)
	require.True(t, c.session.markAuthenticating())
	require.True(t, c.session.completeAuth("cid", "dev1"))

	require.True(t, c.handleAuthenticatedMessage([]byte(`{"event":"sale"}`)))

	require.Len(t, pub.messages, 1)
	require.Equal(t, cfg.eventChannel("dev1"), pub.messages[0].channel)
	require.Equal(t, int64(1), c.mgr.stats().UpstreamPublished)
	require.Equal(t, int64(0), c.mgr.stats().AggregatePublished)
}

func TestHandleAuthenticatedMessageAggregatePublishFailure(t *testing.T) {
	cfg := testConfig()
	pub := &fakePublisher{err: errors.New("boom"), errChannel: cfg.AggregateChannel}
	c := newFakeConnection(cfg, pub)
	require.True(t, c.session.markAuthenticating())
	require.True(t, c.session.completeAuth("cid", "dev1"))

	require.True(t, c.handleAuthenticatedMessage([]byte(`{"event":"sale"}`)))

	require.Len(t, pub.messages, 2)
	stats := c.mgr.stats()
	require.Equal(t, int64(1), stats.UpstreamPublished)
	require.Equal(t, int64(0), stats.AggregatePublished)
	require.Equal(t, int64(1), stats.AggregatePublishErrors)
}

func TestHandleAuthenticatedMessageEventPublishFailureStillAggregates(t *testing.T) {
	cfg := testConfig()
	pub := &fakePublisher{err: errors.New("boom"), errChannel: cfg.eventChannel("dev1")}
	c := newFakeConnection(cfg, pub)
	require.True(t, c.session.markAuthenticating())
	require.True(t, c.session.completeAuth("cid", "dev1"))

	require.True(t, c.handleAuthenticatedMessage([]byte(`{"event":"sale"}`)))

	require.Len(t, pub.messages, 2)
	stats := c.mgr.stats()
	require.Equal(t, int64(0), stats.UpstreamPublished)
	require.Equal(t, int64(1), stats.PublishErrors)
	require.Equal(t, int64(1), stats.AggregatePublished)
}

func TestHandleFrameRejectsBinary(t *testing.T) {
	c := newFakeConnection(testConfig(), &fakePublisher{})
	require.False(t, c.handleFrame(2, []byte("binary")))
	require.Equal(t, closeReasonBinaryFrame, c.closeReason())
}

func TestHandleFrameRejectsOversizedMessage(t *testing.T) {
	cfg := testConfig()
	cfg.MaxMessageSize = 4
	c := newFakeConnection(cfg, &fakePublisher{})
	require.False(t, c.handleFrame(1, []byte(`{"long":true}`)))
	require.Equal(t, closeReasonMessageTooBig, c.closeReason())
}

func TestHandleFrameRejectsInvalidJSON(t *testing.T) {
	pub := &fakePublisher{}
	c := newFakeConnection(testConfig(), pub)
	require.False(t, c.handleFrame(1, []byte("not json")))
	require.Equal(t, closeReasonInvalidEnvelope, c.closeReason())
	require.Empty(t, pub.messages)
}

func TestWriteQueueFullClosesConnection(t *testing.T) {
	cfg := testConfig()
	cfg.WriteQueueSize = 1
	c := newFakeConnection(cfg, &fakePublisher{})
	c.enqueue([]byte("one"))
	c.enqueue([]byte("two"))
	require.Equal(t, closeReasonWriteQueueFull, c.closeReason())
}

func TestManagerConnectionLimits(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConnections = 1
	m := newManager(cfg)
	require.True(t, m.reserve())
	require.False(t, m.reserve())
	m.release()
	require.True(t, m.reserve())

	cfg = testConfig()
	cfg.MaxUnauthenticatedConnections = 1
	m = newManager(cfg)
	require.True(t, m.reserve())
	require.False(t, m.reserve())
	m.release()
	require.True(t, m.reserve())
}

func TestManagerRemoveReleasesCounters(t *testing.T) {
	m := newManager(testConfig())
	require.True(t, m.reserve())
	c := newFakeConnection(testConfig(), &fakePublisher{})
	require.True(t, m.add(c))
	m.remove(c)

	m.mu.Lock()
	total := m.total
	unauthenticated := m.unauthenticated
	_, found := m.byConn[c.id]
	m.mu.Unlock()
	require.Equal(t, 0, total)
	require.Equal(t, 0, unauthenticated)
	require.False(t, found)
}

func TestAuthTimeoutClosesConnection(t *testing.T) {
	cfg := testConfig()
	cfg.AuthTimeout = 20 * time.Millisecond
	cfg.IdleTimeout = time.Hour
	c := newFakeConnection(cfg, &fakePublisher{})
	c.startTimers()
	defer c.stopTimers()
	select {
	case <-c.closeCh:
	case <-time.After(time.Second):
		t.Fatal("connection was not closed by auth timeout")
	}
	require.Equal(t, closeReasonAuthTimeout, c.closeReason())
	require.Equal(t, int64(1), c.mgr.stats().AuthTimeouts)
	require.Equal(t, sessionStateClosed, c.session.stateValue())
}

func TestAuthTimeoutDoesNotCloseAuthenticatedConnection(t *testing.T) {
	cfg := testConfig()
	cfg.AuthTimeout = 20 * time.Millisecond
	cfg.IdleTimeout = time.Hour
	c := newFakeConnection(cfg, &fakePublisher{})
	require.True(t, c.session.markAuthenticating())
	require.True(t, c.session.completeAuth("cid", "dev1"))
	c.startTimers()
	defer c.stopTimers()
	select {
	case <-c.closeCh:
		t.Fatal("auth timeout must not close an authenticated connection")
	case <-time.After(80 * time.Millisecond):
	}
	require.True(t, c.session.isAuthenticated())
	require.Equal(t, int64(0), c.mgr.stats().AuthTimeouts)
}

func TestIdleTimeoutClosesConnection(t *testing.T) {
	cfg := testConfig()
	cfg.AuthTimeout = time.Hour
	cfg.IdleTimeout = 20 * time.Millisecond
	c := newFakeConnection(cfg, &fakePublisher{})
	c.startTimers()
	defer c.stopTimers()
	select {
	case <-c.closeCh:
	case <-time.After(time.Second):
		t.Fatal("connection was not closed by idle timeout")
	}
	require.Equal(t, closeReasonIdleTimeout, c.closeReason())
}

func TestCloseCodes(t *testing.T) {
	code, _ := closeCodeFor(closeReasonBinaryFrame)
	require.Equal(t, websocket.CloseUnsupportedData, code)
	code, _ = closeCodeFor(closeReasonMessageTooBig)
	require.Equal(t, websocket.CloseMessageTooBig, code)
	code, _ = closeCodeFor(closeReasonWriteQueueFull)
	require.Equal(t, websocket.ClosePolicyViolation, code)
	code, _ = closeCodeFor(closeReasonShutdown)
	require.Equal(t, websocket.CloseNormalClosure, code)
}

func TestSessionStates(t *testing.T) {
	s := newSession("cid")
	require.True(t, s.matchesConnectionID("cid"))
	require.False(t, s.matchesConnectionID("other"))
	require.False(t, s.isAuthenticated())
	require.True(t, s.markAuthenticating())
	require.False(t, s.markAuthenticating())
	require.False(t, s.isAuthenticated())
	s.markClosed()
	require.False(t, s.markAuthenticating())
}
