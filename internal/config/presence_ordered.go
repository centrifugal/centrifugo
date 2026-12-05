package config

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
