package config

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
