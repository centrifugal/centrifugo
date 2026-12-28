package config

import (
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/stretchr/testify/require"
)

func TestPresenceOrdered(t *testing.T) {
	cfg := DefaultConfig()
	require.False(t, cfg.HasPresenceOrdered())

	cfg.Channel.WithoutNamespace.PresenceOrdered = true
	require.ErrorContains(t, cfg.Validate(), "presence_ordered requires presence")
	cfg.Channel.WithoutNamespace.Presence = true
	require.NoError(t, cfg.Validate())
	require.True(t, cfg.HasPresenceOrdered())

	cfg = DefaultConfig()
	cfg.Channel.Namespaces = []configtypes.ChannelNamespace{{Name: "aa"}, {Name: "bb", ChannelOptions: configtypes.ChannelOptions{PresenceOrdered: true}}}
	require.ErrorContains(t, cfg.Validate(), "presence_ordered requires presence")
	cfg.Channel.Namespaces[1].Presence = true
	require.NoError(t, cfg.Validate())
	require.True(t, cfg.HasPresenceOrdered())
}

// The config alone shows that a Redis presence manager can't order presence.
func TestValidatePresenceOrderedRedis(t *testing.T) {
	redis := func(leaveOnExpire, hashFieldTTL bool) configtypes.RedisPresenceManagerCommon {
		return configtypes.RedisPresenceManagerCommon{PresenceLeaveOnExpire: leaveOnExpire, PresenceHashFieldTTL: hashFieldTTL}
	}
	for _, tt := range []struct {
		name   string
		mutate func(*Config)
		err    string
	}{
		{"memory engine", func(*Config) {}, ""},
		{"redis engine", func(c *Config) { c.Engine.Type = "redis" }, "presence_ordered requires engine.redis.presence_leave_on_expire"},
		{"redis engine with leaves", func(c *Config) {
			c.Engine.Type = "redis"
			c.Engine.Redis.RedisPresenceManagerCommon = redis(true, false)
		}, ""},
		{"redis engine with hash field ttl", func(c *Config) {
			c.Engine.Type = "redis"
			c.Engine.Redis.RedisPresenceManagerCommon = redis(true, true)
		}, "engine.redis.presence_hash_field_ttl"},
		{"redis presence manager", func(c *Config) {
			c.PresenceManager.Enabled, c.PresenceManager.Type = true, "redis"
		}, "presence_ordered requires presence_manager.redis.presence_leave_on_expire"},
		{"memory presence manager with redis engine", func(c *Config) {
			c.Engine.Type = "redis"
			c.PresenceManager.Enabled, c.PresenceManager.Type = true, "memory"
		}, ""},
		{"redis broker without presence manager", func(c *Config) {
			c.Broker.Enabled, c.Broker.Type = true, "redis"
		}, "requires a configured presence_manager"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tt.mutate(&cfg)
			require.NoError(t, cfg.Validate(), "without presence_ordered")
			cfg.Channel.WithoutNamespace.Presence = true
			cfg.Channel.WithoutNamespace.PresenceOrdered = true
			if tt.err == "" {
				require.NoError(t, cfg.Validate())
				return
			}
			require.ErrorContains(t, cfg.Validate(), tt.err)
		})
	}
}
