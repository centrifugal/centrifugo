package rawdevice

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

type fakeBroker struct {
	mu sync.Mutex

	subscribed   []string
	unsubscribed []string
	subscribeErr error

	published    []publishedMessage
	publishJoins int
	publishLvs   int
	historyCalls int
	removeCalls  int

	handler  centrifuge.BrokerEventHandler
	closed   int
	reliable bool
}

func (b *fakeBroker) RegisterBrokerEventHandler(h centrifuge.BrokerEventHandler) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handler = h
	return nil
}

func (b *fakeBroker) Subscribe(channels ...string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subscribeErr != nil {
		return b.subscribeErr
	}
	b.subscribed = append(b.subscribed, channels...)
	return nil
}

func (b *fakeBroker) Unsubscribe(channels ...string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unsubscribed = append(b.unsubscribed, channels...)
	return nil
}

func (b *fakeBroker) Publish(channel string, data []byte, _ centrifuge.PublishOptions) (centrifuge.PublishResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.published = append(b.published, publishedMessage{channel: channel, data: append([]byte(nil), data...)})
	return centrifuge.PublishResult{}, nil
}

func (b *fakeBroker) PublishJoin(_ string, _ *centrifuge.ClientInfo) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.publishJoins++
	return nil
}

func (b *fakeBroker) PublishLeave(_ string, _ *centrifuge.ClientInfo) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.publishLvs++
	return nil
}

func (b *fakeBroker) History(_ string, _ centrifuge.HistoryOptions) ([]*centrifuge.Publication, centrifuge.StreamPosition, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.historyCalls++
	return nil, centrifuge.StreamPosition{}, nil
}

func (b *fakeBroker) RemoveHistory(_ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeCalls++
	return nil
}

func (b *fakeBroker) Close(_ context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed++
	return nil
}

func (b *fakeBroker) ReliableDelivery() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reliable
}

type recordingSink struct {
	mu           sync.Mutex
	publications []publishedMessage
}

func (s *recordingSink) Dispatch(channel string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publications = append(s.publications, publishedMessage{channel: channel, data: append([]byte(nil), data...)})
}

type fakeEventHandler struct {
	publications []publishedMessage
	joins        int
	leaves       int
}

func (h *fakeEventHandler) HandlePublication(channel string, pub *centrifuge.Publication, _ centrifuge.StreamPosition, _ bool, _ *centrifuge.Publication) error {
	h.publications = append(h.publications, publishedMessage{channel: channel, data: append([]byte(nil), pub.Data...)})
	return nil
}

func (h *fakeEventHandler) HandleJoin(_ string, _ *centrifuge.ClientInfo) error {
	h.joins++
	return nil
}

func (h *fakeEventHandler) HandleLeave(_ string, _ *centrifuge.ClientInfo) error {
	h.leaves++
	return nil
}

func TestBrokerDecoratorReferenceCounting(t *testing.T) {
	underlying := &fakeBroker{}
	d := newBrokerDecorator(underlying, &recordingSink{})

	require.NoError(t, d.Subscribe("a", "b"))
	require.Equal(t, []string{"a", "b"}, underlying.subscribed)

	require.NoError(t, d.Subscribe("a"))
	require.Equal(t, []string{"a", "b"}, underlying.subscribed)

	require.NoError(t, d.Unsubscribe("a"))
	require.Empty(t, underlying.unsubscribed)

	require.NoError(t, d.Unsubscribe("a"))
	require.Equal(t, []string{"a"}, underlying.unsubscribed)

	// Unsubscribing an absent channel must not reach the underlying broker or
	// drive the counter negative.
	require.NoError(t, d.Unsubscribe("a"))
	require.Equal(t, []string{"a"}, underlying.unsubscribed)

	require.NoError(t, d.Unsubscribe("b"))
	require.Equal(t, []string{"a", "b"}, underlying.unsubscribed)
}

func TestBrokerDecoratorSubscribeRollback(t *testing.T) {
	underlying := &fakeBroker{subscribeErr: errors.New("boom")}
	d := newBrokerDecorator(underlying, &recordingSink{})
	require.Error(t, d.Subscribe("a"))

	underlying.mu.Lock()
	underlying.subscribeErr = nil
	underlying.mu.Unlock()

	require.NoError(t, d.Subscribe("a"))
	require.Equal(t, []string{"a"}, underlying.subscribed)
}

func TestBrokerDecoratorDispatchesBeforeForwarding(t *testing.T) {
	underlying := &fakeBroker{}
	sink := &recordingSink{}
	d := newBrokerDecorator(underlying, sink)
	nodeHandler := &fakeEventHandler{}
	require.NoError(t, d.RegisterBrokerEventHandler(nodeHandler))

	underlying.mu.Lock()
	proxy := underlying.handler
	underlying.mu.Unlock()
	require.NotNil(t, proxy)

	pub := &centrifuge.Publication{Data: []byte(`{"connection_id":"cid"}`)}
	require.NoError(t, proxy.HandlePublication("ch", pub, centrifuge.StreamPosition{}, false, nil))
	require.Len(t, sink.publications, 1)
	require.Equal(t, "ch", sink.publications[0].channel)
	require.Equal(t, `{"connection_id":"cid"}`, string(sink.publications[0].data))
	require.Len(t, nodeHandler.publications, 1)
	require.Equal(t, "ch", nodeHandler.publications[0].channel)

	require.NoError(t, proxy.HandleJoin("ch", &centrifuge.ClientInfo{}))
	require.NoError(t, proxy.HandleLeave("ch", &centrifuge.ClientInfo{}))
	require.Equal(t, 1, nodeHandler.joins)
	require.Equal(t, 1, nodeHandler.leaves)
}

func TestBrokerDecoratorWithoutNodeHandler(t *testing.T) {
	underlying := &fakeBroker{}
	sink := &recordingSink{}
	d := newBrokerDecorator(underlying, sink)
	proxy := &handlerProxy{decorator: d}

	pub := &centrifuge.Publication{Data: []byte(`{}`)}
	require.NoError(t, proxy.HandlePublication("ch", pub, centrifuge.StreamPosition{}, false, nil))
	require.NoError(t, proxy.HandleJoin("ch", &centrifuge.ClientInfo{}))
	require.NoError(t, proxy.HandleLeave("ch", &centrifuge.ClientInfo{}))
	require.Len(t, sink.publications, 1)
}

func TestBrokerDecoratorDelegation(t *testing.T) {
	underlying := &fakeBroker{reliable: true}
	d := newBrokerDecorator(underlying, &recordingSink{})

	_, err := d.Publish("ch", []byte(`{"x":1}`), centrifuge.PublishOptions{})
	require.NoError(t, err)
	require.Len(t, underlying.published, 1)
	require.Equal(t, "ch", underlying.published[0].channel)

	require.NoError(t, d.PublishJoin("ch", nil))
	require.NoError(t, d.PublishLeave("ch", nil))
	require.Equal(t, 1, underlying.publishJoins)
	require.Equal(t, 1, underlying.publishLvs)

	_, _, err = d.History("ch", centrifuge.HistoryOptions{})
	require.NoError(t, err)
	require.NoError(t, d.RemoveHistory("ch"))
	require.Equal(t, 1, underlying.historyCalls)
	require.Equal(t, 1, underlying.removeCalls)

	require.True(t, d.ReliableDelivery())

	// The fake broker is not a Controller: control operations are safe no-ops.
	require.NoError(t, d.RegisterControlEventHandler(nil))
	require.NoError(t, d.PublishControl([]byte(`{}`), "node", ""))

	// Closer is delegated once.
	require.NoError(t, d.Close(context.Background()))
	require.NoError(t, d.Close(context.Background()))
	underlying.mu.Lock()
	closed := underlying.closed
	underlying.mu.Unlock()
	require.Equal(t, 1, closed)
}
