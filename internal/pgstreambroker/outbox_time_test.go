//go:build integration

package pgstreambroker

import (
	"context"
	"fmt"
	"testing"

	"github.com/centrifugal/centrifuge"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// Publications come from the outbox with the time they were published at: it is
// what the PUB/SUB lag metrics and the max time lag check use.
func TestPostgresStreamBroker_OutboxPublicationTime(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]pgx.QueryExecMode{
		"binary": pgx.QueryExecModeCacheStatement,
		"text":   pgx.QueryExecModeSimpleProtocol,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			node, err := centrifuge.New(centrifuge.Config{})
			require.NoError(t, err)
			e, err := NewPostgresStreamBroker(node, PostgresStreamBrokerConfig{
				DSN:                    getPostgresConnString(t),
				NumShards:              1,
				BinaryData:             true,
				PartitionLookaheadDays: 1,
				PartitionRetentionDays: 1,
				Outbox:                 OutboxConfig{BatchSize: 100},
			})
			require.NoError(t, err)
			// Workers are not started: the test processes the batch itself.
			t.Cleanup(e.pool.Close)
			require.NoError(t, e.EnsureSchema(ctx))
			var times []int64
			e.eventHandler = &testBrokerEventHandler{
				HandlePublicationFunc: func(_ string, pub *centrifuge.Publication, _ centrifuge.StreamPosition, _ bool, _ *centrifuge.Publication) error {
					times = append(times, pub.Time)
					return nil
				},
			}

			_, err = e.Publish(ctx, "ch", []byte("1"), centrifuge.PublishOptions{})
			require.NoError(t, err)

			poolConf := e.pool.Config()
			poolConf.ConnConfig.DefaultQueryExecMode = mode
			pool, err := pgxpool.NewWithConfig(ctx, poolConf)
			require.NoError(t, err)
			t.Cleanup(pool.Close)

			var want int64
			require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(
				`SELECT floor(extract(epoch FROM created_at) * 1000)::bigint FROM %s WHERE channel = 'ch'`, e.names.stream,
			)).Scan(&want))
			require.NotZero(t, want)

			n, _, err := e.processOutboxBatch(ctx, pool, 0, []int{0})
			require.NoError(t, err)
			require.Equal(t, 1, n)
			require.Equal(t, []int64{want}, times)
		})
	}
}
