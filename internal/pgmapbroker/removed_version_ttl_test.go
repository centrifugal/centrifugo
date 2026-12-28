//go:build integration

package pgmapbroker

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

// The version of a removal counts within the channel epoch, so the meta must live
// as long as the version, also when it had a shorter TTL before the removal.
func TestPostgresMapBroker_RemovedVersionKeepsMeta(t *testing.T) {
	t.Parallel()
	opts := persistentMap
	opts.MetaTTLInitial = 10 * time.Minute
	e := newMapEpochBroker(t, opts, centrifuge.Config{})
	ctx := context.Background()

	removeGo := func(t *testing.T, ch, key string) {
		_, err := e.Remove(ctx, ch, key, centrifuge.MapRemoveOptions{Version: 5})
		require.NoError(t, err)
	}
	removeSQL := func(t *testing.T, ch, key string) {
		_, err := e.pool.Exec(ctx, fmt.Sprintf(`SELECT * FROM %s(p_channel := $1, p_key := $2, p_key_version := 5)`, e.names.remove), ch, key)
		require.NoError(t, err)
	}
	// pass moves the deadlines of the channel as if the time has passed.
	pass := func(t *testing.T, ch string, d time.Duration) {
		for _, table := range []string{e.names.meta, e.names.removed} {
			_, err := e.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET expires_at = expires_at - $2::interval WHERE channel = $1`, table), ch, durationToIntervalString(d))
			require.NoError(t, err)
		}
		e.cleanupEntries(ctx)
	}
	suppressedPublish := func(t *testing.T, ch string) {
		res, err := e.Publish(ctx, ch, "other", centrifuge.MapPublishOptions{Data: []byte(`1`), KeyMode: centrifuge.KeyModeIfExists})
		require.NoError(t, err)
		require.True(t, res.Suppressed)
	}

	for _, tt := range []struct {
		name string
		prep func(t *testing.T, ch string)
	}{
		{"after a read", func(t *testing.T, ch string) { mapStatePosition(t, e, ch) }},
		{"after a suppressed publish", suppressedPublish},
		{"after another removal", func(t *testing.T, ch string) {
			removeGo(t, ch, "other")
			pass(t, ch, 50*time.Minute)
		}},
		{"before a suppressed publish", nil},
		{"expiring map with publications", func(t *testing.T, ch string) {
			_, err := e.pool.Exec(ctx, fmt.Sprintf(`SELECT * FROM %s(p_channel := $1, p_key := 'k', p_data := '1', p_key_version := 4,
				p_key_ttl := '1 minute', p_meta_ttl := '10 minutes')`, e.names.publish), ch)
			require.NoError(t, err)
		}},
	} {
		for name, remove := range map[string]func(*testing.T, string, string){"go": removeGo, "sql": removeSQL} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				ch := t.Name()
				if tt.prep != nil {
					tt.prep(t, ch)
				}
				remove(t, ch, "k")
				if tt.prep == nil {
					suppressedPublish(t, ch)
				}
				pass(t, ch, 55*time.Minute)
				res, err := e.Publish(ctx, ch, "k", centrifuge.MapPublishOptions{Data: []byte(`1`), Version: 5})
				require.NoError(t, err)
				require.True(t, res.Suppressed, "a late publish brought the key back")
				require.Equal(t, centrifuge.SuppressReasonVersion, res.SuppressReason)
			})
		}
	}
}
