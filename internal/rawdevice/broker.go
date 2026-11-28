package rawdevice

import (
	"context"
	"sync"

	"github.com/centrifugal/centrifuge"
)

// brokerDecorator wraps the engine broker so raw device publications can be
// observed on their way to the node. It also reference-counts subscriptions
// because several raw device connections may subscribe to the same channel.
type brokerDecorator struct {
	underlying centrifuge.Broker
	sink       publicationSink

	refsMu sync.Mutex
	refs   map[string]int

	handlerMu sync.RWMutex
	handler   centrifuge.BrokerEventHandler
	proxy     *handlerProxy

	closeOnce sync.Once
}

func newBrokerDecorator(underlying centrifuge.Broker, sink publicationSink) *brokerDecorator {
	return &brokerDecorator{
		underlying: underlying,
		sink:       sink,
		refs:       make(map[string]int),
	}
}

// RegisterBrokerEventHandler registers a proxy with the underlying broker and
// remembers the node handler to forward to.
func (d *brokerDecorator) RegisterBrokerEventHandler(h centrifuge.BrokerEventHandler) error {
	d.handlerMu.Lock()
	d.handler = h
	if d.proxy == nil {
		d.proxy = &handlerProxy{decorator: d}
	}
	proxy := d.proxy
	d.handlerMu.Unlock()
	return d.underlying.RegisterBrokerEventHandler(proxy)
}

func (d *brokerDecorator) eventHandler() centrifuge.BrokerEventHandler {
	d.handlerMu.RLock()
	defer d.handlerMu.RUnlock()
	return d.handler
}

func (d *brokerDecorator) Subscribe(channels ...string) error {
	d.refsMu.Lock()
	defer d.refsMu.Unlock()
	var toSubscribe []string
	for _, channel := range channels {
		if d.refs[channel] == 0 {
			toSubscribe = append(toSubscribe, channel)
		}
		d.refs[channel]++
	}
	if len(toSubscribe) == 0 {
		return nil
	}
	if err := d.underlying.Subscribe(toSubscribe...); err != nil {
		for _, channel := range toSubscribe {
			d.refs[channel]--
			if d.refs[channel] <= 0 {
				delete(d.refs, channel)
			}
		}
		return err
	}
	return nil
}

func (d *brokerDecorator) Unsubscribe(channels ...string) error {
	d.refsMu.Lock()
	defer d.refsMu.Unlock()
	var toUnsubscribe []string
	for _, channel := range channels {
		if d.refs[channel] <= 0 {
			continue
		}
		d.refs[channel]--
		if d.refs[channel] == 0 {
			delete(d.refs, channel)
			toUnsubscribe = append(toUnsubscribe, channel)
		}
	}
	if len(toUnsubscribe) == 0 {
		return nil
	}
	return d.underlying.Unsubscribe(toUnsubscribe...)
}

func (d *brokerDecorator) Publish(channel string, data []byte, opts centrifuge.PublishOptions) (centrifuge.PublishResult, error) {
	return d.underlying.Publish(channel, data, opts)
}

func (d *brokerDecorator) PublishJoin(channel string, clientInfo *centrifuge.ClientInfo) error {
	return d.underlying.PublishJoin(channel, clientInfo)
}

func (d *brokerDecorator) PublishLeave(channel string, clientInfo *centrifuge.ClientInfo) error {
	return d.underlying.PublishLeave(channel, clientInfo)
}

func (d *brokerDecorator) History(channel string, opts centrifuge.HistoryOptions) ([]*centrifuge.Publication, centrifuge.StreamPosition, error) {
	return d.underlying.History(channel, opts)
}

func (d *brokerDecorator) RemoveHistory(channel string) error {
	return d.underlying.RemoveHistory(channel)
}

// Close closes the underlying broker once. Repeated calls are no-ops.
func (d *brokerDecorator) Close(ctx context.Context) error {
	var err error
	d.closeOnce.Do(func() {
		if closer, ok := d.underlying.(centrifuge.Closer); ok {
			err = closer.Close(ctx)
		}
	})
	return err
}

// RegisterControlEventHandler delegates to the underlying controller when it
// has one. A memory broker has no controller, and control operations are safe
// no-ops in single-node mode.
func (d *brokerDecorator) RegisterControlEventHandler(h centrifuge.ControlEventHandler) error {
	if controller, ok := d.underlying.(centrifuge.Controller); ok {
		return controller.RegisterControlEventHandler(h)
	}
	return nil
}

func (d *brokerDecorator) PublishControl(data []byte, nodeID, shardKey string) error {
	if controller, ok := d.underlying.(centrifuge.Controller); ok {
		return controller.PublishControl(data, nodeID, shardKey)
	}
	return nil
}

// ReliableDelivery reports whether the underlying broker guarantees at least
// once delivery.
func (d *brokerDecorator) ReliableDelivery() bool {
	if reliable, ok := d.underlying.(interface{ ReliableDelivery() bool }); ok {
		return reliable.ReliableDelivery()
	}
	return false
}

// handlerProxy forwards broker callbacks to the node after giving the raw
// device manager a chance to consume publications. It deliberately implements
// only the BrokerEventHandler methods so type assertions on the underlying
// handler keep their original result.
type handlerProxy struct {
	decorator *brokerDecorator
}

func (p *handlerProxy) HandlePublication(channel string, pub *centrifuge.Publication, position centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error {
	if pub != nil {
		p.decorator.sink.Dispatch(channel, pub.Data)
	}
	handler := p.decorator.eventHandler()
	if handler == nil {
		return nil
	}
	return handler.HandlePublication(channel, pub, position, delta, prevPub)
}

func (p *handlerProxy) HandleJoin(channel string, clientInfo *centrifuge.ClientInfo) error {
	handler := p.decorator.eventHandler()
	if handler == nil {
		return nil
	}
	return handler.HandleJoin(channel, clientInfo)
}

func (p *handlerProxy) HandleLeave(channel string, clientInfo *centrifuge.ClientInfo) error {
	handler := p.decorator.eventHandler()
	if handler == nil {
		return nil
	}
	return handler.HandleLeave(channel, clientInfo)
}
