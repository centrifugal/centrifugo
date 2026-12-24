//go:build integration

package pgmapbroker

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

func newConsistencyBroker(t *testing.T, binary bool, h centrifuge.BrokerEventHandler) *PostgresMapBroker {
	node, err := centrifuge.New(centrifuge.Config{Map: centrifuge.MapConfig{
		GetMapChannelOptions: func(string) centrifuge.MapChannelOptions {
			return centrifuge.MapChannelOptions{Mode: centrifuge.MapModeRecoverable, KeyTTL: time.Minute}
		},
	}})
	require.NoError(t, err)
	e, err := NewPostgresMapBroker(node, PostgresMapBrokerConfig{
		DSN: getPostgresConnString(t), NumShards: 2, BinaryData: binary,
		Outbox: OutboxConfig{PollInterval: 10 * time.Millisecond},
	})
	require.NoError(t, err)
	require.NoError(t, e.EnsureSchema(context.Background()))
	require.NoError(t, e.RegisterEventHandler(h))
	t.Cleanup(func() {
		_ = e.Close(context.Background())
		_ = node.Shutdown(context.Background())
	})
	return e
}

// A publication has the tags of the entry it replaces when they are other ones.
func TestPostgresMapBroker_PrevTags(t *testing.T) {
	t.Parallel()
	for _, binary := range []bool{false, true} {
		t.Run(fmt.Sprintf("binary=%v", binary), func(t *testing.T) {
			live := make(chan *centrifuge.Publication, 100)
			e := newConsistencyBroker(t, binary, &testBrokerEventHandler{
				HandlePublicationFunc: func(_ string, pub *centrifuge.Publication, _ centrifuge.StreamPosition, _ bool, _ *centrifuge.Publication) error {
					live <- pub
					return nil
				},
			})
			ctx := context.Background()
			a, ab, none := map[string]string{"a": "1"}, map[string]string{"a": "1", "b": "é\"\\"}, map[string]string{}
			steps := []struct{ tags, prev map[string]string }{
				{nil, nil}, {none, nil}, {a, none}, {a, nil}, {ab, a}, {ab, nil}, {a, ab}, {nil, a},
			}
			for i, s := range steps {
				_, err := e.Publish(ctx, "ch", "k", centrifuge.MapPublishOptions{Data: []byte(fmt.Sprint(i)), Tags: s.tags, UseDelta: i%2 == 0})
				require.NoError(t, err)
			}
			check := func(i int, pub *centrifuge.Publication) {
				require.Equal(t, uint64(i+1), pub.Offset)
				require.Equal(t, steps[i].prev, pub.PrevTags, "step %d", i)
				require.Equal(t, steps[i].prev == nil, pub.PrevTags == nil, "step %d", i)
			}
			for _, limit := range []int{-1, 100} {
				res, err := e.ReadStream(ctx, "ch", centrifuge.MapReadStreamOptions{Filter: centrifuge.StreamFilter{Limit: limit}})
				require.NoError(t, err)
				require.Len(t, res.Publications, len(steps))
				for i, pub := range res.Publications {
					check(i, pub)
				}
				res, err = e.ReadStream(ctx, "ch", centrifuge.MapReadStreamOptions{Filter: centrifuge.StreamFilter{Limit: limit, Reverse: true}})
				require.NoError(t, err)
				require.Len(t, res.Publications, len(steps))
				for i, pub := range res.Publications {
					check(len(steps)-1-i, pub)
				}
			}
			for i := range steps {
				select {
				case pub := <-live:
					check(i, pub)
				case <-time.After(5 * time.Second):
					t.Fatal("no publication from the outbox")
				}
			}
		})
	}
}

func TestPostgresMapBroker_RemovedVersions(t *testing.T) {
	t.Parallel()
	e := newConsistencyBroker(t, true, nil)
	ctx := context.Background()
	const ch = "ch"
	publish := func(key string, version uint64, epoch string) centrifuge.SuppressReason {
		t.Helper()
		res, err := e.Publish(ctx, ch, key, centrifuge.MapPublishOptions{Data: []byte(`1`), Version: version, VersionEpoch: epoch})
		require.NoError(t, err)
		return res.SuppressReason
	}
	remove := func(key string, version uint64, epoch string) centrifuge.SuppressReason {
		t.Helper()
		res, err := e.Remove(ctx, ch, key, centrifuge.MapRemoveOptions{Version: version, VersionEpoch: epoch})
		require.NoError(t, err)
		return res.SuppressReason
	}
	const none, stale, notFound = centrifuge.SuppressReasonNone, centrifuge.SuppressReasonVersion, centrifuge.SuppressReasonKeyNotFound

	require.Equal(t, notFound, remove("first", 2, ""), "the removal comes first, to a channel without meta")
	require.Equal(t, stale, publish("first", 1, ""))
	require.Equal(t, none, publish("first", 3, ""))

	require.Equal(t, none, publish("a", 5, ""))
	require.Equal(t, stale, remove("a", 4, ""), "a late removal")
	require.Equal(t, none, remove("a", 5, ""), "with the version of the entry")
	require.Equal(t, stale, publish("a", 4, ""))
	require.Equal(t, stale, publish("a", 5, ""))
	require.Equal(t, notFound, remove("a", 7, ""), "the removal again, newer")
	require.Equal(t, stale, remove("a", 6, ""))
	require.Equal(t, stale, publish("a", 6, ""))
	require.Equal(t, none, publish("a", 8, ""))
	require.Equal(t, stale, publish("a", 8, ""))

	require.Equal(t, none, publish("c", 5, "e1"))
	require.Equal(t, none, remove("c", 6, "e1"))
	require.Equal(t, stale, publish("c", 5, "e1"))
	require.Equal(t, none, publish("c", 1, "e2"), "another epoch")

	require.Equal(t, none, publish("d", 5, ""))
	require.Equal(t, none, remove("d", 0, ""), "without a version it is forgotten")
	require.Equal(t, none, publish("d", 1, ""))

	require.Equal(t, none, publish("e", 5, ""))
	require.Equal(t, none, remove("e", 6, ""))
	require.Equal(t, none, publish("e", 0, ""), "without a version it always applies")
	require.Equal(t, stale, publish("e", 6, ""))

	// An entry past its TTL which the worker didn't delete yet.
	require.Equal(t, none, publish("ttl", 5, ""))
	_, err := e.pool.Exec(ctx, "UPDATE "+e.names.state+" SET expires_at = NOW() - INTERVAL '1 second' WHERE key = 'ttl'")
	require.NoError(t, err)
	require.Contains(t, []centrifuge.SuppressReason{none, notFound}, remove("ttl", 7, ""))
	require.Equal(t, stale, publish("ttl", 6, ""))

	// The version expires, and its row is deleted.
	require.Equal(t, none, publish("old", 5, ""))
	require.Equal(t, none, remove("old", 5, ""))
	_, err = e.pool.Exec(ctx, "UPDATE "+e.names.removed+" SET expires_at = NOW() - INTERVAL '1 second'")
	require.NoError(t, err)
	require.Equal(t, none, publish("old", 1, ""))
	e.cleanupEntries(ctx)
	var n int
	require.NoError(t, e.pool.QueryRow(ctx, "SELECT count(*) FROM "+e.names.removed).Scan(&n))
	require.Zero(t, n)

	require.Equal(t, none, publish("z", 5, ""))
	require.Equal(t, none, remove("z", 5, ""))
	require.NoError(t, e.Clear(ctx, ch, centrifuge.MapClearOptions{}))
	require.Equal(t, none, publish("z", 1, ""))

	// With an idempotency key which wasn't used yet.
	res, err := e.Remove(ctx, ch, "no", centrifuge.MapRemoveOptions{Version: 1, IdempotencyKey: "no"})
	require.NoError(t, err)
	require.Equal(t, notFound, res.SuppressReason)
	require.Equal(t, none, publish("y", 5, ""))
	res, err = e.Remove(ctx, ch, "y", centrifuge.MapRemoveOptions{Version: 4, IdempotencyKey: "y"})
	require.NoError(t, err)
	require.Equal(t, stale, res.SuppressReason)
	res, err = e.Remove(ctx, ch, "none", centrifuge.MapRemoveOptions{IdempotencyKey: "none"})
	require.NoError(t, err)
	require.Equal(t, notFound, res.SuppressReason)
	require.Equal(t, none, publish("z", 9, ""))

	// The version is valid as long as the epoch, so a removal prolongs the meta
	// when the key doesn't exist too.
	metaExpires := func() (at time.Time) {
		require.NoError(t, e.pool.QueryRow(ctx, "SELECT expires_at FROM "+e.names.meta+" WHERE channel = $1", ch).Scan(&at))
		return at
	}
	_, err = e.pool.Exec(ctx, "UPDATE "+e.names.meta+" SET expires_at = NOW() + INTERVAL '1 second' WHERE channel = $1", ch)
	require.NoError(t, err)
	before := metaExpires()
	require.Equal(t, notFound, remove("missing", 0, ""))
	require.Equal(t, before, metaExpires())
	require.Equal(t, notFound, remove("missing", 7, ""))
	require.True(t, metaExpires().After(before.Add(5*time.Second)))

	_, err = e.pool.Exec(ctx, "SELECT * FROM "+e.names.remove+"_strict('ch', 'z', p_key_version => 0)")
	require.ErrorContains(t, err, "version conflict")
}

// Migration 4 brings a schema of version 3 to the state of a fresh one, and calls
// of nodes which still run the previous version work after it.
func TestPostgresMapBroker_Migration4(t *testing.T) {
	t.Parallel()
	e := newConsistencyBroker(t, true, nil)
	ctx := context.Background()
	describe := func() string {
		var out strings.Builder
		for _, q := range []string{
			`SELECT coalesce(string_agg(p.oid::regprocedure::text || md5(p.prosrc), E'\n' ORDER BY p.oid::regprocedure::text), '') FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = current_schema()`,
			`SELECT string_agg(table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable, E'\n' ORDER BY table_name, column_name) FROM information_schema.columns WHERE table_schema = current_schema()`,
			`SELECT string_agg(indexdef, E'\n' ORDER BY indexdef) FROM pg_indexes WHERE schemaname = current_schema()`,
		} {
			var s string
			require.NoError(t, e.pool.QueryRow(ctx, q).Scan(&s))
			out.WriteString(s + "\n")
		}
		return out.String()
	}
	fresh := describe()

	for _, prefix := range []string{e.names.jsonbPrefix, e.names.binaryPrefix} {
		const args = "(TEXT, TEXT, INTERVAL, BIGINT, TEXT, TEXT, INTERVAL, TEXT, TEXT, INTEGER, BIGINT, TEXT)"
		for _, q := range []string{
			"DROP FUNCTION " + prefix + "remove_strict" + args,
			"DROP FUNCTION " + prefix + "remove" + args,
			"DROP TABLE " + prefix + "removed",
			"ALTER TABLE " + prefix + "stream DROP COLUMN prev_tags",
			"UPDATE " + prefix + "schema_version SET schema_version = 3",
		} {
			_, err := e.pool.Exec(ctx, q)
			require.NoError(t, err, q)
		}
	}
	for _, version := range []int{2, 3} {
		for _, variant := range e.migrationVariants(schemaMigrations[version]) {
			_, err := e.pool.Exec(ctx, variant.SQL)
			require.NoError(t, err)
		}
	}
	require.NotEqual(t, fresh, describe())

	// A role of an application which publishes with SQL, in this schema only.
	role := fmt.Sprintf("app_%d", time.Now().UnixNano())
	var schema string
	require.NoError(t, e.pool.QueryRow(ctx, "SELECT current_schema()").Scan(&schema))
	p := e.names
	old := "(TEXT, TEXT, INTERVAL, BIGINT, TEXT, TEXT, INTERVAL, TEXT, TEXT, INTEGER)"
	for _, q := range []string{
		"CREATE ROLE " + role, "GRANT USAGE ON SCHEMA " + schema + " TO " + role,
		"GRANT SELECT, INSERT, UPDATE, DELETE ON " + strings.Join([]string{p.stream, p.state, p.meta, p.idempotency, p.shardLock}, ", ") + " TO " + role,
		"GRANT USAGE ON ALL SEQUENCES IN SCHEMA " + schema + " TO " + role,
		"REVOKE ALL ON FUNCTION " + p.remove + old + " FROM PUBLIC", "GRANT EXECUTE ON FUNCTION " + p.remove + old + " TO " + role,
	} {
		_, err := e.pool.Exec(ctx, q)
		require.NoError(t, err, q)
	}
	t.Cleanup(func() { _, _ = e.pool.Exec(ctx, "DROP OWNED BY "+role+"; DROP ROLE "+role) })

	// The schema belongs to the role of Centrifugo, an administrator migrates it.
	owner := "owner_" + role
	for _, q := range []string{
		"CREATE ROLE " + owner, "GRANT USAGE ON SCHEMA " + schema + " TO " + owner,
		`DO $$ DECLARE r RECORD; BEGIN
			FOR r IN SELECT oid::regclass AS t FROM pg_class WHERE relnamespace = current_schema()::regnamespace AND relkind IN ('r', 'p') LOOP
				EXECUTE 'ALTER TABLE ' || r.t || ' OWNER TO ` + owner + `';
			END LOOP;
			FOR r IN SELECT oid::regprocedure AS f FROM pg_proc WHERE pronamespace = current_schema()::regnamespace LOOP
				EXECUTE 'ALTER FUNCTION ' || r.f || ' OWNER TO ` + owner + `';
			END LOOP;
		END $$`,
	} {
		_, err := e.pool.Exec(ctx, q)
		require.NoError(t, err, q)
	}
	t.Cleanup(func() { _, _ = e.pool.Exec(ctx, "DROP OWNED BY "+owner+" CASCADE; DROP ROLE "+owner) })

	as := func(role, q string) {
		t.Helper()
		tx, err := e.pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, "SET LOCAL ROLE "+role)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, q)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
	}
	asRole := func(q string) { t.Helper(); as(role, q) }
	asRole("SELECT * FROM " + p.publish + "('app', 'k', 'x')")
	_, err := e.pool.Exec(ctx, "SELECT * FROM "+e.names.publish+"('ch', 'k', 'x', '{\"a\":\"1\"}'::jsonb)")
	require.NoError(t, err)

	require.NoError(t, e.EnsureSchema(ctx))
	require.Equal(t, fresh, describe())
	asRole("SELECT * FROM " + p.publish + "('app', 'k2', 'x')")
	asRole("SELECT * FROM " + p.remove + "('app', 'k', p_key_version => 5)")
	as(owner, "SELECT * FROM "+p.publish+"('own', 'k', 'x')")
	as(owner, "SELECT * FROM "+p.remove+"('own', 'k', p_key_version => 5)")
	as(owner, "DELETE FROM "+p.removed+" WHERE channel = 'own'")
	var foreign string
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT coalesce(string_agg(name, ', '), '') FROM (
		SELECT relname::text AS name FROM pg_class WHERE relnamespace = current_schema()::regnamespace AND relkind IN ('r', 'p') AND relowner <> $1::regrole
		UNION ALL SELECT proname::text FROM pg_proc WHERE pronamespace = current_schema()::regnamespace AND proowner <> $1::regrole) x`, owner).Scan(&foreign))
	require.Empty(t, foreign, "belong to another role")
	var public bool
	require.NoError(t, e.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_proc, aclexplode(proacl) a WHERE oid = $1::regproc AND a.grantee = 0)", p.remove).Scan(&public))
	require.False(t, public, "not granted to all")

	_, err = e.Publish(ctx, "ch", "k", centrifuge.MapPublishOptions{Data: []byte("y")})
	require.NoError(t, err)
	res, err := e.ReadStream(ctx, "ch", centrifuge.MapReadStreamOptions{Filter: centrifuge.StreamFilter{Limit: -1}})
	require.NoError(t, err)
	require.Len(t, res.Publications, 2)
	require.Nil(t, res.Publications[0].PrevTags)
	require.Equal(t, map[string]string{"a": "1"}, res.Publications[1].PrevTags)

	// As the previous version calls it.
	var suppressed bool
	require.NoError(t, e.pool.QueryRow(ctx, "SELECT suppressed FROM "+e.names.remove+"($1, $2, $3::interval, $4, $5, $6, $7::interval, $8, $9, $10)",
		"ch", "k", nil, nil, nil, nil, nil, nil, nil, 2).Scan(&suppressed))
	require.False(t, suppressed)
}

// A publication which creates the meta of a channel and is suppressed must not leave
// the meta without an expiration.
func TestPostgresMapBroker_SuppressedCreatesExpiringMeta(t *testing.T) {
	t.Parallel()
	e := newConsistencyBroker(t, false, &testBrokerEventHandler{})
	ctx := context.Background()
	position := &centrifuge.StreamPosition{Offset: 1, Epoch: "other"}
	for name, do := range map[string]func(ch string) (centrifuge.MapUpdateResult, error){
		"publish if exists": func(ch string) (centrifuge.MapUpdateResult, error) {
			return e.Publish(ctx, ch, "k", centrifuge.MapPublishOptions{Data: []byte(`1`), KeyMode: centrifuge.KeyModeIfExists})
		},
		"publish with position": func(ch string) (centrifuge.MapUpdateResult, error) {
			return e.Publish(ctx, ch, "k", centrifuge.MapPublishOptions{Data: []byte(`1`), ExpectedPosition: position})
		},
		"removal": func(ch string) (centrifuge.MapUpdateResult, error) {
			return e.Remove(ctx, ch, "k", centrifuge.MapRemoveOptions{})
		},
		"removal with version": func(ch string) (centrifuge.MapUpdateResult, error) {
			return e.Remove(ctx, ch, "k", centrifuge.MapRemoveOptions{Version: 2})
		},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := do(name)
			require.NoError(t, err)
			require.True(t, res.Suppressed)
			var permanent int
			require.NoError(t, e.pool.QueryRow(ctx, fmt.Sprintf(
				`SELECT COUNT(*) FROM %s WHERE channel = $1 AND expires_at IS NULL`, e.names.meta), name).Scan(&permanent))
			require.Zero(t, permanent)
		})
	}
}

// The same for a persistent map with an initial TTL of the meta. The first
// publication makes the meta permanent.
func TestPostgresMapBroker_SuppressedPersistentMetaTTLInitial(t *testing.T) {
	t.Parallel()
	opts := persistentMap
	opts.MetaTTLInitial = 10 * time.Minute
	e := newMapEpochBroker(t, opts, centrifuge.Config{})
	ctx := context.Background()
	expiresIn := func(ch string) (seconds *float64) {
		require.NoError(t, e.pool.QueryRow(ctx, "SELECT EXTRACT(EPOCH FROM expires_at - NOW())::float8 FROM "+e.names.meta+" WHERE channel = $1", ch).Scan(&seconds))
		return seconds
	}
	publish := func(ch string, mode centrifuge.KeyMode) bool {
		res, err := e.Publish(ctx, ch, "k", centrifuge.MapPublishOptions{Data: []byte(`1`), KeyMode: mode})
		require.NoError(t, err)
		return res.Suppressed
	}
	require.True(t, publish("a", centrifuge.KeyModeIfExists))
	require.NotNil(t, expiresIn("a"))
	require.InDelta(t, 600, *expiresIn("a"), 30)
	require.False(t, publish("a", centrifuge.KeyModeReplace))
	require.Nil(t, expiresIn("a"))
	require.True(t, publish("a", centrifuge.KeyModeIfNew))
	require.Nil(t, expiresIn("a"), "has publications")

	res, err := e.Remove(ctx, "b", "k", centrifuge.MapRemoveOptions{Version: 5})
	require.NoError(t, err)
	require.True(t, res.Suppressed)
	require.NotNil(t, expiresIn("b"))
	require.InDelta(t, 3600, *expiresIn("b"), 30, "as long as the version of the removal")
}
