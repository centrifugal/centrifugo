package rawdevice

import (
	"errors"
	"sync"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/stretchr/testify/require"
)

type fakeSubscriber struct {
	mu           sync.Mutex
	subscribed   []string
	unsubscribed []string
	subscribeErr error
}

func (s *fakeSubscriber) Subscribe(channels ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subscribeErr != nil {
		return s.subscribeErr
	}
	s.subscribed = append(s.subscribed, channels...)
	return nil
}

func (s *fakeSubscriber) Unsubscribe(channels ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unsubscribed = append(s.unsubscribed, channels...)
	return nil
}

func (s *fakeSubscriber) subscribedChannels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.subscribed...)
}

func (s *fakeSubscriber) unsubscribedChannels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.unsubscribed...)
}

func newUnitConnection(cfg Config, mgr *manager, pub publisher, sub subscriber) *connection {
	return &connection{
		id:         "cid",
		cfg:        cfg,
		session:    newSession("cid"),
		mgr:        mgr,
		publisher:  pub,
		subscriber: sub,
		writeCh:    make(chan []byte, cfg.WriteQueueSize),
		closeCh:    make(chan struct{}),
		gracefulCh: make(chan struct{}),
		writerDone: make(chan struct{}),
		done:       make(chan struct{}),
		reason:     closeReasonNormal,
	}
}

func markTestAuthenticated(c *connection, deviceID string) {
	_ = c.session.markAuthenticating()
	_ = c.session.completeAuth(c.id, deviceID)
}

func TestAuthSuccessBindsDeviceAndSubscribes(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	require.True(t, mgr.reserve())
	sub := &fakeSubscriber{}
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, sub)
	require.True(t, mgr.add(c))
	require.True(t, c.session.markAuthenticating())

	payload := []byte(`{"ok": true}`)
	env := Envelope{ConnectionID: "cid", DeviceID: "dev1", MessageType: websocket.TextMessage, Payload: payload}
	success := true
	env.Success = &success
	c.handleAuthResponse(env)

	require.True(t, c.session.isAuthenticated())
	require.Equal(t, "dev1", c.session.deviceID())
	require.Same(t, c, mgr.deviceConnection("dev1"))
	require.Equal(t, []string{cfg.commandChannel("dev1")}, sub.subscribedChannels())
	require.Len(t, c.writeCh, 1)
	require.Equal(t, string(payload), string(<-c.writeCh))

	stats := mgr.stats()
	require.Equal(t, int64(1), stats.AuthSuccess)
	total, unauthenticated := mgr.connectionCounts()
	require.Equal(t, 1, total)
	require.Equal(t, 0, unauthenticated)

	// A duplicate success response is dropped without a second subscription.
	c.handleAuthResponse(env)
	require.Len(t, sub.subscribedChannels(), 1)
	require.Equal(t, int64(1), mgr.stats().InvalidAuthResponses)
}

func TestAuthFailureFlushesPayloadBeforeClose(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	require.True(t, c.session.markAuthenticating())

	payload := []byte(`{"error":"invalid token"}`)
	success := false
	c.handleAuthResponse(Envelope{ConnectionID: "cid", DeviceID: "", MessageType: websocket.TextMessage, Payload: payload, Success: &success})

	require.Equal(t, sessionStateRejected, c.session.stateValue())
	require.Len(t, c.writeCh, 1)
	require.Equal(t, string(payload), string(<-c.writeCh))
	select {
	case <-c.gracefulCh:
	default:
		t.Fatal("expected graceful close after writing the failure payload")
	}
	select {
	case <-c.closeCh:
		t.Fatal("payload close must not drop queued payloads")
	default:
	}
	require.Equal(t, closeReasonAuthFailed, c.closeReason())
	require.Equal(t, int64(1), mgr.stats().AuthFailure)

	// No command subscription and no device binding for failed logins.
	require.Nil(t, mgr.deviceConnection("dev1"))
	require.Empty(t, testSubscribedChannels(c))
}

// testSubscribedChannels returns what a connection subscribed through the fake
// subscriber used by these tests.
func testSubscribedChannels(c *connection) []string {
	sub, ok := c.subscriber.(*fakeSubscriber)
	if !ok {
		return nil
	}
	return sub.subscribedChannels()
}

func TestAuthInvalidDeviceIDRejected(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	require.True(t, c.session.markAuthenticating())

	payload := []byte(`{"ok":true}`)
	success := true
	c.handleAuthResponse(Envelope{ConnectionID: "cid", DeviceID: "bad:id", MessageType: websocket.TextMessage, Payload: payload, Success: &success})

	require.Equal(t, sessionStateRejected, c.session.stateValue())
	require.Equal(t, closeReasonInvalidAuthResponse, c.closeReason())
	require.Len(t, c.writeCh, 1)
	require.Equal(t, int64(1), mgr.stats().AuthFailure)
	require.Equal(t, int64(1), mgr.stats().InvalidAuthResponses)
	require.Nil(t, mgr.deviceConnection("bad:id"))
	require.Empty(t, testSubscribedChannels(c))
}

func TestAuthLateResponseDropped(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	require.True(t, c.session.markAuthenticating())
	c.session.markClosed()

	payload := []byte(`{"ok":true}`)
	success := true
	c.handleAuthResponse(Envelope{ConnectionID: "cid", DeviceID: "dev1", MessageType: websocket.TextMessage, Payload: payload, Success: &success})

	require.False(t, c.session.isAuthenticated())
	require.Empty(t, c.writeCh)
	require.Equal(t, int64(1), mgr.stats().InvalidAuthResponses)
}

func TestAuthSubscribeFailureCloses(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	sub := &fakeSubscriber{subscribeErr: errors.New("broker down")}
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, sub)
	require.True(t, mgr.reserve())
	require.True(t, mgr.add(c))
	require.True(t, c.session.markAuthenticating())

	success := true
	c.handleAuthResponse(Envelope{ConnectionID: "cid", DeviceID: "dev1", MessageType: websocket.TextMessage, Payload: []byte(`{"ok":true}`), Success: &success})

	require.Equal(t, closeReasonSubscriptionError, c.closeReason())
	select {
	case <-c.closeCh:
	default:
		t.Fatal("expected connection to close after subscription failure")
	}
	require.Nil(t, mgr.deviceConnection("dev1"))
	require.Equal(t, int64(1), mgr.stats().SubscribeErrors)
}

func TestAuthSuccessPayloadTooBig(t *testing.T) {
	cfg := testConfig()
	cfg.MaxMessageSize = 4
	mgr := newManager(cfg)
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	require.True(t, c.session.markAuthenticating())

	success := true
	c.handleAuthResponse(Envelope{ConnectionID: "cid", DeviceID: "dev1", MessageType: websocket.TextMessage, Payload: []byte(`{"too":"big"}`), Success: &success})

	require.Equal(t, sessionStateRejected, c.session.stateValue())
	require.Equal(t, closeReasonMessageTooBig, c.closeReason())
	require.Equal(t, int64(1), mgr.stats().AuthFailure)
	require.Empty(t, c.writeCh)
}

func TestManagerBindDeviceReplacement(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	c1 := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	c2 := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	c2.id = "cid2"
	c2.session = newSession("cid2")
	require.True(t, mgr.add(c1))
	require.True(t, mgr.add(c2))
	markTestAuthenticated(c1, "dev1")
	markTestAuthenticated(c2, "dev1")

	old, ok := mgr.bindDevice("dev1", c1)
	require.True(t, ok)
	require.Nil(t, old)
	old, ok = mgr.bindDevice("dev1", c2)
	require.True(t, ok)
	require.Same(t, c1, old)
	require.Same(t, c2, mgr.deviceConnection("dev1"))

	// The old connection cleanup must not delete the new binding.
	mgr.unbindDevice(c1)
	require.Same(t, c2, mgr.deviceConnection("dev1"))
	mgr.remove(c1)
	require.Same(t, c2, mgr.deviceConnection("dev1"))

	mgr.remove(c2)
	require.Nil(t, mgr.deviceConnection("dev1"))
}

func TestManagerAuthenticationCounters(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	require.True(t, mgr.reserve())
	require.True(t, mgr.reserve())
	c1 := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	c2 := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	c2.id = "cid2"
	c2.session = newSession("cid2")
	require.True(t, mgr.add(c1))
	require.True(t, mgr.add(c2))

	total, unauthenticated := mgr.connectionCounts()
	require.Equal(t, 2, total)
	require.Equal(t, 2, unauthenticated)

	mgr.markAuthenticated(c1)
	mgr.markAuthenticated(c1)
	_, unauthenticated = mgr.connectionCounts()
	require.Equal(t, 1, unauthenticated)

	mgr.remove(c1)
	_, unauthenticated = mgr.connectionCounts()
	require.Equal(t, 1, unauthenticated)

	mgr.remove(c2)
	total, unauthenticated = mgr.connectionCounts()
	require.Equal(t, 0, total)
	require.Equal(t, 0, unauthenticated)
}

func TestManagerDispatchCommand(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	require.True(t, mgr.add(c))
	markTestAuthenticated(c, "dev1")
	_, ok := mgr.bindDevice("dev1", c)
	require.True(t, ok)

	payload := []byte(`{ "cmd" : "open", "n": 1.0e3 }`)
	env := `{"connection_id":"cid","device_id":"dev1","message_type":1,"payload":` + string(payload) + `}`
	mgr.Dispatch(cfg.commandChannel("dev1"), []byte(env))
	require.Len(t, c.writeCh, 1)
	require.Equal(t, string(payload), string(<-c.writeCh))
	require.Equal(t, int64(1), mgr.stats().CommandsDelivered)

	// Device id in the envelope must agree with the channel.
	mgr.Dispatch(cfg.commandChannel("dev1"), []byte(`{"device_id":"dev2","message_type":1,"payload":{}}`))
	// Connection id must match the active connection.
	mgr.Dispatch(cfg.commandChannel("dev1"), []byte(`{"connection_id":"other","message_type":1,"payload":{}}`))
	// Only text message_type is supported.
	mgr.Dispatch(cfg.commandChannel("dev1"), []byte(`{"message_type":2,"payload":{}}`))
	// Invalid envelope encoding.
	mgr.Dispatch(cfg.commandChannel("dev1"), []byte(`not json`))
	require.Equal(t, int64(4), mgr.stats().CommandsDropped)
	require.Empty(t, c.writeCh)

	// Event channels are not commands.
	mgr.Dispatch(cfg.eventChannel("dev1"), []byte(env))
	// Unknown device has no target and is not an error.
	mgr.Dispatch(cfg.commandChannel("unknown"), []byte(`{"message_type":1,"payload":{}}`))
	require.Equal(t, int64(4), mgr.stats().CommandsDropped)
	require.Empty(t, c.writeCh)
}

func TestManagerDispatchCommandPayloadTooBig(t *testing.T) {
	cfg := testConfig()
	cfg.MaxMessageSize = 4
	mgr := newManager(cfg)
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	require.True(t, mgr.add(c))
	markTestAuthenticated(c, "dev1")
	_, _ = mgr.bindDevice("dev1", c)

	mgr.Dispatch(cfg.commandChannel("dev1"), []byte(`{"message_type":1,"payload":{"big":true}}`))
	require.Equal(t, int64(1), mgr.stats().CommandsDropped)
	require.Empty(t, c.writeCh)
}

func TestManagerDispatchAuthResponseIsolation(t *testing.T) {
	cfg := testConfig()
	mgr := newManager(cfg)
	c := newUnitConnection(cfg, mgr, &fakePublisher{}, &fakeSubscriber{})
	require.True(t, mgr.add(c))
	require.True(t, c.session.markAuthenticating())

	// Missing success is an invalid response and must not change the state.
	mgr.Dispatch(cfg.responseChannel("cid"), []byte(`{"connection_id":"cid","payload":{}}`))
	require.Equal(t, int64(1), mgr.stats().InvalidAuthResponses)
	require.Equal(t, sessionStateAuthenticating, c.session.stateValue())

	// Response published on a channel which does not match its connection id.
	mgr.Dispatch(cfg.responseChannel("other"), []byte(`{"connection_id":"cid","success":false}`))
	require.Equal(t, int64(2), mgr.stats().InvalidAuthResponses)
	require.Equal(t, sessionStateAuthenticating, c.session.stateValue())

	// Unknown connection id.
	mgr.Dispatch(cfg.responseChannel("missing"), []byte(`{"connection_id":"missing","success":false}`))
	require.Equal(t, int64(3), mgr.stats().InvalidAuthResponses)
	require.Equal(t, sessionStateAuthenticating, c.session.stateValue())
}
