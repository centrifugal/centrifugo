//go:build integration

package pgstreambroker

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

// A publication removed from history before an outbox worker has read it must
// still be delivered, once, and be gone from history. Both are done in one
// transaction here, so no worker can read the row in between.
func TestPostgresStreamBroker_RemoveHistoryDeliversPublications(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, _, handler := newTestPostgresStreamBroker(t)
	delivered := make(chan string, 16)
	handler.HandlePublicationFunc = func(_ string, pub *centrifuge.Publication, _ centrifuge.StreamPosition, delta bool, _ *centrifuge.Publication) error {
		delivered <- fmt.Sprintf("%s offset=%d delta=%v", pub.Data, pub.Offset, delta)
		return nil
	}
	requireNext := func(want string) {
		t.Helper()
		select {
		case got := <-delivered:
			require.Equal(t, want, got)
		case <-time.After(10 * time.Second):
			t.Fatalf("not delivered: %s", want)
		}
	}
	const channel = "remove_undelivered"
	opts := centrifuge.PublishOptions{HistoryTTL: time.Minute, HistorySize: 10, UseDelta: true}

	_, err := e.Publish(ctx, channel, []byte("one"), opts)
	require.NoError(t, err)
	requireNext("one offset=1 delta=false")

	tx, err := e.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, fmt.Sprintf("SELECT * FROM %s($1, 'two', p_num_shards => $2)", e.names.publish), channel, e.conf.NumShards)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, fmt.Sprintf("SELECT %s($1, $2)", e.names.removeHistory), channel, e.conf.NumShards)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	pubs, pos, err := e.History(ctx, channel, centrifuge.HistoryOptions{Filter: centrifuge.HistoryFilter{Limit: -1}})
	require.NoError(t, err)
	require.Empty(t, pubs)
	require.Equal(t, uint64(2), pos.Offset)

	// A worker delivers in the order of ids: anything delivered twice would
	// come before "three". A removed publication is not a base for a delta.
	res, err := e.Publish(ctx, channel, []byte("three"), opts)
	require.NoError(t, err)
	require.Equal(t, pos.Epoch, res.Epoch)
	requireNext("two offset=2 delta=false")
	requireNext("three offset=3 delta=false")
}

// A database at schema version 2 has a remove_history which deletes rows.
// Migration 3 must replace it in both variants.
func TestPostgresStreamBroker_SchemaMigrationToV3_RemoveHistoryKeepsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, _, _ := newTestPostgresStreamBroker(t)
	variants := []struct {
		prefix, table string
		binary        bool
	}{
		{e.names.jsonbPrefix, strings.TrimRight(e.names.jsonbPrefix, "_"), false},
		{e.names.binaryPrefix, strings.TrimRight(e.names.binaryPrefix, "_"), true},
	}
	// EnsureSchema creates partitions of the variant in use only.
	_, err := e.pool.Exec(ctx, fmt.Sprintf("CREATE TABLE %s_default PARTITION OF %s DEFAULT", variants[0].table, variants[0].table))
	require.NoError(t, err)

	toV2 := func() {
		for _, v := range variants {
			_, funcs := splitSchemaSQL(renderSchema(v.prefix, v.binary))
			update := fmt.Sprintf("UPDATE %s SET kind = 3 WHERE", v.table)
			require.Equal(t, 1, strings.Count(funcs, update))
			_, err := e.pool.Exec(ctx, strings.ReplaceAll(funcs, update, fmt.Sprintf("DELETE FROM %s WHERE", v.table)))
			require.NoError(t, err)
			_, err = e.pool.Exec(ctx, fmt.Sprintf("UPDATE %sschema_version SET schema_version = 2", v.prefix))
			require.NoError(t, err)
		}
	}
	requireKept := func(step string, want int) {
		t.Helper()
		for _, v := range variants {
			channel := "migration " + step
			_, err := e.pool.Exec(ctx, fmt.Sprintf("SELECT * FROM %spublish($1, '{}')", v.prefix), channel)
			require.NoError(t, err)
			_, err = e.pool.Exec(ctx, fmt.Sprintf("SELECT %sremove_history($1)", v.prefix), channel)
			require.NoError(t, err)
			var n int
			require.NoError(t, e.pool.QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %s WHERE channel = $1", v.table), channel).Scan(&n))
			require.Equal(t, want, n, "%s, %s", step, v.table)
		}
	}

	toV2()
	requireKept("version 2 functions", 0)

	// The migration file alone, as applied by hand with skip_schema_init.
	for _, variant := range e.migrationVariants(schemaMigrations[3]) {
		_, err := e.pool.Exec(ctx, variant.SQL)
		require.NoError(t, err)
	}
	requireKept("after migration 3", 1)

	toV2()
	require.NoError(t, e.EnsureSchema(ctx))
	requireKept("after EnsureSchema", 1)
	for _, v := range variants {
		var version int
		require.NoError(t, e.pool.QueryRow(ctx, fmt.Sprintf("SELECT schema_version FROM %sschema_version WHERE id = 1", v.prefix)).Scan(&version))
		require.Equal(t, schemaVersion, version)
	}
}
