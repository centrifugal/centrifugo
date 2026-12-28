package config

import (
	"errors"
	"fmt"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
)

// PresenceOrdered tells whether the channel has ordered presence
// (presence_ordered) in the current config: a reload turns it on or off.
// Presence managers use it as their per-channel check.
func (n *Container) PresenceOrdered(channel string) bool {
	chOpts, ok, err := n.ChannelOptionsRef(channel)
	return err == nil && ok && chOpts.PresenceOrdered
}

// HasPresenceOrdered tells whether presence_ordered is on for top level
// channel options or for any namespace.
func (c Config) HasPresenceOrdered() bool {
	if c.Channel.WithoutNamespace.PresenceOrdered {
		return true
	}
	for _, ns := range c.Channel.Namespaces {
		if ns.PresenceOrdered {
			return true
		}
	}
	return false
}

// validatePresenceOrdered refuses presence_ordered where the config alone shows
// that the Redis presence manager can't provide it, so checkconfig and a reload
// reject such a config before a start does (which also refuses Redis Cluster,
// see confighelpers).
func (c Config) validatePresenceOrdered() error {
	if !c.HasPresenceOrdered() {
		return nil
	}
	switch {
	case c.PresenceManager.Enabled:
		if c.PresenceManager.Type == "redis" {
			return validateRedisPresenceOrdered("presence_manager.redis", c.PresenceManager.Redis.RedisPresenceManagerCommon)
		}
	case c.Engine.Type == "redis":
		return validateRedisPresenceOrdered("engine.redis", c.Engine.Redis.RedisPresenceManagerCommon)
	case c.Engine.Type == "memory" && c.Broker.Enabled && c.Broker.Type == "redis":
		// The Redis broker's presence manager has no options of its own.
		return errors.New("presence_ordered with a Redis broker requires a configured presence_manager, with presence_leave_on_expire if it is a Redis one")
	}
	return nil
}

func validateRedisPresenceOrdered(path string, redis configtypes.RedisPresenceManagerCommon) error {
	if redis.PresenceHashFieldTTL {
		return fmt.Errorf("presence_ordered is not available with %s.presence_hash_field_ttl", path)
	}
	if !redis.PresenceLeaveOnExpire {
		return fmt.Errorf("presence_ordered requires %s.presence_leave_on_expire", path)
	}
	return nil
}
