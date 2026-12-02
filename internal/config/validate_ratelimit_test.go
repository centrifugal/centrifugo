package config

import (
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/stretchr/testify/require"
)

func TestValidateRateLimit(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Client.RateLimit.Action = configtypes.RateLimitActionDisconnect
	cfg.Client.RateLimit.ClientCommand = configtypes.ClientCommandRateLimit{
		Enabled: true,
		Total: configtypes.BucketContainer{
			Enabled: true,
			Buckets: configtypes.Buckets{
				{Interval: configtypes.Duration(time.Second), Rate: 100},
				{Interval: configtypes.Duration(time.Minute), Rate: 1200},
			},
		},
	}
	require.NoError(t, cfg.Validate())

	for _, tt := range []struct {
		name   string
		modify func(c *Config)
		err    string
	}{
		{"unknown action", func(c *Config) { c.Client.RateLimit.Action = "drop" }, `unknown action "drop"`},
		{"unknown total action", func(c *Config) { c.Client.RateLimit.ClientCommand.Total.Action = "drop" }, `unknown action "drop"`},
		{"interval not set", func(c *Config) { c.Client.RateLimit.ClientCommand.Total.Buckets[0].Interval = 0 }, "bucket interval not set"},
		{"interval too short", func(c *Config) {
			c.Client.RateLimit.ClientCommand.Total.Buckets[0].Interval = configtypes.Duration(time.Millisecond)
		}, "less than 1 second"},
		{"interval too long", func(c *Config) {
			c.Client.RateLimit.ClientCommand.Total.Buckets[1].Interval = configtypes.Duration(2 * time.Hour)
		}, "greater than 1 hour"},
		{"rate not set", func(c *Config) { c.Client.RateLimit.ClientCommand.Total.Buckets[0].Rate = 0 }, "bucket rate not set"},
		{"negative rate", func(c *Config) { c.Client.RateLimit.ClientCommand.Total.Buckets[0].Rate = -1 }, "can't be negative"},
		{"more than one per nanosecond", func(c *Config) {
			c.Client.RateLimit.ClientCommand.Total.Buckets[0].Rate = int64(time.Second) + 1
		}, "more than one per nanosecond"},
		{"enabled without buckets", func(c *Config) { c.Client.RateLimit.ClientCommand.Total.Buckets = nil }, "enabled but has no buckets"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cfg
			c.Client.RateLimit.ClientCommand.Total.Buckets = append(configtypes.Buckets(nil), cfg.Client.RateLimit.ClientCommand.Total.Buckets...)
			tt.modify(&c)
			require.ErrorContains(t, c.Validate(), tt.err)
		})
	}
}
