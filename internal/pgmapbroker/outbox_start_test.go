//go:build integration

package pgmapbroker

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/pgshard"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

const startTestShards = 4

// newStartTestMapBroker creates a broker with its schema. The test starts it.
func newStartTestMapBroker(t *testing.T, conf PostgresMapBrokerConfig) *PostgresMapBroker {
	t.Helper()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	conf.DSN = getPostgresConnString(t)
	conf.NumShards = startTestShards
	conf.BinaryData = true
	conf.Outbox.PollInterval = 10 * time.Millisecond
	conf.Outbox.AdvisoryLockRetryInterval = 50 * time.Millisecond
	conf.Outbox.AdvisoryLockBaseID = rand.Int64N(1 << 40)
	e, err := NewPostgresMapBroker(node, conf)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = e.Close(context.Background())
		_ = node.Shutdown(context.Background())
	})
	require.NoError(t, e.EnsureSchema(context.Background()))
	return e
}

// channelRecorder returns a handler passing the channels of delivered
// publications to a channel.
func channelRecorder(published chan string) *testBrokerEventHandler {
	return &testBrokerEventHandler{
		HandlePublicationFunc: func(ch string, _ *centrifuge.Publication, _ centrifuge.StreamPosition, _ bool, _ *centrifuge.Publication) error {
			published <- ch
			return nil
		},
	}
}

func requireDelivered(t *testing.T, published <-chan string, channel string) {
	t.Helper()
	select {
	case ch := <-published:
		require.Equal(t, channel, ch)
	case <-time.After(10 * time.Second):
		t.Fatal("publication was not delivered")
	}
}

// A publication of a transaction which is open while a node starts must be
// delivered once committed, also when a publication with a higher id was
// committed in another shard before the start.
func TestPostgresMapBroker_OpenTransactionAtStart(t *testing.T) {
	t.Parallel()
	for _, fanout := range []bool{false, true} {
		t.Run(fmt.Sprintf("fanout=%v", fanout), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			published := make(chan string, 16)
			var conf PostgresMapBrokerConfig
			if fanout {
				conf.Broker = &fanoutRecorder{published: published}
			}
			e := newStartTestMapBroker(t, conf)
			open, other := "open", "other"
			for i := 0; pgshard.Of(other, startTestShards) == pgshard.Of(open, startTestShards); i++ {
				other = fmt.Sprintf("other%d", i)
			}
			publish := fmt.Sprintf("SELECT * FROM %s($1, 'key', 'x', p_num_shards => $2)", e.names.publish)

			tx, err := e.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, publish, open, startTestShards)
			require.NoError(t, err)
			_, err = e.pool.Exec(ctx, publish, other, startTestShards)
			require.NoError(t, err)

			require.NoError(t, e.RegisterEventHandler(channelRecorder(published)))
			if fanout {
				// These workers read their cursors once they hold the locks.
				require.Eventually(t, func() bool {
					for i := range e.workersInitialized {
						if !e.workersInitialized[i].Load() {
							return false
						}
					}
					return true
				}, 10*time.Second, 10*time.Millisecond)
			}
			require.NoError(t, tx.Commit(ctx))
			requireDelivered(t, published, open)
		})
	}
}

// A node which can't read the start cursors must not start: from cursor 0 it
// would deliver all the rows kept in the table.
func TestPostgresMapBroker_StartFailsWithoutCursor(t *testing.T) {
	t.Parallel()
	e := newStartTestMapBroker(t, PostgresMapBrokerConfig{})
	e.pool.Close()
	require.ErrorContains(t, e.RegisterEventHandler(&testBrokerEventHandler{}), "init outbox cursor")
}
