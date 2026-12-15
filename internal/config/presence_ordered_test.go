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
