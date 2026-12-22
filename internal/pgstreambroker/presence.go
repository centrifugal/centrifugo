package pgstreambroker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/centrifugal/centrifuge"
	"github.com/jackc/pgx/v5/pgconn"
)

var _ centrifuge.PresenceManager = (*PresenceManager)(nil)

// PresenceManager keeps presence in node memory (as centrifuge's
// MemoryPresenceManager: presence is per node) and delivers join/leave to
// every node through the broker's outbox: a join/leave the memory manager
// decides is written as a kind=1/kind=2 row, and every node's outbox poller
// hands it to the node. A call returns once its row is written, or with the
// error of the write, but the memory manager only queues the row
// (joinLeaveWriter): it decides under a lock channels share. For a broker without an inner broker; with one,
// join/leave go through the presence manager of the inner broker's type.
type PresenceManager struct {
	broker *PostgresStreamBroker
	memory *centrifuge.MemoryPresenceManager
	writer *joinLeaveWriter
}

// NewPresenceManager creates a PresenceManager delivering join/leave through
// the broker's outbox.
func NewPresenceManager(n *centrifuge.Node, b *PostgresStreamBroker, ordered func(string) bool) (*PresenceManager, error) {
	memory, err := centrifuge.NewMemoryPresenceManager(n, centrifuge.MemoryPresenceManagerConfig{OrderedPresence: ordered})
	if err != nil {
		return nil, err
	}
	return &PresenceManager{broker: b, memory: memory, writer: newJoinLeaveWriter(b.writeJoinLeaves)}, nil
}

// RegisterEventHandler - see centrifuge.PresenceManager.
func (m *PresenceManager) RegisterEventHandler(h centrifuge.PresenceEventHandler) error {
	m.broker.presenceHandler.Store(&h)
	return m.memory.RegisterEventHandler(outboxPresencePublisher{w: m.writer, binary: m.broker.conf.BinaryData})
}

// Subscribe is a no-op: every node reads every outbox row.
func (m *PresenceManager) Subscribe(_ ...string) error { return nil }

// Unsubscribe is a no-op, see Subscribe.
func (m *PresenceManager) Unsubscribe(_ ...string) error { return nil }

// AddPresence - see centrifuge.PresenceManager.
func (m *PresenceManager) AddPresence(ctx context.Context, ch string, info *centrifuge.ClientInfo, opts centrifuge.AddPresenceOptions) (centrifuge.AddPresenceResult, error) {
	if !opts.EmitJoin {
		return m.memory.AddPresence(ctx, ch, info, opts)
	}
	info = callInfo(info)
	res, err := m.memory.AddPresence(ctx, ch, info, opts)
	if err == nil && res.Joined {
		if err = m.writer.wait(info); err != nil {
			res.Joined = false
		}
	}
	return res, err
}

// RemovePresence - see centrifuge.PresenceManager.
func (m *PresenceManager) RemovePresence(ctx context.Context, ch string, info *centrifuge.ClientInfo, opts centrifuge.RemovePresenceOptions) (centrifuge.RemovePresenceResult, error) {
	if !opts.EmitLeave {
		return m.memory.RemovePresence(ctx, ch, info, opts)
	}
	info = callInfo(info)
	res, err := m.memory.RemovePresence(ctx, ch, info, opts)
	if err == nil && res.Left {
		if err = m.writer.wait(info); err != nil {
			res.Left = false
		}
	}
	return res, err
}

// Presence - see centrifuge.PresenceManager.
func (m *PresenceManager) Presence(ctx context.Context, ch string, opts centrifuge.PresenceOptions) (centrifuge.PresenceResult, error) {
	return m.memory.Presence(ctx, ch, opts)
}

// PresenceStats - see centrifuge.PresenceManager.
func (m *PresenceManager) PresenceStats(ctx context.Context, ch string) (centrifuge.PresenceStats, error) {
	return m.memory.PresenceStats(ctx, ch)
}

// callInfo copies info: the pointer tells the row of this call (see
// joinLeaveWriter.wait) from the ones of other calls with the same info.
func callInfo(info *centrifuge.ClientInfo) *centrifuge.ClientInfo {
	own := *info
	return &own
}

// outboxPresencePublisher queues the join/leave the memory manager decides
// for the outbox, in the order decided.
type outboxPresencePublisher struct {
	w      *joinLeaveWriter
	binary bool
}

func (p outboxPresencePublisher) HandleJoin(ch string, info *centrifuge.ClientInfo) error {
	return p.enqueue(false, ch, info)
}

func (p outboxPresencePublisher) HandleLeave(ch string, info *centrifuge.ClientInfo) error {
	return p.enqueue(true, ch, info)
}

func (p outboxPresencePublisher) enqueue(leave bool, ch string, info *centrifuge.ClientInfo) error {
	if !p.binary {
		// It can't be written to a JSONB column: refused here, not in a batch
		// with the rows of other clients.
		for _, b := range [][]byte{info.ConnInfo, info.ChanInfo} {
			if b != nil && !json.Valid(b) {
				return errors.New("postgres stream broker: write join/leave: client info is not valid JSON")
			}
		}
	}
	p.w.enqueue(&joinLeave{leave: leave, ch: ch, info: info, done: make(chan struct{})})
	return nil
}

// maxJoinLeaveBatch is the most join/leaves written in one transaction.
const maxJoinLeaveBatch = 256

// joinLeave is a join or leave to write.
type joinLeave struct {
	leave bool
	ch    string
	info  *centrifuge.ClientInfo
	err   error // set before done is closed.
	done  chan struct{}
}

// joinLeaveWriter writes the join/leaves of a channel in the order queued. A
// channel has one write in flight: what is queued meanwhile goes together in
// the next one, so the rate of a channel is not bound by the round trip to
// PostgreSQL. Channels are written concurrently, up to the size of the pool.
type joinLeaveWriter struct {
	write func(ctx context.Context, items []*joinLeave) error

	mu sync.Mutex
	// queues has the channels being written: what waits for the next write.
	queues map[string][]*joinLeave
	// calls has the join/leaves whose calls have not taken them (wait).
	calls map[*centrifuge.ClientInfo]*joinLeave
}

func newJoinLeaveWriter(write func(ctx context.Context, items []*joinLeave) error) *joinLeaveWriter {
	return &joinLeaveWriter{
		write:  write,
		queues: map[string][]*joinLeave{},
		calls:  map[*centrifuge.ClientInfo]*joinLeave{},
	}
}

func (w *joinLeaveWriter) enqueue(it *joinLeave) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls[it.info] = it
	queue, writing := w.queues[it.ch]
	w.queues[it.ch] = append(queue, it)
	if !writing {
		go w.run(it.ch)
	}
}

// wait returns once the join/leave queued with info is written, with the
// error of its write.
func (w *joinLeaveWriter) wait(info *centrifuge.ClientInfo) error {
	w.mu.Lock()
	it := w.calls[info]
	delete(w.calls, info)
	w.mu.Unlock()
	if it == nil {
		return nil
	}
	<-it.done
	return it.err
}

// run writes the queue of ch until it is empty.
func (w *joinLeaveWriter) run(ch string) {
	for {
		w.mu.Lock()
		items := w.queues[ch]
		if len(items) == 0 {
			delete(w.queues, ch)
			w.mu.Unlock()
			return
		}
		if len(items) > maxJoinLeaveBatch {
			items = items[:maxJoinLeaveBatch:maxJoinLeaveBatch]
		}
		w.queues[ch] = w.queues[ch][len(items):]
		w.mu.Unlock()

		// The calls wait without their context, as the row must keep its place.
		ctx := context.Background()
		err := w.write(ctx, items)
		oneByOne := len(items) > 1 && isDataError(err)
		for _, it := range items {
			it.err = err
			if oneByOne {
				// Nothing was written because of the data of one of them.
				it.err = w.write(ctx, []*joinLeave{it})
			}
			close(it.done)
		}
	}
}

// isDataError reports whether PostgreSQL refused the data of a statement
// (class 22), so its transaction was rolled back.
func isDataError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, "22")
}

// InnerBroker returns the broker for PUB/SUB fan-out (Config.Broker), nil
// without one. With one, join/leave go through the presence manager of its
// type, not through the outbox.
func (e *PostgresStreamBroker) InnerBroker() centrifuge.Broker {
	return e.conf.Broker
}
