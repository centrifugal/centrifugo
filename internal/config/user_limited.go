package config

import (
	"fmt"
	"strings"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
)

// userLimitedChannelWarnings returns a warning for each namespace that allows
// user-limited channels together with an allow_*_for_client option. The user
// list in a user-limited channel name is only checked on subscribe, so a
// *_for_client permission lets any authenticated client publish into, read
// presence of, or read history of another user's channel. The
// *_for_subscriber variants keep the user-limited boundary.
func userLimitedChannelWarnings(cfg Config) []string {
	var warnings []string
	check := func(path string, opts configtypes.ChannelOptions) {
		if !opts.UserLimitedChannels {
			return
		}
		var options []string
		if opts.PublishForClient {
			options = append(options, "allow_publish_for_client")
		}
		if opts.PresenceForClient {
			options = append(options, "allow_presence_for_client")
		}
		if opts.HistoryForClient {
			options = append(options, "allow_history_for_client")
		}
		if opts.Map.AllowPublishForClient {
			options = append(options, "map.allow_publish_for_client")
		}
		if opts.Map.AllowRemoveForClient {
			options = append(options, "map.allow_remove_for_client")
		}
		if len(options) == 0 {
			return
		}
		warnings = append(warnings, fmt.Sprintf(
			"%s: allow_user_limited_channels is set together with %s; user-limited channels only restrict subscribe, so any client allowed by these options can use other users' channels, consider the *_for_subscriber variants",
			path, strings.Join(options, ", "),
		))
	}
	check("channel.without_namespace", cfg.Channel.WithoutNamespace)
	for _, ns := range cfg.Channel.Namespaces {
		check(fmt.Sprintf("channel.namespaces[%s]", ns.Name), ns.ChannelOptions)
	}
	return warnings
}
