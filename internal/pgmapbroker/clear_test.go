//go:build integration

package pgmapbroker

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/pgshard"
	"github.com/centrifugal/centrifugo/v6/internal/tools"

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

// requireCleared checks that Clear left nothing but its marker in the stream.
func requireCleared(t *testing.T, e *PostgresMapBroker, channel string, markers int) {
	t.Helper()
	var rows, found int
	require.NoError(t, e.pool.QueryRow(context.Background(), fmt.Sprintf(
		"SELECT count(*), count(*) FILTER (WHERE key = '' AND removed) FROM %s WHERE channel = $1", e.names.stream),
		channel).Scan(&rows, &found))
	require.Equal(t, markers, rows, "rows in the stream")
	require.Equal(t, markers, found, "markers in the stream")
	for _, table := range []string{e.names.state, e.names.meta, e.names.removed, e.names.idempotency} {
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
	requireCleared(t, e, channel, 1)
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
	requireCleared(t, e, channel, 1)
}

// clientTransport passes on what the server sends to a client.
type clientTransport struct {
	*tools.TestTransport
	out chan string
}

func (t *clientTransport) Write(message []byte) error { return t.WriteMany(message) }

func (t *clientTransport) WriteMany(messages ...[]byte) error {
	for _, m := range messages {
		t.out <- string(m)
	}
	return nil
}

type testMapClient struct {
	t      *testing.T
	client *centrifuge.Client
	out    chan string
}

func connectMapClient(t *testing.T, node *centrifuge.Node) *testMapClient {
	t.Helper()
	transport := &clientTransport{TestTransport: tools.NewTestTransport(), out: make(chan string, 100)}
	client, closeFn, err := centrifuge.NewClient(
		centrifuge.SetCredentials(context.Background(), &centrifuge.Credentials{UserID: "user"}), node, transport)
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	c := &testMapClient{t: t, client: client, out: transport.out}
	require.Contains(t, c.send(`{"id":1,"connect":{}}`), `"connect"`)
	return c
}

func (c *testMapClient) send(command string) string {
	c.t.Helper()
	centrifuge.HandleReadFrame(c.client, strings.NewReader(command), 65536)
	return c.next()
}

func (c *testMapClient) next() string {
	c.t.Helper()
	select {
	case m := <-c.out:
		return m
	case <-time.After(10 * time.Second):
		require.Fail(c.t, "nothing sent to the client")
		return ""
	}
}

// newClearNode returns a running node which uses the broker for maps.
func newClearNode(t *testing.T, opts centrifuge.MapChannelOptions) (*centrifuge.Node, *PostgresMapBroker) {
	t.Helper()
	node, err := centrifuge.New(centrifuge.Config{Map: centrifuge.MapConfig{
		GetMapChannelOptions: func(string) centrifuge.MapChannelOptions { return opts },
	}})
	require.NoError(t, err)
	node.OnConnect(func(client *centrifuge.Client) {
		client.OnSubscribe(func(_ centrifuge.SubscribeEvent, cb centrifuge.SubscribeCallback) {
			cb(centrifuge.SubscribeReply{Options: centrifuge.SubscribeOptions{Type: centrifuge.SubscriptionTypeMap}}, nil)
		})
	})
	e, err := NewPostgresMapBroker(node, PostgresMapBrokerConfig{
		DSN: getPostgresConnString(t), NumShards: 4, BinaryData: true,
		Outbox: OutboxConfig{PollInterval: 10 * time.Millisecond, BatchSize: 100},
	})
	require.NoError(t, err)
	require.NoError(t, e.EnsureSchema(context.Background()))
	node.SetMapBroker(e)
	require.NoError(t, node.Run())
	t.Cleanup(func() {
		_ = e.Close(context.Background())
		_ = node.Shutdown(context.Background())
	})
	return node, e
}

const mapStateCommand = `{"id":2,"subscribe":{"channel":"clear_live","type":1,"phase":2}}`

// A connected subscriber must learn about Clear without a later publication, and
// what tells it must not reach the client or later subscribers as a publication.
func TestPostgresMapBroker_ClearResyncsSubscribers(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string]centrifuge.MapChannelOptions{"recoverable": recoverableMap, "persistent": persistentMap} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			const channel = "clear_live"
			node, e := newClearNode(t, opts)
			before, err := e.Publish(ctx, channel, "key1", centrifuge.MapPublishOptions{Data: []byte(`{}`)})
			require.NoError(t, err)

			c := connectMapClient(t, node)
			require.Contains(t, c.send(mapStateCommand), `"key":"key1"`)
			require.NoError(t, e.Clear(ctx, channel, centrifuge.MapClearOptions{}))
			got := c.next()
			for strings.Contains(got, `"offset":1,"key":"key1"`) { // The publication, if the worker was late with it.
				got = c.next()
			}
			require.Contains(t, got, `"unsubscribe":{"code":2500`)
			requireCleared(t, e, channel, 1)

			// The position from before is not recovered, and the new state is empty.
			recoverCommand := func(sp centrifuge.StreamPosition) string {
				return fmt.Sprintf(`{"id":3,"subscribe":{"channel":%q,"type":1,"recover":true,"epoch":%q,"offset":%d}}`,
					channel, sp.Epoch, sp.Offset)
			}
			require.Contains(t, c.send(recoverCommand(before.Position)), `"code":112`)
			reply := c.send(mapStateCommand)
			require.Contains(t, reply, `"subscribe"`)
			require.NotContains(t, reply, `"key"`)

			// Neither a live subscriber nor recovery sees anything but the new publication.
			start := mapStatePosition(t, e, channel)
			_, err = e.Publish(ctx, channel, "key2", centrifuge.MapPublishOptions{Data: []byte(`{}`)})
			require.NoError(t, err)
			require.Contains(t, c.next(), `"key":"key2"`)
			reply = connectMapClient(t, node).send(recoverCommand(start))
			require.Contains(t, reply, `"recovered":true`)
			require.Equal(t, 1, strings.Count(reply, `"key"`), reply)
			require.Contains(t, reply, `"key":"key2"`)
		})
	}
}

// Subscribers of an ephemeral map have no position, they would get the marker
// as a publication.
func TestPostgresMapBroker_ClearEphemeralHasNoMarker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newMapEpochBroker(t, ephemeralMap, centrifuge.Config{})
	const channel = "clear_ephemeral"
	_, err := e.Publish(ctx, channel, "key1", centrifuge.MapPublishOptions{Data: []byte("x")})
	require.NoError(t, err)
	require.NoError(t, e.Clear(ctx, channel, centrifuge.MapClearOptions{}))
	requireCleared(t, e, channel, 0)
}

// The marker wakes the worker of its shard as a publication does.
func TestPostgresMapBroker_ClearNotifies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	node, err := centrifuge.New(centrifuge.Config{Map: centrifuge.MapConfig{
		GetMapChannelOptions: func(string) centrifuge.MapChannelOptions { return recoverableMap },
	}})
	require.NoError(t, err)
	// NOTIFY channels are shared by the database: a prefix of its own keeps the
	// notifications of other tests out.
	e, err := NewPostgresMapBroker(node, PostgresMapBrokerConfig{
		DSN: getPostgresConnString(t), NumShards: 4, BinaryData: true,
		TablePrefix: fmt.Sprintf("clear_notify_%d", time.Now().UnixNano()%1_000_000_000),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = e.Close(ctx) })
	require.NoError(t, e.EnsureSchema(ctx))
	const channel = "clear_notify"
	conn, err := e.pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	_, err = conn.Exec(ctx, "LISTEN "+pgx.Identifier{e.names.notifyChannel}.Sanitize())
	require.NoError(t, err)
	require.NoError(t, e.Clear(ctx, channel, centrifuge.MapClearOptions{}))
	require.Equal(t, fmt.Sprint(pgshard.Of(channel, e.conf.NumShards)), nextNotifyPayload(t, conn.Conn()))
}
