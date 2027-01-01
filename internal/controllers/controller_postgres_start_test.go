//go:build integration

package controllers

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/pgshard"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

const startTestShards = 2

// newStartTestController creates a controller with its schema. The test starts it.
func newStartTestController(t *testing.T) *PostgresController {
	t.Helper()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	c, err := NewPostgresController(node, PostgresControllerConfig{
		DSN:          getPostgresConnString(t),
		NumShards:    startTestShards,
		PollInterval: 10 * time.Millisecond,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = c.Close(context.Background())
		_ = node.Shutdown(context.Background())
	})
	require.NoError(t, c.EnsureSchema(context.Background()))
	return c
}

// A control message of a transaction which is open while a node starts must be
// handled once committed, also when a message with a higher id was committed in
// another shard before the start. The messages are sent to node ids: the shard
// of a broadcast depends on the transaction id, so a test can't choose it.
func TestPostgresController_OpenTransactionAtStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := newStartTestController(t)
	nodeID, otherID := c.node.ID(), "other"
	for i := 0; pgshard.Of(otherID, startTestShards) == pgshard.Of(nodeID, startTestShards); i++ {
		otherID = fmt.Sprintf("other%d", i)
	}

	tx, err := c.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, fmt.Sprintf("SELECT %s($1, $2, $3)", c.names.publishFunc), []byte("open"), nodeID, startTestShards)
	require.NoError(t, err)
	require.NoError(t, c.PublishControl([]byte("other"), otherID, ""))

	handled := make(chan string, 16)
	require.NoError(t, c.RegisterControlEventHandler(&testControlEventHandler{HandleControlFunc: func(data []byte) error {
		handled <- string(data)
		return nil
	}}))
	require.NoError(t, tx.Commit(ctx))
	select {
	case data := <-handled:
		require.Equal(t, "open", data)
	case <-time.After(10 * time.Second):
		t.Fatal("control message was not handled")
	}
}

// A node which can't read the start cursors must not start: from cursor 0 it
// would handle all the control messages kept in the table.
func TestPostgresController_StartFailsWithoutCursor(t *testing.T) {
	t.Parallel()
	c := newStartTestController(t)
	c.pool.Close()
	require.ErrorContains(t, c.RegisterControlEventHandler(&testControlEventHandler{}), "init outbox cursor")
}
