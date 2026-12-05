//go:build integration

package confighelpers

import (
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

// In Redis Cluster ordered presence needs sharded PUB/SUB partitions.
func TestSetOrderedPresenceCluster(t *testing.T) {
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	shard, err := centrifuge.NewRedisShard(node, centrifuge.RedisShardConfig{
		ClusterAddresses: []string{"127.0.0.1:7001", "127.0.0.1:7002", "127.0.0.1:7003"}, IOTimeout: 10 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(shard.Close)
	check := func(string) bool { return true }

	conf := centrifuge.RedisPresenceManagerConfig{Shards: []*centrifuge.RedisShard{shard}}
	err = setOrderedPresence(&conf, OrderedPresence{Check: check, Configured: true})
	require.ErrorContains(t, err, "Redis Cluster without sharded PUB/SUB partitions")
	require.NoError(t, setOrderedPresence(&conf, OrderedPresence{Check: check}))
	require.Nil(t, conf.OrderedPresence)

	conf = centrifuge.RedisPresenceManagerConfig{Shards: []*centrifuge.RedisShard{shard}, NumShardedPubSubPartitions: 4}
	require.NoError(t, setOrderedPresence(&conf, OrderedPresence{Check: check, Configured: true}))
	require.NotNil(t, conf.OrderedPresence)
}
