package config

import (
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/stretchr/testify/require"
)

func TestPresenceTTLWarning(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(c *Config)
		want   string
	}{
		{"memory engine", func(c *Config) { c.Client.PresenceUpdateInterval = configtypes.Duration(time.Hour) }, ""},
		{"engine defaults", func(c *Config) { c.Engine.Type = "redis" }, ""},
		{"engine ttl longer", func(c *Config) {
			c.Engine.Type = "redis"
			c.Engine.Redis.PresenceTTL = configtypes.Duration(30 * time.Second)
			c.Client.PresenceUpdateInterval = configtypes.Duration(27 * time.Second)
		}, ""},
		{"engine ttl not longer", func(c *Config) {
			c.Engine.Type = "redis"
			c.Engine.Redis.PresenceTTL = configtypes.Duration(27 * time.Second)
			c.Client.PresenceUpdateInterval = configtypes.Duration(27 * time.Second)
		}, "engine.redis.presence_ttl (27s) is not greater than client.presence_update_interval (27s)"},
		{"engine default ttl, long interval", func(c *Config) {
			c.Engine.Type = "redis"
			c.Client.PresenceUpdateInterval = configtypes.Duration(time.Minute)
		}, "engine.redis.presence_ttl (1m0s) is not greater"},
		{"presence manager", func(c *Config) {
			c.Engine.Type = "redis"
			c.Engine.Redis.PresenceTTL = configtypes.Duration(time.Second)
			c.PresenceManager.Enabled = true
			c.PresenceManager.Type = "redis"
			c.PresenceManager.Redis.PresenceTTL = configtypes.Duration(10 * time.Second)
			c.Client.PresenceUpdateInterval = configtypes.Duration(20 * time.Second)
		}, "presence_manager.redis.presence_ttl (10s) is not greater"},
		{"redis broker presence", func(c *Config) {
			c.Engine.Type = "memory"
			c.Broker.Enabled = true
			c.Broker.Type = "redis"
			c.Client.PresenceUpdateInterval = configtypes.Duration(time.Minute)
		}, "the presence TTL of the Redis broker's presence manager (1m0s) is not greater"},
		{"redis broker, redis engine", func(c *Config) {
			c.Engine.Type = "redis"
			c.Engine.Redis.PresenceTTL = configtypes.Duration(2 * time.Minute)
			c.Broker.Enabled = true
			c.Broker.Type = "redis"
			c.Client.PresenceUpdateInterval = configtypes.Duration(time.Minute)
		}, ""},
		{"nats broker presence", func(c *Config) {
			c.Engine.Type = "memory"
			c.Broker.Enabled = true
			c.Broker.Type = "nats"
			c.Client.PresenceUpdateInterval = configtypes.Duration(time.Minute)
		}, ""},
		{"memory presence manager", func(c *Config) {
			c.Engine.Type = "redis"
			c.Engine.Redis.PresenceTTL = configtypes.Duration(time.Second)
			c.PresenceManager.Enabled = true
			c.PresenceManager.Type = "memory"
			c.Client.PresenceUpdateInterval = configtypes.Duration(20 * time.Second)
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Config{}
			tt.mutate(&c)
			w := presenceTTLWarning(c)
			if tt.want == "" {
				require.Empty(t, w)
				return
			}
			require.Contains(t, w, tt.want)
		})
	}
}

// A presence TTL not longer than the update interval starts with a warning.
func TestPresenceTTLWarningOnLoad(t *testing.T) {
	conf, meta := getConfig(t, writeConfigFile(t, "engine:\n  type: redis\n  redis:\n    presence_ttl: 20s\nclient:\n  presence_update_interval: 25s\n"))
	require.NoError(t, conf.Validate())
	require.Equal(t, []string{
		"engine.redis.presence_ttl (20s) is not greater than client.presence_update_interval (25s): presence entries expire between updates, clients disappear from presence until their next update",
	}, meta.Warnings)
	conf.Engine.Redis.PresenceLeaveOnExpire = true
	require.Contains(t, presenceTTLWarning(conf), "clients leave and join over and over")
}

// Presence with a Nats or Postgres broker and no presence_manager stays in node
// memory: a warning names the channels with presence.
func TestNodePresenceWarning(t *testing.T) {
	cfg := func(brokerType string) Config {
		c := Config{}
		c.Engine.Type = "memory"
		c.Broker.Enabled = true
		c.Broker.Type = brokerType
		c.Channel.WithoutNamespace.Presence = true
		c.Channel.Namespaces = []configtypes.ChannelNamespace{
			{Name: "chat", ChannelOptions: configtypes.ChannelOptions{Presence: true}},
			{Name: "news"},
		}
		return c
	}
	for _, typ := range []string{"nats", "postgres"} {
		w := nodePresenceWarning(cfg(typ))
		require.Equal(t, `presence of channel.without_namespace, namespace "chat" is kept in node memory with the `+typ+` broker and no presence_manager: presence is correct only with a single Centrifugo node, as presence calls return only the clients of the node asked. Configure a presence_manager, Centrifugo v7 will require one for presence`, w)
	}
	require.Empty(t, nodePresenceWarning(cfg("redis")), "the Redis broker's presence manager keeps presence in Redis")

	c := cfg("nats")
	c.PresenceManager.Enabled = true
	require.Empty(t, nodePresenceWarning(c), "an explicit presence manager")
	c = cfg("nats")
	c.Engine.Type = "redis"
	require.Empty(t, nodePresenceWarning(c), "the engine's presence manager")
	c = cfg("nats")
	c.Channel.WithoutNamespace.Presence = false
	c.Channel.Namespaces = c.Channel.Namespaces[1:]
	require.Empty(t, nodePresenceWarning(c), "no channel with presence")
}

// The warning comes at start.
func TestNodePresenceWarningOnLoad(t *testing.T) {
	conf, meta := getConfig(t, writeConfigFile(t, "broker:\n  enabled: true\n  type: nats\nchannel:\n  without_namespace:\n    presence: true\n"))
	require.NoError(t, conf.Validate())
	require.Equal(t, []string{
		"presence of channel.without_namespace is kept in node memory with the nats broker and no presence_manager: presence is correct only with a single Centrifugo node, as presence calls return only the clients of the node asked. Configure a presence_manager, Centrifugo v7 will require one for presence",
	}, meta.Warnings)
}
