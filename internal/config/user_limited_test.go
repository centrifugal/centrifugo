package config

import (
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/stretchr/testify/require"
)

func TestUserLimitedChannelWarnings(t *testing.T) {
	const prefix = "channel.namespaces[personal]: user-limited channels restrict only subscribing. "
	history := func(o configtypes.ChannelOptions) configtypes.ChannelOptions {
		o.HistorySize = 10
		o.HistoryTTL = configtypes.Duration(time.Minute)
		return o
	}

	tests := []struct {
		name string
		opts configtypes.ChannelOptions
		want string // empty when no warning is expected
	}{
		{
			name: "publish and history",
			opts: history(configtypes.ChannelOptions{PublishForClient: true, HistoryForClient: true}),
			want: prefix + "Because allow_publish_for_client and allow_history_for_client are on, any authenticated client can publish into, and read history of, user-limited channels it is not listed in.",
		},
		{
			name: "publish, presence and history",
			opts: history(configtypes.ChannelOptions{PublishForClient: true, Presence: true, PresenceForClient: true, HistoryForClient: true}),
			want: prefix + "Because allow_publish_for_client, allow_presence_for_client, and allow_history_for_client are on, any authenticated client can publish into, read presence of, and read history of, user-limited channels it is not listed in.",
		},
		{
			name: "publish with explicit stream subscription type",
			opts: configtypes.ChannelOptions{SubscriptionType: "stream", PublishForClient: true},
			want: prefix + "Because allow_publish_for_client is on, any authenticated client can publish into user-limited channels it is not listed in.",
		},
		{
			name: "anonymous presence, authenticated publish",
			opts: configtypes.ChannelOptions{PublishForClient: true, Presence: true, PresenceForClient: true, PresenceForAnonymous: true},
			want: prefix + "Because allow_publish_for_client is on, any authenticated client can publish into user-limited channels it is not listed in. Because allow_presence_for_client and allow_presence_for_anonymous are on, any client, including anonymous, can read presence of user-limited channels it is not listed in.",
		},
		{
			name: "map publish and remove",
			opts: configtypes.ChannelOptions{SubscriptionType: "map", Map: configtypes.MapConfig{AllowPublishForClient: true, AllowRemoveForClient: true}},
			want: prefix + "Because map.allow_publish_for_client and map.allow_remove_for_client are on, any authenticated client can write map keys into, and remove map keys from, user-limited channels it is not listed in.",
		},
		{
			name: "anonymous map publish",
			opts: configtypes.ChannelOptions{SubscriptionType: "map", Map: configtypes.MapConfig{AllowPublishForClient: true, AllowPublishForAnonymous: true}},
			want: prefix + "Because map.allow_publish_for_client and map.allow_publish_for_anonymous are on, any client, including anonymous, can write map keys into user-limited channels it is not listed in.",
		},
		{
			name: "subscriber options only",
			opts: history(configtypes.ChannelOptions{
				SubscribeForClient: true, PublishForSubscriber: true, Presence: true, PresenceForSubscriber: true, HistoryForSubscriber: true,
			}),
		},
		{
			name: "anonymous options without client options",
			opts: history(configtypes.ChannelOptions{PublishForAnonymous: true, Presence: true, PresenceForAnonymous: true, HistoryForAnonymous: true}),
		},
		{
			name: "history off",
			opts: configtypes.ChannelOptions{HistoryForClient: true},
		},
		{
			name: "history without ttl",
			opts: configtypes.ChannelOptions{HistoryForClient: true, HistorySize: 10},
		},
		{
			name: "history without size",
			opts: configtypes.ChannelOptions{HistoryForClient: true, HistoryTTL: configtypes.Duration(time.Minute)},
		},
		{
			name: "presence off",
			opts: configtypes.ChannelOptions{PresenceForClient: true, PresenceForAnonymous: true},
		},
		{
			name: "publish proxy",
			opts: configtypes.ChannelOptions{PublishForClient: true, PublishProxyEnabled: true},
		},
		{
			name: "subscribe stream proxy",
			opts: configtypes.ChannelOptions{PublishForClient: true, SubscribeStreamProxyEnabled: true},
		},
		{
			name: "publish in map namespace",
			opts: configtypes.ChannelOptions{SubscriptionType: "map", PublishForClient: true},
		},
		{
			name: "publish in shared_poll namespace",
			opts: configtypes.ChannelOptions{SubscriptionType: "shared_poll", PublishForClient: true},
		},
		{
			name: "map publish proxy",
			opts: configtypes.ChannelOptions{SubscriptionType: "map", Map: configtypes.MapConfig{AllowPublishForClient: true, PublishProxyEnabled: true}},
		},
		{
			name: "map remove proxy",
			opts: configtypes.ChannelOptions{SubscriptionType: "map", Map: configtypes.MapConfig{AllowRemoveForClient: true, RemoveProxyEnabled: true}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			opts.UserLimitedChannels = true
			cfg := Config{}
			cfg.Channel.Namespaces = []configtypes.ChannelNamespace{{Name: "personal", ChannelOptions: opts}}
			warnings := userLimitedChannelWarnings(cfg)
			if tt.want == "" {
				require.Empty(t, warnings)
				return
			}
			require.Equal(t, []string{tt.want}, warnings)
		})
	}
}

func TestUserLimitedChannelWarningsWithoutNamespace(t *testing.T) {
	cfg := Config{}
	cfg.Channel.WithoutNamespace.UserLimitedChannels = true
	cfg.Channel.WithoutNamespace.PublishForClient = true
	cfg.Channel.Namespaces = []configtypes.ChannelNamespace{
		{Name: "public", ChannelOptions: configtypes.ChannelOptions{PublishForClient: true}},
	}
	require.Equal(t, []string{
		"channel.without_namespace: user-limited channels restrict only subscribing. Because allow_publish_for_client is on, any authenticated client can publish into user-limited channels it is not listed in.",
	}, userLimitedChannelWarnings(cfg))
}

func TestUserLimitedChannelWarningsInsecure(t *testing.T) {
	cfg := Config{}
	cfg.Client.Insecure = true
	cfg.Channel.WithoutNamespace.UserLimitedChannels = true
	cfg.Channel.WithoutNamespace.PublishForClient = true
	require.Empty(t, userLimitedChannelWarnings(cfg))
}
