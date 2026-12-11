package natsbroker

import (
	"context"
	"sync"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/protocol"
	"github.com/nats-io/nats.go"
	"github.com/rs/zerolog/log"
)

var _ centrifuge.PresenceManager = (*PresenceManager)(nil)

// PresenceManager keeps presence in node memory (as centrifuge's
// MemoryPresenceManager: presence is per node) and delivers join/leave to
// every node over Nats, on the broker's connection. The memory manager decides
// a join/leave together with the presence change; it is then published on the
// channel's presence subject, which nodes with join/leave receivers subscribe.
type PresenceManager struct {
	broker *NatsBroker
	memory *centrifuge.MemoryPresenceManager

	subsMu  sync.Mutex
	subs    map[string]*nats.Subscription
	handler centrifuge.PresenceEventHandler
}

// NewPresenceManager creates a PresenceManager which publishes and receives
// join/leave over the broker's Nats connection.
func NewPresenceManager(n *centrifuge.Node, b *NatsBroker, ordered func(string) bool) (*PresenceManager, error) {
	memory, err := centrifuge.NewMemoryPresenceManager(n, centrifuge.MemoryPresenceManagerConfig{OrderedPresence: ordered})
	if err != nil {
		return nil, err
	}
	return &PresenceManager{broker: b, memory: memory, subs: map[string]*nats.Subscription{}}, nil
}

func (m *PresenceManager) subject(ch string) string {
	return m.broker.config.Prefix + ".presence." + ch
}

// RegisterEventHandler - see centrifuge.PresenceManager.
func (m *PresenceManager) RegisterEventHandler(h centrifuge.PresenceEventHandler) error {
	if err := m.broker.initConnection(); err != nil {
		return err
	}
	m.handler = h
	return m.memory.RegisterEventHandler(natsPresencePublisher{m: m})
}

// Subscribe - see centrifuge.PresenceManager.
func (m *PresenceManager) Subscribe(channels ...string) error {
	if m.broker.config.RawMode.Enabled {
		return nil
	}
	m.subsMu.Lock()
	defer m.subsMu.Unlock()
	for _, ch := range channels {
		if !m.broker.IsSupportedSubscribeChannel(ch) {
			return centrifuge.ErrorBadRequest
		}
		if _, ok := m.subs[ch]; ok {
			continue
		}
		sub, err := m.broker.nc.Subscribe(m.subject(ch), m.handleMessage)
		if err != nil {
			return err
		}
		m.subs[ch] = sub
	}
	return nil
}

// Unsubscribe - see centrifuge.PresenceManager.
func (m *PresenceManager) Unsubscribe(channels ...string) error {
	m.subsMu.Lock()
	defer m.subsMu.Unlock()
	for _, ch := range channels {
		if sub, ok := m.subs[ch]; ok {
			if err := sub.Unsubscribe(); err != nil {
				return err
			}
			delete(m.subs, ch)
		}
	}
	return nil
}

func (m *PresenceManager) handleMessage(msg *nats.Msg) {
	var push protocol.Push
	if err := push.UnmarshalCF(msg.Data); err != nil {
		log.Error().Err(err).Msg("error unmarshal presence push from Nats")
		return
	}
	switch {
	case push.Join != nil:
		_ = m.handler.HandleJoin(push.Channel, infoFromProto(push.Join.Info))
	case push.Leave != nil:
		_ = m.handler.HandleLeave(push.Channel, infoFromProto(push.Leave.Info))
	}
}

// AddPresence - see centrifuge.PresenceManager. The join, if any, goes out
// over Nats through natsPresencePublisher.
func (m *PresenceManager) AddPresence(ctx context.Context, ch string, info *centrifuge.ClientInfo, opts centrifuge.AddPresenceOptions) (centrifuge.AddPresenceResult, error) {
	if m.broker.config.RawMode.Enabled {
		opts.EmitJoin = false
	}
	return m.memory.AddPresence(ctx, ch, info, opts)
}

// RemovePresence - see centrifuge.PresenceManager.
func (m *PresenceManager) RemovePresence(ctx context.Context, ch string, info *centrifuge.ClientInfo, opts centrifuge.RemovePresenceOptions) (centrifuge.RemovePresenceResult, error) {
	if m.broker.config.RawMode.Enabled {
		opts.EmitLeave = false
	}
	return m.memory.RemovePresence(ctx, ch, info, opts)
}

// Presence - see centrifuge.PresenceManager.
func (m *PresenceManager) Presence(ctx context.Context, ch string, opts centrifuge.PresenceOptions) (centrifuge.PresenceResult, error) {
	return m.memory.Presence(ctx, ch, opts)
}

// PresenceStats - see centrifuge.PresenceManager.
func (m *PresenceManager) PresenceStats(ctx context.Context, ch string) (centrifuge.PresenceStats, error) {
	return m.memory.PresenceStats(ctx, ch)
}

// Close unsubscribes the presence subjects (the connection is the broker's).
func (m *PresenceManager) Close(_ context.Context) error {
	m.subsMu.Lock()
	defer m.subsMu.Unlock()
	for ch, sub := range m.subs {
		_ = sub.Unsubscribe()
		delete(m.subs, ch)
	}
	return nil
}

// natsPresencePublisher publishes the join/leave the memory manager decides.
type natsPresencePublisher struct{ m *PresenceManager }

func (p natsPresencePublisher) HandleJoin(ch string, info *centrifuge.ClientInfo) error {
	return p.publish(&protocol.Push{Channel: ch, Join: &protocol.Join{Info: infoToProto(info)}})
}

func (p natsPresencePublisher) HandleLeave(ch string, info *centrifuge.ClientInfo) error {
	return p.publish(&protocol.Push{Channel: ch, Leave: &protocol.Leave{Info: infoToProto(info)}})
}

func (p natsPresencePublisher) publish(push *protocol.Push) error {
	data, err := push.MarshalCF()
	if err != nil {
		return err
	}
	return p.m.broker.nc.Publish(p.m.subject(push.Channel), data)
}
