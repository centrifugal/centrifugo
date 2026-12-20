package config

import (
	"fmt"
	"strings"
	"time"
)

// presenceTTLWarning warns when the Redis presence TTL in use is not longer
// than client.presence_update_interval. Clients update their presence once per
// interval; an entry not updated within the TTL expires, and with join/leave
// the expiry publishes a leave, the next update a join again. A TTL not longer
// than the interval makes every client of such a channel leave and join over
// and over. A warning, not an error: such a config started before join/leave
// came from the expiry sweep, and must keep starting after an upgrade.
func presenceTTLWarning(c Config) string {
	var name string
	var ttl time.Duration
	switch {
	case c.PresenceManager.Enabled && c.PresenceManager.Type == "redis":
		name, ttl = "presence_manager.redis.presence_ttl", c.PresenceManager.Redis.PresenceTTL.ToDuration()
	case !c.PresenceManager.Enabled && c.Engine.Type == "redis":
		name, ttl = "engine.redis.presence_ttl", c.Engine.Redis.PresenceTTL.ToDuration()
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
		return fmt.Sprintf("%s (%s) is not greater than client.presence_update_interval (%s): presence entries expire between updates, clients leave and join over and over", name, ttl, interval)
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
