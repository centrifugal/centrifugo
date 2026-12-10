package config

import (
	"strings"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/stretchr/testify/require"
)

func TestUserLimitedChannelWarnings(t *testing.T) {
	cfg := Config{}
	cfg.Channel.WithoutNamespace.UserLimitedChannels = true
	cfg.Channel.WithoutNamespace.HistoryForClient = true
	cfg.Channel.Namespaces = []configtypes.ChannelNamespace{
		{
			Name: "safe",
			ChannelOptions: configtypes.ChannelOptions{
				UserLimitedChannels:   true,
				SubscribeForClient:    true,
				PublishForSubscriber:  true,
				PresenceForSubscriber: true,
				HistoryForSubscriber:  true,
			},
		},
		{
			Name: "unsafe",
			ChannelOptions: configtypes.ChannelOptions{
				UserLimitedChannels: true,
				PublishForClient:    true,
				PresenceForClient:   true,
			},
		},
		{
			Name: "not_user_limited",
			ChannelOptions: configtypes.ChannelOptions{
				PublishForClient: true,
			},
		},
	}

	warnings := userLimitedChannelWarnings(cfg)
	require.Len(t, warnings, 2)
	require.True(t, strings.HasPrefix(warnings[0], "channel.without_namespace:"))
	require.Contains(t, warnings[0], "allow_history_for_client")
	require.True(t, strings.HasPrefix(warnings[1], "channel.namespaces[unsafe]:"))
	require.Contains(t, warnings[1], "allow_publish_for_client, allow_presence_for_client")
}

func TestUserLimitedChannelWarningsMap(t *testing.T) {
	cfg := Config{}
	cfg.Channel.Namespaces = []configtypes.ChannelNamespace{
		{
			Name: "map",
			ChannelOptions: configtypes.ChannelOptions{
				UserLimitedChannels: true,
				Map: configtypes.MapConfig{
					AllowPublishForClient: true,
					AllowRemoveForClient:  true,
				},
			},
		},
	}
	warnings := userLimitedChannelWarnings(cfg)
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "map.allow_publish_for_client, map.allow_remove_for_client")
}
