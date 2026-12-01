package rawdevice

import (
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/stretchr/testify/require"
)

func TestValidateAggregateChannel(t *testing.T) {
	t.Run("default config is valid", func(t *testing.T) {
		cfg := config.Config{Channel: configtypes.Channel{PrivatePrefix: "$"}}
		require.NoError(t, validateAggregateChannel(testConfig(), cfg))
	})

	t.Run("empty aggregate with empty private prefix is valid", func(t *testing.T) {
		rd := testConfig()
		rd.AggregateChannel = ""
		require.NoError(t, validateAggregateChannel(rd, config.Config{}))
	})

	t.Run("non private channel is rejected", func(t *testing.T) {
		rd := testConfig()
		rd.AggregateChannel = "device:events"
		cfg := config.Config{Channel: configtypes.Channel{PrivatePrefix: "$"}}
		require.ErrorContains(t, validateAggregateChannel(rd, cfg), "must start with channel.private_prefix")
	})

	t.Run("empty private prefix is rejected", func(t *testing.T) {
		cfg := config.Config{Channel: configtypes.Channel{PrivatePrefix: ""}}
		require.ErrorContains(t, validateAggregateChannel(testConfig(), cfg), "requires channel.private_prefix")
	})

	t.Run("auth channel is rejected", func(t *testing.T) {
		rd := testConfig()
		rd.AggregateChannel = rd.AuthChannel
		cfg := config.Config{Channel: configtypes.Channel{PrivatePrefix: "$"}}
		require.ErrorContains(t, validateAggregateChannel(rd, cfg), "must not be the same as auth_channel")
	})

	t.Run("command channel is rejected", func(t *testing.T) {
		rd := testConfig()
		rd.AggregateChannel = rd.commandChannel("dev1")
		cfg := config.Config{Channel: configtypes.Channel{PrivatePrefix: "$"}}
		require.ErrorContains(t, validateAggregateChannel(rd, cfg), "must not match the command channel naming scheme")
	})
}
