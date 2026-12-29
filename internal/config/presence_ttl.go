package config

import (
	"fmt"
	"strings"
	"time"
)

// presenceTTLWarning warns when the Redis presence TTL in use is not longer
// than client.presence_update_interval. Clients update their presence once per
// interval; an entry not updated within the TTL expires, so with a TTL not longer
// than the interval clients disappear from presence until their next update.
// With presence_leave_on_expire the expiry also publishes a leave, and the next
// update a join again. A warning, not an error: such a config started before,
// and must keep starting after an upgrade.
func presenceTTLWarning(c Config) string {
	var name string
	var ttl time.Duration
	var leaveOnExpire bool
	switch {
	case c.PresenceManager.Enabled && c.PresenceManager.Type == "redis":
		name, ttl = "presence_manager.redis.presence_ttl", c.PresenceManager.Redis.PresenceTTL.ToDuration()
		leaveOnExpire = c.PresenceManager.Redis.PresenceLeaveOnExpire
	case !c.PresenceManager.Enabled && c.Engine.Type == "redis":
		name, ttl = "engine.redis.presence_ttl", c.Engine.Redis.PresenceTTL.ToDuration()
		leaveOnExpire = c.Engine.Redis.PresenceLeaveOnExpire
	case !c.PresenceManager.Enabled && c.Engine.Type == "memory" && c.Broker.Enabled && c.Broker.Type == "redis":
		// The Redis broker's presence manager, with the default TTL.
		name = "the presence TTL of the Redis broker's presence manager"
	default:
		return ""
	}
	if ttl <= 0 {
		ttl = 60 * time.Second // Centrifuge's default.
	}
	interval := c.Client.PresenceUpdateInterval.ToDuration()
	if interval <= 0 {
		interval = 25 * time.Second // Centrifuge's default.
	}
	if ttl <= interval {
		effect := "clients disappear from presence until their next update"
		if leaveOnExpire {
			effect = "clients leave and join over and over"
		}
		return fmt.Sprintf("%s (%s) is not greater than client.presence_update_interval (%s): presence entries expire between updates, %s", name, ttl, interval, effect)
	}
	return ""
}

// nodePresenceWarning warns when channels have presence kept in node memory
// with a distributed broker: a Nats or Postgres broker without a
// presence_manager (the engine left as memory). Its presence manager delivers
// join and leave to all nodes, but keeps presence on each node, so presence
// calls return only the clients of the node asked. A warning, not an error:
// such a config started before, and is correct with a single node. Centrifugo
// v7 will require a presence_manager for presence.
func nodePresenceWarning(c Config) string {
	if c.PresenceManager.Enabled || c.Engine.Type != "memory" || !c.Broker.Enabled {
		return ""
	}
	if c.Broker.Type != "nats" && c.Broker.Type != "postgres" {
		return ""
	}
	var paths []string
	if c.Channel.WithoutNamespace.Presence {
		paths = append(paths, "channel.without_namespace")
	}
	for _, ns := range c.Channel.Namespaces {
		if ns.Presence {
			paths = append(paths, fmt.Sprintf("namespace %q", ns.Name))
		}
	}
	if len(paths) == 0 {
		return ""
	}
	return fmt.Sprintf("presence of %s is kept in node memory with the %s broker and no presence_manager: presence is correct only with a single Centrifugo node, as presence calls return only the clients of the node asked. Configure a presence_manager, Centrifugo v7 will require one for presence", strings.Join(paths, ", "), c.Broker.Type)
}

// memoryPresenceManagerWarning warns when channels have join/leave with a memory
// presence_manager and a distributed broker or engine. The presence manager
// delivers join and leave, so with an explicit memory one they reach only clients
// of the same node. A warning, not an error: such a config started before, when the
// broker delivered them to all nodes, and is correct with a single node.
func memoryPresenceManagerWarning(c Config) string {
	if !c.PresenceManager.Enabled || c.PresenceManager.Type != "memory" {
		return ""
	}
	broker := c.Engine.Type
	if c.Broker.Enabled {
		broker = c.Broker.Type
	}
	if broker == "memory" {
		return ""
	}
	var paths []string
	if c.Channel.WithoutNamespace.JoinLeave {
		paths = append(paths, "channel.without_namespace")
	}
	for _, ns := range c.Channel.Namespaces {
		if ns.JoinLeave {
			paths = append(paths, fmt.Sprintf("namespace %q", ns.Name))
		}
	}
	if len(paths) == 0 {
		return ""
	}
	return fmt.Sprintf("join and leave messages of %s reach only clients connected to the same Centrifugo node, as presence_manager.type is memory: this is correct only with a single node. Configure a Redis presence_manager, or remove the presence_manager section", strings.Join(paths, ", "))
}
