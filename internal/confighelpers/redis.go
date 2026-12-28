package confighelpers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/centrifugal/centrifugo/v6/internal/redisiam"
	"github.com/centrifugal/centrifugo/v6/internal/tools"

	"github.com/centrifugal/centrifuge"
)

func CentrifugeRedisBroker(n *centrifuge.Node, prefix string, shards []*centrifuge.RedisShard, cfg configtypes.RedisBrokerCommon, skipPubSub bool) (*centrifuge.RedisBroker, error) {
	return centrifuge.NewRedisBroker(n, centrifuge.RedisBrokerConfig{
		Shards:                   shards,
		Prefix:                   prefix,
		UseLists:                 cfg.UseLists,
		SkipPubSub:               skipPubSub,
		DetectLostWrites:         cfg.DetectLostWrites,
		DetectLostWritesWithInfo: cfg.DetectLostWritesWithInfo,
		PubSubQueueMaxSize:       cfg.PubSubQueueMaxSize,
	})
}

func CentrifugeRedisPresenceManager(n *centrifuge.Node, prefix string, shards []*centrifuge.RedisShard, cfg configtypes.RedisPresenceManagerCommon, ordered OrderedPresence) (*centrifuge.RedisPresenceManager, error) {
	presenceManagerConfig := centrifuge.RedisPresenceManagerConfig{
		Shards:          shards,
		Prefix:          prefix,
		PresenceTTL:     cfg.PresenceTTL.ToDuration(),
		UseHashFieldTTL: cfg.PresenceHashFieldTTL,
		LeaveOnExpire:   cfg.PresenceExpireLeave,
	}
	if cfg.PresenceUserMapping {
		presenceManagerConfig.EnableUserMapping = func(_ string) bool {
			return true
		}
	}
	if err := setOrderedPresence(&presenceManagerConfig, ordered); err != nil {
		return nil, err
	}
	return centrifuge.NewRedisPresenceManager(n, presenceManagerConfig)
}

// OrderedPresence is the ordered presence (presence_ordered) of a presence
// manager.
type OrderedPresence struct {
	// Check tells whether a channel has ordered presence.
	Check func(channel string) bool
	// Configured is true when the config has presence_ordered.
	Configured bool
}

// setOrderedPresence sets the ordered presence of a Redis presence manager
// where it is available (it needs presence_expire_leave). Where it is not, a
// config with presence_ordered is refused, and without it ordered presence
// stays off (also if a reload turns it on: ordered reads are bad requests).
func setOrderedPresence(conf *centrifuge.RedisPresenceManagerConfig, ordered OrderedPresence) error {
	cluster := false
	for _, s := range conf.Shards {
		if s.Mode() == centrifuge.RedisShardModeCluster {
			cluster = true
			break
		}
	}
	if conf.LeaveOnExpire && cluster && conf.NumShardedPubSubPartitions == 0 {
		return errors.New("presence_expire_leave is not available in Redis Cluster without sharded PUB/SUB partitions")
	}
	return setOrderedPresenceTopology(conf, ordered, cluster)
}

// setOrderedPresenceTopology is setOrderedPresence with the shards' topology
// given: cluster tells whether any shard is a Redis Cluster.
func setOrderedPresenceTopology(conf *centrifuge.RedisPresenceManagerConfig, ordered OrderedPresence, cluster bool) error {
	if ordered.Check == nil {
		return nil
	}
	var unavailable string
	if conf.UseHashFieldTTL {
		unavailable = "with presence_hash_field_ttl"
	} else if cluster && conf.NumShardedPubSubPartitions == 0 {
		unavailable = "in Redis Cluster without sharded PUB/SUB partitions"
	} else if !conf.LeaveOnExpire {
		unavailable = "without presence_expire_leave"
	}
	if unavailable != "" {
		if ordered.Configured {
			return fmt.Errorf("presence_ordered is not available %s", unavailable)
		}
		return nil
	}
	conf.OrderedPresence = ordered.Check
	return nil
}

func addRedisShardCommonSettings(shardConf *centrifuge.RedisShardConfig, redisConf configtypes.Redis, credentialsProvider redisiam.Provider) error {
	shardConf.DB = redisConf.DB
	shardConf.User = redisConf.User
	shardConf.Password = redisConf.Password
	shardConf.ClientName = redisConf.ClientName

	if redisConf.TLS.Enabled {
		tlsConfig, err := redisConf.TLS.ToGoTLSConfig("redis")
		if err != nil {
			return fmt.Errorf("error creating Redis TLS config: %v", err)
		}
		shardConf.TLSConfig = tlsConfig
	}
	shardConf.ConnectTimeout = redisConf.ConnectTimeout.ToDuration()
	shardConf.IOTimeout = redisConf.IOTimeout.ToDuration()
	shardConf.StartupWaitTimeout = redisConf.StartupWaitTimeout.ToDuration()
	shardConf.ForceRESP2 = redisConf.ForceResp2
	if credentialsProvider != nil {
		shardConf.AuthCredentialsFn = func(_ centrifuge.RedisAuthCredentialsContext) (centrifuge.RedisAuthCredentials, error) {
			creds, err := credentialsProvider()
			if err != nil {
				return centrifuge.RedisAuthCredentials{}, err
			}
			return centrifuge.RedisAuthCredentials{
				Username:     creds.Username,
				Password:     creds.Password,
				RefreshAfter: creds.RefreshAfter,
			}, nil
		}
	}
	return nil
}

func getRedisShardConfigs(redisConf configtypes.Redis) ([]centrifuge.RedisShardConfig, error) {
	var shardConfigs []centrifuge.RedisShardConfig

	credentialsProvider, err := redisiam.NewProvider(context.Background(), redisConf)
	if err != nil {
		return nil, fmt.Errorf("error configuring Redis IAM auth: %w", err)
	}

	clusterShards := redisConf.ClusterAddress
	var useCluster bool
	if len(clusterShards) > 0 {
		useCluster = true
	}

	if useCluster {
		for _, clusterAddress := range clusterShards {
			clusterAddresses := strings.Split(clusterAddress, ",")
			for _, address := range clusterAddresses {
				if _, _, err := net.SplitHostPort(address); err != nil {
					return nil, fmt.Errorf("malformed Redis Cluster address: %s", tools.HideCredentials(address))
				}
			}
			conf := &centrifuge.RedisShardConfig{
				ClusterAddresses: clusterAddresses,
			}
			if err := addRedisShardCommonSettings(conf, redisConf, credentialsProvider); err != nil {
				return nil, err
			}
			shardConfigs = append(shardConfigs, *conf)
		}
		return shardConfigs, nil
	}

	sentinelShards := redisConf.SentinelAddress
	var useSentinel bool
	if len(sentinelShards) > 0 {
		useSentinel = true
	}

	if useSentinel {
		for _, sentinelAddress := range sentinelShards {
			sentinelAddresses := strings.Split(sentinelAddress, ",")
			for _, address := range sentinelAddresses {
				if _, _, err := net.SplitHostPort(address); err != nil {
					return nil, fmt.Errorf("malformed Redis Sentinel address: %s", tools.HideCredentials(address))
				}
			}
			conf := &centrifuge.RedisShardConfig{
				SentinelAddresses: sentinelAddresses,
			}
			if err := addRedisShardCommonSettings(conf, redisConf, credentialsProvider); err != nil {
				return nil, err
			}
			conf.SentinelUser = redisConf.SentinelUser
			conf.SentinelPassword = redisConf.SentinelPassword
			conf.SentinelMasterName = redisConf.SentinelMasterName
			if conf.SentinelMasterName == "" {
				return nil, fmt.Errorf("master name must be set when using Redis Sentinel")
			}
			conf.SentinelClientName = redisConf.SentinelClientName
			if redisConf.SentinelTLS.Enabled {
				tlsConfig, err := redisConf.SentinelTLS.ToGoTLSConfig("redis_sentinel")
				if err != nil {
					return nil, fmt.Errorf("error creating Redis Sentinel TLS config: %v", err)
				}
				conf.SentinelTLSConfig = tlsConfig
			}
			shardConfigs = append(shardConfigs, *conf)
		}
		return shardConfigs, nil
	}

	redisAddresses := redisConf.Address
	if len(redisAddresses) == 0 {
		redisAddresses = []string{"127.0.0.1:6379"}
	}
	for _, redisAddress := range redisAddresses {
		if err := checkRedisAddress(redisAddress); err != nil {
			return nil, err
		}
		conf := &centrifuge.RedisShardConfig{
			Address: redisAddress,
		}
		if err := addRedisShardCommonSettings(conf, redisConf, credentialsProvider); err != nil {
			return nil, err
		}
		shardConfigs = append(shardConfigs, *conf)
	}

	return shardConfigs, nil
}

func CentrifugeRedisShards(n *centrifuge.Node, redisConf configtypes.Redis) ([]*centrifuge.RedisShard, string, error) {
	redisShardConfigs, err := getRedisShardConfigs(redisConf)
	if err != nil {
		return nil, "", err
	}
	redisShards := make([]*centrifuge.RedisShard, 0, len(redisShardConfigs))

	modes := make([]string, 0, len(redisShardConfigs))

	for _, shardConf := range redisShardConfigs {
		redisShard, err := centrifuge.NewRedisShard(n, shardConf)
		if err != nil {
			for _, s := range redisShards {
				s.Close()
			}
			return nil, "", err
		}
		modes = append(modes, string(redisShard.Mode()))
		redisShards = append(redisShards, redisShard)
	}

	mode := mergeModes(modes)
	if len(redisShards) > 1 {
		mode = fmt.Sprintf("sharded(%d):%s", len(modes), mode)
	}

	return redisShards, mode, nil
}

// [cluster,cluster,standalone,sentinel,sentinel] => "cluster-x2,standalone,sentinel-x2".
func mergeModes(modes []string) string {
	if len(modes) == 0 {
		return ""
	}

	var result []string
	count := 1

	for i := 1; i < len(modes); i++ {
		if modes[i] == modes[i-1] {
			count++
		} else {
			if count > 1 {
				result = append(result, fmt.Sprintf("%s-x%d", modes[i-1], count))
			} else {
				result = append(result, modes[i-1])
			}
			count = 1
		}
	}

	if count > 1 {
		result = append(result, fmt.Sprintf("%s-x%d", modes[len(modes)-1], count))
	} else {
		result = append(result, modes[len(modes)-1])
	}

	return strings.Join(result, ",")
}

// checkRedisAddress returns the errors centrifuge has for a malformed address,
// but without the address in the text: it may have a password.
func checkRedisAddress(address string) error {
	if !strings.Contains(address, "://") {
		return nil
	}
	u, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("malformed Redis address: %w", tools.HideURL(err))
	}
	if u.Scheme == "unix" || u.Path == "" {
		return nil
	}
	if _, err := strconv.Atoi(strings.TrimPrefix(u.Path, "/")); err != nil {
		return errors.New("malformed Redis address: what follows the host is not a number of Redis DB")
	}
	return nil
}
