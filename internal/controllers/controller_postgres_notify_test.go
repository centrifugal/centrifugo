//go:build integration

package controllers

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/pgshard"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// With several shards, a NOTIFY must wake the worker of the shard the message
// went to. Broadcasts spread over the shards; PollInterval is far above the
// time allowed for each delivery, so a delivery in time was NOTIFY-driven.
func TestPostgresController_UseNotify_WakesWorkerOfAnyShard(t *testing.T) {
	t.Parallel()
	received := make(chan string, 16)
	handler := &testControlEventHandler{
		HandleControlFunc: func(data []byte) error {
			select {
			case received <- string(data):
			default:
			}
			return nil
		},
	}
	c := newTestPostgresController(t, PostgresControllerConfig{
		NumShards:    4,
		PollInterval: time.Minute,
		UseNotify:    true,
	}, handler)

	require.Eventually(t, c.notifyListenerReady.Load,
		5*time.Second, 25*time.Millisecond,
		"notification listener did not bind LISTEN")

	for i := 0; i < 12; i++ {
		msg := fmt.Sprintf("m%d", i)
		require.NoError(t, c.PublishControl([]byte(msg), "", ""))
		select {
		case got := <-received:
			require.Equal(t, msg, got)
		case <-time.After(5 * time.Second):
			t.Fatalf("message %d: NOTIFY did not wake the worker of its shard within 5s", i)
		}
	}
}

// A database at schema version 1 has a publish function that sends an empty
// NOTIFY payload. EnsureSchema must bring it to the current version, whose
// function sends the shard id.
func TestPostgresController_SchemaUpgradeToV2_NotifyPayloadIsShard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const numShards = 4
	c := newTestPostgresController(t, PostgresControllerConfig{NumShards: numShards}, nil)

	_, funcs := splitControllerSchemaSQL(renderControllerTemplate(postgresControllerSchemaTemplate, c.tablePrefix()))
	require.Equal(t, 1, strings.Count(funcs, "v_shard_id::text);"))
	for _, q := range []string{
		strings.ReplaceAll(funcs, "v_shard_id::text);", "'');"),
		fmt.Sprintf("UPDATE %s SET schema_version = 1", c.names.schemaVersion),
	} {
		_, err := c.pool.Exec(ctx, q)
		require.NoError(t, err)
	}

	conn, err := pgx.Connect(ctx, getPostgresConnString(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(ctx, "LISTEN "+c.names.notifyChannel)
	require.NoError(t, err)
	nextPayload := func() string {
		t.Helper()
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		n, err := conn.WaitForNotification(waitCtx)
		require.NoError(t, err)
		return n.Payload
	}

	const nodeID = "notify-payload-node"
	require.NoError(t, c.PublishControl([]byte("x"), nodeID, ""))
	require.Equal(t, "", nextPayload(), "version 1 function")

	require.NoError(t, c.EnsureSchema(ctx))

	require.NoError(t, c.PublishControl([]byte("x"), nodeID, ""))
	require.Equal(t, strconv.Itoa(pgshard.Of(nodeID, numShards)), nextPayload())
	var version int
	require.NoError(t, c.pool.QueryRow(ctx, fmt.Sprintf("SELECT schema_version FROM %s WHERE id = 1", c.names.schemaVersion)).Scan(&version))
	require.Equal(t, controllerSchemaVersion, version)
}
