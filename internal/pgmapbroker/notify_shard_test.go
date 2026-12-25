//go:build integration

package pgmapbroker

import (
	"context"
	"fmt"
	"math/rand/v2"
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
func TestPostgresMapBroker_UseNotify_WakesWorkerOfAnyShard(t *testing.T) {
	t.Parallel()
	node, err := centrifuge.New(centrifuge.Config{
		Map: centrifuge.MapConfig{
			GetMapChannelOptions: func(string) centrifuge.MapChannelOptions { return recoverableMap },
		},
	})
	require.NoError(t, err)
	require.NoError(t, node.Run())

	const numShards = 8
	e, err := NewPostgresMapBroker(node, PostgresMapBrokerConfig{
		DSN:        getPostgresConnString(t),
		NumShards:  numShards,
		BinaryData: true,
		UseNotify:  true,
		Outbox: OutboxConfig{
			PollInterval: time.Minute,
			BatchSize:    100,
		},
	})
	require.NoError(t, err)
	ctx := context.Background()
	require.NoError(t, e.EnsureSchema(ctx))

	delivered := make(chan string, 4*numShards)
	require.NoError(t, e.RegisterEventHandler(&testBrokerEventHandler{
		HandlePublicationFunc: func(ch string, pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error {
			select {
			case delivered <- ch:
			default:
			}
			return nil
		},
	}))
	t.Cleanup(func() {
		_ = e.Close(ctx)
		_ = node.Shutdown(ctx)
	})

	require.Eventually(t, e.notifyListenerReady.Load,
		10*time.Second, 50*time.Millisecond,
		"notification listener did not bind LISTEN")

	channels := channelPerShard("test_map_notify_any_shard", numShards)
	// Two rounds: the first may be picked up by workers still in their
	// initial drain, the second finds every worker idle.
	for round := 1; round <= 2; round++ {
		for _, channel := range channels {
			_, err := e.Publish(ctx, channel, "k", centrifuge.MapPublishOptions{Data: []byte("x")})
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

func nextNotifyPayload(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	n, err := conn.WaitForNotification(ctx)
	require.NoError(t, err)
	return n.Payload
}

// A database at schema version 2 has functions that send an empty NOTIFY
// payload. Migration 3, applied by EnsureSchema or by hand, must bring
// functions that send the shard id: on publish, remove and key expiry.
func TestMapSchemaMigrationToV3_NotifyPayloadIsShard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	node, err := centrifuge.New(centrifuge.Config{
		Map: centrifuge.MapConfig{
			GetMapChannelOptions: func(string) centrifuge.MapChannelOptions { return recoverableMap },
		},
	})
	require.NoError(t, err)

	const numShards = 8
	dsn := getPostgresConnString(t)
	e, err := NewPostgresMapBroker(node, PostgresMapBrokerConfig{
		DSN:        dsn,
		NumShards:  numShards,
		BinaryData: true,
		// NOTIFY channels are shared by every schema of the database: a
		// prefix of its own keeps other tests' notifications out.
		TablePrefix: fmt.Sprintf("notify_v3_%d", time.Now().UnixNano()%1_000_000_000),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = e.Close(ctx)
		_ = node.Shutdown(ctx)
	})
	require.NoError(t, e.EnsureSchema(ctx))

	toV2 := func() {
		for _, v := range []struct {
			prefix string
			binary bool
		}{{e.names.jsonbPrefix, false}, {e.names.binaryPrefix, true}} {
			_, funcs := splitSchemaSQL(renderSchema(v.prefix, v.binary))
			require.Equal(t, 3, strings.Count(funcs, "v_shard_id::text);"))
			old := strings.ReplaceAll(funcs, "v_shard_id::text);", "'');")
			for _, q := range []string{
				old,
				fmt.Sprintf("UPDATE %sschema_version SET schema_version = 2", v.prefix),
			} {
				_, err := e.pool.Exec(ctx, q)
				require.NoError(t, err)
			}
		}
	}

	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(ctx, "LISTEN "+e.names.notifyChannel)
	require.NoError(t, err)

	const channel = "notify_payload"
	shard := strconv.Itoa(pgshard.Of(channel, numShards))
	publish := func() string {
		_, err := e.Publish(ctx, channel, "k", centrifuge.MapPublishOptions{Data: []byte("x")})
		require.NoError(t, err)
		return nextNotifyPayload(t, conn)
	}

	toV2()
	require.Equal(t, "", publish(), "version 2 functions")

	// The migration file alone, as applied by hand with skip_schema_init.
	// The broker of this version needs migration 4 too.
	for _, migration := range []int{3, 4} {
		for _, variant := range e.migrationVariants(schemaMigrations[migration]) {
			_, err := e.pool.Exec(ctx, variant.SQL)
			require.NoError(t, err)
		}
	}
	require.Equal(t, shard, publish(), "publish after migrations 3 and 4")

	_, err = e.Remove(ctx, channel, "k", centrifuge.MapRemoveOptions{})
	require.NoError(t, err)
	require.Equal(t, shard, nextNotifyPayload(t, conn), "remove after migrations 3 and 4")

	require.Equal(t, shard, publish(), "publish before expiry")
	_, err = e.pool.Exec(ctx, fmt.Sprintf("UPDATE %s SET expires_at = NOW() - interval '1 second' WHERE channel = $1", e.names.state), channel)
	require.NoError(t, err)
	e.expireKeys(ctx)
	require.Equal(t, shard, nextNotifyPayload(t, conn), "key expiry after migrations 3 and 4")

	toV2()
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
func TestPostgresMapBroker_UseNotify_WakesLockWorkerWithFanout(t *testing.T) {
	t.Parallel()
	node, err := centrifuge.New(centrifuge.Config{
		Map: centrifuge.MapConfig{
			GetMapChannelOptions: func(string) centrifuge.MapChannelOptions { return recoverableMap },
		},
	})
	require.NoError(t, err)
	require.NoError(t, node.Run())

	const numShards = 4
	inner := &fanoutRecorder{published: make(chan string, 4*numShards)}
	e, err := NewPostgresMapBroker(node, PostgresMapBrokerConfig{
		DSN:        getPostgresConnString(t),
		NumShards:  numShards,
		BinaryData: true,
		UseNotify:  true,
		Broker:     inner,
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

	channels := channelPerShard("test_map_notify_fanout", numShards)
	for round := 1; round <= 2; round++ {
		for _, channel := range channels {
			_, err := e.Publish(ctx, channel, "k", centrifuge.MapPublishOptions{Data: []byte("x")})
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
