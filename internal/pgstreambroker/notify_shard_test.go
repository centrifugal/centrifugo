//go:build integration

package pgstreambroker

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/pgshard"

	"github.com/centrifugal/centrifuge"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// channelPerShard returns one channel name for each shard in [0, numShards).
func channelPerShard(prefix string, numShards int) []string {
	channels := make([]string, 0, numShards)
	seen := make(map[int]bool, numShards)
	for i := 0; len(channels) < numShards; i++ {
		ch := fmt.Sprintf("%s_%d", prefix, i)
		if shard := pgshard.Of(ch, numShards); !seen[shard] {
			seen[shard] = true
			channels = append(channels, ch)
		}
	}
	return channels
}

// With several shards, a NOTIFY must wake the worker owning the published
// channel, whichever shard that is. PollInterval is far above the time
// allowed for each delivery, so a delivery in time was NOTIFY-driven.
func TestPostgresStreamBroker_UseNotify_WakesWorkerOfAnyShard(t *testing.T) {
	t.Parallel()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)

	const numShards = 8
	e, err := NewPostgresStreamBroker(node, PostgresStreamBrokerConfig{
		DSN:                    getPostgresConnString(t),
		NumShards:              numShards,
		BinaryData:             true,
		CleanupInterval:        500 * time.Millisecond,
		PartitionLookaheadDays: 1,
		PartitionRetentionDays: 1,
		UseNotify:              true,
		Outbox: OutboxConfig{
			PollInterval: time.Minute,
			BatchSize:    100,
		},
	})
	require.NoError(t, err)

	ctx := context.Background()
	require.NoError(t, e.EnsureSchema(ctx))

	channels := channelPerShard("test_notify_any_shard", numShards)
	delivered := make(chan string, 4*numShards)
	handler := &testBrokerEventHandler{
		HandlePublicationFunc: func(ch string, pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error {
			select {
			case delivered <- ch:
			default:
			}
			return nil
		},
	}
	require.NoError(t, e.RegisterEventHandler(handler))
	require.NoError(t, node.Run())
	t.Cleanup(func() {
		_ = e.Close(ctx)
		_ = node.Shutdown(ctx)
	})

	require.Eventually(t, e.notifyListenerReady.Load,
		10*time.Second, 50*time.Millisecond,
		"notification listener did not bind LISTEN")

	// Two rounds: the first may be picked up by workers still in their
	// initial drain, the second finds every worker idle.
	for round := 1; round <= 2; round++ {
		for _, channel := range channels {
			_, err := e.Publish(context.Background(), channel, []byte("ping"), centrifuge.PublishOptions{
				HistoryTTL:  10 * time.Minute,
				HistorySize: 10,
			})
			require.NoError(t, err)
			select {
			case got := <-delivered:
				require.Equal(t, channel, got)
			case <-time.After(5 * time.Second):
				t.Fatalf("round %d: NOTIFY did not wake the worker of shard %d (channel %s) within 5s",
					round, pgshard.Of(channel, numShards), channel)
			}
		}
	}
}

// listenNotifications opens a connection listening on channel.
func listenNotifications(t *testing.T, dsn, channel string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(ctx, "LISTEN "+channel)
	require.NoError(t, err)
	return conn
}

func nextNotifyPayload(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	n, err := conn.WaitForNotification(ctx)
	require.NoError(t, err)
	return n.Payload
}

// A database at schema version 1 has functions that send an empty NOTIFY
// payload. EnsureSchema must bring it to the current version, whose functions
// send the shard id.
func TestPostgresStreamBroker_SchemaMigrationToV2_NotifyPayloadIsShard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)

	const numShards = 8
	dsn := getPostgresConnString(t)
	e, err := NewPostgresStreamBroker(node, PostgresStreamBrokerConfig{
		DSN:        dsn,
		NumShards:  numShards,
		BinaryData: true,
		// NOTIFY channels are shared by every schema of the database: a
		// prefix of its own keeps other tests' notifications out.
		TablePrefix:            fmt.Sprintf("notify_v2_%d", time.Now().UnixNano()%1_000_000_000),
		CleanupInterval:        time.Hour,
		PartitionLookaheadDays: 1,
		PartitionRetentionDays: 1,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = e.Close(ctx)
		_ = node.Shutdown(ctx)
	})
	require.NoError(t, e.EnsureSchema(ctx))

	toV1 := func() {
		for _, v := range []struct {
			prefix string
			binary bool
		}{{e.names.jsonbPrefix, false}, {e.names.binaryPrefix, true}} {
			_, funcs := splitSchemaSQL(renderSchema(v.prefix, v.binary))
			require.Equal(t, 3, strings.Count(funcs, "v_shard_id::text);"))
			old := strings.ReplaceAll(funcs, "v_shard_id::text);", "'');")
			for _, q := range []string{
				old,
				fmt.Sprintf("UPDATE %sschema_version SET schema_version = 1", v.prefix),
			} {
				_, err := e.pool.Exec(ctx, q)
				require.NoError(t, err)
			}
		}
	}

	conn := listenNotifications(t, dsn, e.names.notifyChannel)
	const channel = "notify_payload"
	shard := strconv.Itoa(pgshard.Of(channel, numShards))
	publish := func() string {
		_, err := e.Publish(context.Background(), channel, []byte("x"), centrifuge.PublishOptions{HistoryTTL: time.Minute, HistorySize: 10})
		require.NoError(t, err)
		return nextNotifyPayload(t, conn)
	}

	toV1()
	require.Equal(t, "", publish(), "version 1 functions")

	// The migration file alone, as applied by hand with skip_schema_init.
	for _, variant := range e.migrationVariants(schemaMigrations[2]) {
		_, err := e.pool.Exec(ctx, variant.SQL)
		require.NoError(t, err)
	}
	require.Equal(t, shard, publish(), "after migration 2")

	toV1()
	require.NoError(t, e.EnsureSchema(ctx))
	require.Equal(t, shard, publish(), "after EnsureSchema")
	for _, prefix := range []string{e.names.jsonbPrefix, e.names.binaryPrefix} {
		var version int
		require.NoError(t, e.pool.QueryRow(ctx, fmt.Sprintf("SELECT schema_version FROM %sschema_version WHERE id = 1", prefix)).Scan(&version))
		require.Equal(t, schemaVersion, version)
	}
}

// fanoutRecorder is a fan-out broker passing the channels of forwarded
// publications to a channel.
type fanoutRecorder struct {
	centrifuge.Broker
	published chan string
}

func (b *fanoutRecorder) RegisterEventHandler(centrifuge.BrokerEventHandler) error { return nil }

func (b *fanoutRecorder) Publish(_ context.Context, ch string, _ []byte, _ centrifuge.PublishOptions) (centrifuge.PublishResult, error) {
	select {
	case b.published <- ch:
	default:
	}
	return centrifuge.PublishResult{}, nil
}

// With a fan-out Broker, the outbox workers hold advisory locks. UseNotify
// must wake them too: PollInterval is far above the time allowed for each
// forward, so a forward in time was NOTIFY-driven.
func TestPostgresStreamBroker_UseNotify_WakesLockWorkerWithFanout(t *testing.T) {
	t.Parallel()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)

	const numShards = 4
	inner := &fanoutRecorder{published: make(chan string, 4*numShards)}
	e, err := NewPostgresStreamBroker(node, PostgresStreamBrokerConfig{
		DSN:                    getPostgresConnString(t),
		NumShards:              numShards,
		BinaryData:             true,
		CleanupInterval:        time.Hour,
		PartitionLookaheadDays: 1,
		PartitionRetentionDays: 1,
		UseNotify:              true,
		Broker:                 inner,
		Outbox: OutboxConfig{
			PollInterval:              time.Minute,
			BatchSize:                 100,
			AdvisoryLockRetryInterval: 100 * time.Millisecond,
			// Advisory locks are shared by every schema of the database.
			AdvisoryLockBaseID: rand.Int64N(1 << 40),
		},
	})
	require.NoError(t, err)
	ctx := context.Background()
	require.NoError(t, e.EnsureSchema(ctx))
	require.NoError(t, e.RegisterEventHandler(&testBrokerEventHandler{}))
	t.Cleanup(func() {
		_ = e.Close(ctx)
		_ = node.Shutdown(ctx)
	})

	require.Eventually(t, e.notifyListenerReady.Load,
		10*time.Second, 50*time.Millisecond,
		"notification listener did not bind LISTEN")
	require.Eventually(t, func() bool {
		for i := range e.workersInitialized {
			if !e.workersInitialized[i].Load() {
				return false
			}
		}
		return true
	}, 10*time.Second, 50*time.Millisecond, "lock workers did not acquire their shards")

	channels := channelPerShard("test_notify_fanout", numShards)
	for round := 1; round <= 2; round++ {
		for _, channel := range channels {
			_, err := e.Publish(context.Background(), channel, []byte("ping"), centrifuge.PublishOptions{
				HistoryTTL:  10 * time.Minute,
				HistorySize: 10,
			})
			require.NoError(t, err)
			select {
			case got := <-inner.published:
				require.Equal(t, channel, got)
			case <-time.After(5 * time.Second):
				t.Fatalf("round %d: NOTIFY did not wake the lock worker of shard %d (channel %s) within 5s",
					round, pgshard.Of(channel, numShards), channel)
			}
		}
	}
}

// With a streaming replica, a notification arrives when the row commits on
// the primary, and the replica may not have replayed it yet: the worker must
// retry its read instead of waiting for the poll interval. Needs a replica of
// the primary at CENTRIFUGE_POSTGRES_URL, given in CENTRIFUGE_POSTGRES_REPLICA_URL
// (docker-compose: the postgres-replica service).
func TestPostgresStreamBroker_UseNotify_ReplicaDelivers(t *testing.T) {
	replicaURL := os.Getenv("CENTRIFUGE_POSTGRES_REPLICA_URL")
	if replicaURL == "" {
		t.Skip("CENTRIFUGE_POSTGRES_REPLICA_URL is not set")
	}
	t.Parallel()
	dsn := getPostgresConnString(t)
	primary, err := url.Parse(dsn)
	require.NoError(t, err)
	replica, err := url.Parse(replicaURL)
	require.NoError(t, err)
	q := replica.Query()
	q.Set("search_path", primary.Query().Get("search_path"))
	replica.RawQuery = q.Encode()

	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	e, err := NewPostgresStreamBroker(node, PostgresStreamBrokerConfig{
		DSN:                    dsn,
		ReplicaDSN:             []string{replica.String()},
		NumShards:              1,
		BinaryData:             true,
		CleanupInterval:        time.Hour,
		PartitionLookaheadDays: 1,
		PartitionRetentionDays: 1,
		UseNotify:              true,
		Outbox: OutboxConfig{
			PollInterval: time.Minute,
			BatchSize:    100,
		},
	})
	require.NoError(t, err)
	ctx := context.Background()
	require.NoError(t, e.EnsureSchema(ctx))
	require.Eventually(t, func() bool {
		_, err := e.readPools[0].Exec(ctx, "SELECT 1 FROM "+e.names.stream+" LIMIT 0")
		return err == nil
	}, 10*time.Second, 50*time.Millisecond, "the schema did not reach the replica")

	delivered := make(chan struct{}, 1)
	require.NoError(t, e.RegisterEventHandler(&testBrokerEventHandler{
		HandlePublicationFunc: func(string, *centrifuge.Publication, centrifuge.StreamPosition, bool, *centrifuge.Publication) error {
			select {
			case delivered <- struct{}{}:
			default:
			}
			return nil
		},
	}))
	require.NoError(t, node.Run())
	t.Cleanup(func() {
		_ = e.Close(ctx)
		_ = node.Shutdown(ctx)
	})
	require.Eventually(t, e.notifyListenerReady.Load,
		10*time.Second, 50*time.Millisecond,
		"notification listener did not bind LISTEN")

	for i := 0; i < 10; i++ {
		_, err := e.Publish(context.Background(), "replica_notify", []byte("x"), centrifuge.PublishOptions{HistoryTTL: time.Minute, HistorySize: 10})
		require.NoError(t, err)
		select {
		case <-delivered:
		case <-time.After(5 * time.Second):
			t.Fatalf("publication %d was not read from the replica within 5s", i)
		}
	}
}
