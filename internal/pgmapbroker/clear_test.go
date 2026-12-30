//go:build integration

package pgmapbroker

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// publishInTx publishes a key to a channel in the transaction of an application.
func publishInTx(e *PostgresMapBroker, tx pgx.Tx, channel, key string) error {
	_, err := tx.Exec(context.Background(), fmt.Sprintf(
		"SELECT * FROM %s($1, $2, 'x', p_idempotency_key => $2, p_num_shards => $3)", e.names.publish),
		channel, key, e.conf.NumShards)
	return err
}

// clearBlockedBy starts Clear and returns once it waits for a lock tx holds.
func clearBlockedBy(t *testing.T, e *PostgresMapBroker, tx pgx.Tx, channel string) <-chan error {
	t.Helper()
	ctx := context.Background()
	done := make(chan error, 1)
	go func() { done <- e.Clear(ctx, channel, centrifuge.MapClearOptions{}) }()
	pid := tx.Conn().PgConn().PID()
	require.Eventually(t, func() bool {
		var blocked bool
		err := e.pool.QueryRow(ctx,
			"SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))", pid).Scan(&blocked)
		return err == nil && blocked
	}, 10*time.Second, 10*time.Millisecond, "Clear does not wait for the transaction")
	return done
}

func requireNoRows(t *testing.T, e *PostgresMapBroker, channel string) {
	t.Helper()
	for _, table := range []string{e.names.stream, e.names.state, e.names.meta, e.names.removed, e.names.idempotency} {
		var n int
		require.NoError(t, e.pool.QueryRow(context.Background(),
			fmt.Sprintf("SELECT count(*) FROM %s WHERE channel = $1", table), channel).Scan(&n))
		require.Zero(t, n, "rows left in %s", table)
	}
}

// Clear must not deadlock with a transaction publishing several keys to the
// channel: PostgreSQL would abort one of them.
func TestPostgresMapBroker_ClearDoesNotDeadlockWithPublish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newMapEpochBroker(t, recoverableMap, centrifuge.Config{})
	const channel = "clear_deadlock"
	_, err := e.Publish(ctx, channel, "key1", centrifuge.MapPublishOptions{Data: []byte("x")})
	require.NoError(t, err)

	tx, err := e.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, publishInTx(e, tx, channel, "key2"))
	done := clearBlockedBy(t, e, tx, channel)
	require.NoError(t, publishInTx(e, tx, channel, "key1"))
	require.NoError(t, tx.Commit(ctx))
	require.NoError(t, <-done)
	requireNoRows(t, e, channel)
}

// Clear must also delete what a publish in progress commits while Clear waits
// for it, here a key the channel did not have.
func TestPostgresMapBroker_ClearDeletesPublishInProgress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newMapEpochBroker(t, recoverableMap, centrifuge.Config{})
	const channel = "clear_in_progress"
	_, err := e.Publish(ctx, channel, "key1", centrifuge.MapPublishOptions{Data: []byte("x")})
	require.NoError(t, err)

	tx, err := e.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, publishInTx(e, tx, channel, "key2"))
	done := clearBlockedBy(t, e, tx, channel)
	require.NoError(t, tx.Commit(ctx))
	require.NoError(t, <-done)
	requireNoRows(t, e, channel)
}
