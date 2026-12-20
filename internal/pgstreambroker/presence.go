package pgstreambroker

import (
	"context"

	"github.com/centrifugal/centrifuge"
)

var _ centrifuge.PresenceManager = (*PresenceManager)(nil)

// PresenceManager keeps presence in node memory (as centrifuge's
// MemoryPresenceManager: presence is per node) and delivers join/leave to
// every node through the broker's outbox: a join/leave the memory manager
// decides is written as a kind=1/kind=2 row, and every node's outbox poller
// hands it to the node. For a broker without an inner broker; with one,
// join/leave go through the presence manager of the inner broker's type.
type PresenceManager struct {
	broker *PostgresStreamBroker
	memory *centrifuge.MemoryPresenceManager
}

// NewPresenceManager creates a PresenceManager delivering join/leave through
// the broker's outbox.
func NewPresenceManager(n *centrifuge.Node, b *PostgresStreamBroker, ordered func(string) bool) (*PresenceManager, error) {
	memory, err := centrifuge.NewMemoryPresenceManager(n, centrifuge.MemoryPresenceManagerConfig{OrderedPresence: ordered})
	if err != nil {
		return nil, err
	}
	return &PresenceManager{broker: b, memory: memory}, nil
}

// RegisterEventHandler - see centrifuge.PresenceManager.
func (m *PresenceManager) RegisterEventHandler(h centrifuge.PresenceEventHandler) error {
	m.broker.presenceHandler.Store(&h)
	return m.memory.RegisterEventHandler(outboxPresencePublisher{b: m.broker})
}

// Subscribe is a no-op: every node reads every outbox row.
func (m *PresenceManager) Subscribe(_ ...string) error { return nil }

// Unsubscribe is a no-op, see Subscribe.
func (m *PresenceManager) Unsubscribe(_ ...string) error { return nil }

// AddPresence - see centrifuge.PresenceManager.
func (m *PresenceManager) AddPresence(ctx context.Context, ch string, info *centrifuge.ClientInfo, opts centrifuge.AddPresenceOptions) (centrifuge.AddPresenceResult, error) {
	return m.memory.AddPresence(ctx, ch, info, opts)
}

// RemovePresence - see centrifuge.PresenceManager.
func (m *PresenceManager) RemovePresence(ctx context.Context, ch string, info *centrifuge.ClientInfo, opts centrifuge.RemovePresenceOptions) (centrifuge.RemovePresenceResult, error) {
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

// outboxPresencePublisher writes the join/leave the memory manager decides
// into the outbox.
type outboxPresencePublisher struct{ b *PostgresStreamBroker }

func (p outboxPresencePublisher) HandleJoin(ch string, info *centrifuge.ClientInfo) error {
	return p.b.publishJoinViaHistory(ch, info)
}

func (p outboxPresencePublisher) HandleLeave(ch string, info *centrifuge.ClientInfo) error {
	return p.b.publishLeaveViaHistory(ch, info)
}

// InnerBroker returns the broker for PUB/SUB fan-out (Config.Broker), nil
// without one. With one, join/leave go through the presence manager of its
// type, not through the outbox.
func (e *PostgresStreamBroker) InnerBroker() centrifuge.Broker {
	return e.conf.Broker
}
