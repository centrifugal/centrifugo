package confighelpers

import (
	"testing"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

// Ordered presence is set where the Redis presence manager offers it; where it
// does not, a config with presence_ordered is refused, and without it ordered
// presence stays off.
func TestSetOrderedPresence(t *testing.T) {
	check := func(string) bool { return true }
	standalone := []*centrifuge.RedisShard{{}}

	conf := centrifuge.RedisPresenceManagerConfig{Shards: standalone, LeaveOnExpire: true}
	require.NoError(t, setOrderedPresence(&conf, OrderedPresence{Check: check, Configured: true}))
	require.NotNil(t, conf.OrderedPresence)

	conf = centrifuge.RedisPresenceManagerConfig{Shards: standalone, LeaveOnExpire: true}
	require.NoError(t, setOrderedPresence(&conf, OrderedPresence{Check: check}))
	require.NotNil(t, conf.OrderedPresence, "on where available: a reload may turn presence_ordered on")

	conf = centrifuge.RedisPresenceManagerConfig{Shards: standalone, UseHashFieldTTL: true}
	err := setOrderedPresence(&conf, OrderedPresence{Check: check, Configured: true})
	require.ErrorContains(t, err, "presence_hash_field_ttl")
	conf = centrifuge.RedisPresenceManagerConfig{Shards: standalone, UseHashFieldTTL: true}
	require.NoError(t, setOrderedPresence(&conf, OrderedPresence{Check: check}))
	require.Nil(t, conf.OrderedPresence)

	conf = centrifuge.RedisPresenceManagerConfig{Shards: standalone, LeaveOnExpire: true}
	require.NoError(t, setOrderedPresence(&conf, OrderedPresence{}))
	require.Nil(t, conf.OrderedPresence)

	// Without presence_leave_on_expire.
	conf = centrifuge.RedisPresenceManagerConfig{Shards: standalone}
	err = setOrderedPresence(&conf, OrderedPresence{Check: check, Configured: true})
	require.ErrorContains(t, err, "presence_ordered is not available without presence_leave_on_expire")
	require.NoError(t, setOrderedPresence(&conf, OrderedPresence{Check: check}))
	require.Nil(t, conf.OrderedPresence)

	// In Redis Cluster ordered presence needs sharded PUB/SUB partitions.
	conf = centrifuge.RedisPresenceManagerConfig{}
	err = setOrderedPresenceTopology(&conf, OrderedPresence{Check: check, Configured: true}, true)
	require.ErrorContains(t, err, "presence_ordered is not available in Redis Cluster")
	require.NoError(t, setOrderedPresenceTopology(&conf, OrderedPresence{Check: check}, true))
	require.Nil(t, conf.OrderedPresence)
	conf = centrifuge.RedisPresenceManagerConfig{NumShardedPubSubPartitions: 4, LeaveOnExpire: true}
	require.NoError(t, setOrderedPresenceTopology(&conf, OrderedPresence{Check: check, Configured: true}, true))
	require.NotNil(t, conf.OrderedPresence)
}
