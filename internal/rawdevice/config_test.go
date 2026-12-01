package rawdevice

import (
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/stretchr/testify/require"
)

func validRawDeviceTypes() configtypes.RawDevice {
	return configtypes.RawDevice{
		Enabled:                       true,
		Path:                          "/socket",
		MaxConnections:                10,
		MaxUnauthenticatedConnections: 5,
		MaxConnectionsPerDevice:       2,
		MaxMessageSize:                1024,
		WriteQueueSize:                8,
		ReadTimeout:                   configtypes.Duration(2 * time.Second),
		WriteTimeout:                  configtypes.Duration(3 * time.Second),
		IdleTimeout:                   configtypes.Duration(4 * time.Second),
		AuthTimeout:                   configtypes.Duration(5 * time.Second),
		AuthChannel:                   "$device:auth",
		EventChannelPrefix:            "$device:",
		CommandChannelSuffix:          ":cmd",
		ConnectionResponsePrefix:      "$connection:",
		AggregateChannel:              "$device:events",
		AllowedOrigins:                []string{"https://example.com"},
	}
}

func TestConfigFromTypes(t *testing.T) {
	cfg, err := configFromTypes(validRawDeviceTypes())
	require.NoError(t, err)
	require.Equal(t, "/socket", cfg.Path)
	require.Equal(t, 1024, cfg.MaxMessageSize)
	require.Equal(t, 2*time.Second, cfg.ReadTimeout)
	require.Equal(t, 5*time.Second, cfg.AuthTimeout)
	require.Equal(t, "$connection:cid:response", cfg.responseChannel("cid"))
	require.Equal(t, "$device:events", cfg.AggregateChannel)
}

func TestConfigFromTypesAllowsEmptyAggregateChannel(t *testing.T) {
	rd := validRawDeviceTypes()
	rd.AggregateChannel = ""
	cfg, err := configFromTypes(rd)
	require.NoError(t, err)
	require.Empty(t, cfg.AggregateChannel)
}

func TestConfigFromTypesHeartbeatAndLimits(t *testing.T) {
	rd := validRawDeviceTypes()
	rd.PingInterval = configtypes.Duration(25 * time.Second)
	rd.PongTimeout = configtypes.Duration(10 * time.Second)
	rd.MaxUpstreamMessagesPerSecond = 10
	rd.MaxUpstreamMessageBurst = 3
	rd.MaxConnectionsPerSecond = 20
	rd.MaxConnectionsPerIPPerSecond = 4
	rd.TrustForwardedFor = true
	cfg, err := configFromTypes(rd)
	require.NoError(t, err)
	require.Equal(t, 25*time.Second, cfg.PingInterval)
	require.Equal(t, 10*time.Second, cfg.PongTimeout)
	require.Equal(t, 10, cfg.MaxUpstreamMessagesPerSecond)
	require.Equal(t, 3, cfg.MaxUpstreamMessageBurst)
	require.Equal(t, 20, cfg.MaxConnectionsPerSecond)
	require.Equal(t, 4, cfg.MaxConnectionsPerIPPerSecond)
	require.True(t, cfg.TrustForwardedFor)
}

func TestConfigFromTypesRejectsInvalid(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(rd *configtypes.RawDevice)
	}{
		{name: "path without slash", mutate: func(rd *configtypes.RawDevice) { rd.Path = "socket" }},
		{name: "root path", mutate: func(rd *configtypes.RawDevice) { rd.Path = "/" }},
		{name: "path with space", mutate: func(rd *configtypes.RawDevice) { rd.Path = "/so cket" }},
		{name: "negative max connections", mutate: func(rd *configtypes.RawDevice) { rd.MaxConnections = -1 }},
		{name: "zero message size", mutate: func(rd *configtypes.RawDevice) { rd.MaxMessageSize = 0 }},
		{name: "zero queue", mutate: func(rd *configtypes.RawDevice) { rd.WriteQueueSize = 0 }},
		{name: "zero read timeout", mutate: func(rd *configtypes.RawDevice) { rd.ReadTimeout = 0 }},
		{name: "empty auth channel", mutate: func(rd *configtypes.RawDevice) { rd.AuthChannel = "" }},
		{name: "wildcard channel", mutate: func(rd *configtypes.RawDevice) { rd.EventChannelPrefix = "$device:*" }},
		{name: "channel with space", mutate: func(rd *configtypes.RawDevice) { rd.ConnectionResponsePrefix = "$conn ection:" }},
		{name: "aggregate wildcard", mutate: func(rd *configtypes.RawDevice) { rd.AggregateChannel = "$device:*" }},
		{name: "aggregate with space", mutate: func(rd *configtypes.RawDevice) { rd.AggregateChannel = "$device:ev ents" }},
		{name: "aggregate matches command channel", mutate: func(rd *configtypes.RawDevice) { rd.AggregateChannel = "$device:dev1:cmd" }},
		{name: "negative ping interval", mutate: func(rd *configtypes.RawDevice) { rd.PingInterval = configtypes.Duration(-time.Second) }},
		{name: "negative pong timeout", mutate: func(rd *configtypes.RawDevice) { rd.PongTimeout = configtypes.Duration(-time.Second) }},
		{name: "ping without pong timeout", mutate: func(rd *configtypes.RawDevice) {
			rd.PingInterval = configtypes.Duration(time.Second)
			rd.PongTimeout = 0
		}},
		{name: "negative message rate", mutate: func(rd *configtypes.RawDevice) { rd.MaxUpstreamMessagesPerSecond = -1 }},
		{name: "negative message burst", mutate: func(rd *configtypes.RawDevice) { rd.MaxUpstreamMessageBurst = -1 }},
		{name: "negative connections rate", mutate: func(rd *configtypes.RawDevice) { rd.MaxConnectionsPerSecond = -1 }},
		{name: "negative per-ip rate", mutate: func(rd *configtypes.RawDevice) { rd.MaxConnectionsPerIPPerSecond = -1 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rd := validRawDeviceTypes()
			tc.mutate(&rd)
			_, err := configFromTypes(rd)
			require.Error(t, err)
		})
	}
}
