package rawdevice

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
)

// deviceIDPattern is deliberately strict: the device id becomes part of
// server generated channel names, so characters which could alter the channel
// namespace (":", "$", whitespace) are rejected.
var deviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// validDeviceID reports whether the backend supplied device id may be used in
// a channel name.
func validDeviceID(deviceID string) bool {
	return deviceIDPattern.MatchString(deviceID)
}

// Config is the normalized runtime configuration of the raw device endpoint.
type Config struct {
	Path                          string
	MaxConnections                int
	MaxUnauthenticatedConnections int
	MaxConnectionsPerDevice       int
	MaxMessageSize                int
	WriteQueueSize                int
	ReadTimeout                   time.Duration
	WriteTimeout                  time.Duration
	IdleTimeout                   time.Duration
	AuthTimeout                   time.Duration
	PingInterval                  time.Duration
	PongTimeout                   time.Duration
	MaxUpstreamMessagesPerSecond  int
	MaxUpstreamMessageBurst       int
	MaxConnectionsPerSecond       int
	MaxConnectionsPerIPPerSecond  int
	TrustForwardedFor             bool
	AuthChannel                   string
	EventChannelPrefix            string
	CommandChannelSuffix          string
	ConnectionResponsePrefix      string
	AggregateChannel              string
	AllowedOrigins                []string
}

// configFromTypes validates and converts the configuration types used by the
// config package. Validation happens again here because an extension may be
// set up without going through config.Config.Validate.
func configFromTypes(rd configtypes.RawDevice) (Config, error) {
	if !strings.HasPrefix(rd.Path, "/") || rd.Path == "/" {
		return Config{}, fmt.Errorf("path must start with / and must not be /")
	}
	if strings.ContainsAny(rd.Path, " \t\r\n{}") {
		return Config{}, fmt.Errorf("path must not contain whitespace, { or }")
	}
	if rd.MaxConnections < 0 {
		return Config{}, fmt.Errorf("max_connections must not be negative")
	}
	if rd.MaxUnauthenticatedConnections < 0 {
		return Config{}, fmt.Errorf("max_unauthenticated_connections must not be negative")
	}
	if rd.MaxConnectionsPerDevice < 0 {
		return Config{}, fmt.Errorf("max_connections_per_device must not be negative")
	}
	if rd.MaxMessageSize <= 0 {
		return Config{}, fmt.Errorf("max_message_size must be positive")
	}
	if rd.WriteQueueSize <= 0 {
		return Config{}, fmt.Errorf("write_queue_size must be positive")
	}
	durations := []struct {
		name  string
		value configtypes.Duration
	}{
		{"read_timeout", rd.ReadTimeout},
		{"write_timeout", rd.WriteTimeout},
		{"idle_timeout", rd.IdleTimeout},
		{"auth_timeout", rd.AuthTimeout},
	}
	for _, d := range durations {
		if d.value.ToDuration() <= 0 {
			return Config{}, fmt.Errorf("%s must be positive", d.name)
		}
	}
	if rd.PingInterval.ToDuration() < 0 {
		return Config{}, fmt.Errorf("ping_interval must not be negative")
	}
	if rd.PongTimeout.ToDuration() < 0 {
		return Config{}, fmt.Errorf("pong_timeout must not be negative")
	}
	if rd.PingInterval.ToDuration() > 0 && rd.PongTimeout.ToDuration() <= 0 {
		return Config{}, fmt.Errorf("pong_timeout must be positive when ping_interval is enabled")
	}
	if rd.MaxUpstreamMessagesPerSecond < 0 {
		return Config{}, fmt.Errorf("max_upstream_messages_per_second must not be negative")
	}
	if rd.MaxUpstreamMessageBurst < 0 {
		return Config{}, fmt.Errorf("max_upstream_message_burst must not be negative")
	}
	if rd.MaxConnectionsPerSecond < 0 {
		return Config{}, fmt.Errorf("max_connections_per_second must not be negative")
	}
	if rd.MaxConnectionsPerIPPerSecond < 0 {
		return Config{}, fmt.Errorf("max_connections_per_ip_per_second must not be negative")
	}
	channels := []struct {
		name  string
		value string
	}{
		{"auth_channel", rd.AuthChannel},
		{"event_channel_prefix", rd.EventChannelPrefix},
		{"command_channel_suffix", rd.CommandChannelSuffix},
		{"connection_response_prefix", rd.ConnectionResponsePrefix},
	}
	for _, ch := range channels {
		if ch.value == "" {
			return Config{}, fmt.Errorf("%s must not be empty", ch.name)
		}
		if strings.ContainsAny(ch.value, "* \t\r\n") {
			return Config{}, fmt.Errorf("%s must not contain * or whitespace", ch.name)
		}
	}
	messageBurst := rd.MaxUpstreamMessageBurst
	if rd.MaxUpstreamMessagesPerSecond > 0 && messageBurst == 0 {
		messageBurst = 1
	}
	cfg := Config{
		Path:                          rd.Path,
		MaxConnections:                rd.MaxConnections,
		MaxUnauthenticatedConnections: rd.MaxUnauthenticatedConnections,
		MaxConnectionsPerDevice:       rd.MaxConnectionsPerDevice,
		MaxMessageSize:                rd.MaxMessageSize,
		WriteQueueSize:                rd.WriteQueueSize,
		ReadTimeout:                   rd.ReadTimeout.ToDuration(),
		WriteTimeout:                  rd.WriteTimeout.ToDuration(),
		IdleTimeout:                   rd.IdleTimeout.ToDuration(),
		AuthTimeout:                   rd.AuthTimeout.ToDuration(),
		PingInterval:                  rd.PingInterval.ToDuration(),
		PongTimeout:                   rd.PongTimeout.ToDuration(),
		MaxUpstreamMessagesPerSecond:  rd.MaxUpstreamMessagesPerSecond,
		MaxUpstreamMessageBurst:       messageBurst,
		MaxConnectionsPerSecond:       rd.MaxConnectionsPerSecond,
		MaxConnectionsPerIPPerSecond:  rd.MaxConnectionsPerIPPerSecond,
		TrustForwardedFor:             rd.TrustForwardedFor,
		AuthChannel:                   rd.AuthChannel,
		EventChannelPrefix:            rd.EventChannelPrefix,
		CommandChannelSuffix:          rd.CommandChannelSuffix,
		ConnectionResponsePrefix:      rd.ConnectionResponsePrefix,
		AggregateChannel:              rd.AggregateChannel,
		AllowedOrigins:                rd.AllowedOrigins,
	}
	if cfg.AggregateChannel != "" {
		if strings.ContainsAny(cfg.AggregateChannel, "* \t\r\n") {
			return Config{}, fmt.Errorf("aggregate_channel must not contain * or whitespace")
		}
		if _, ok := cfg.commandChannelDevice(cfg.AggregateChannel); ok {
			return Config{}, fmt.Errorf("aggregate_channel must not match the command channel naming scheme")
		}
	}
	return cfg, nil
}

// responseChannel is the per-connection channel receiving authentication and
// command responses.
func (c Config) responseChannel(connectionID string) string {
	return c.ConnectionResponsePrefix + connectionID + ":response"
}

// eventChannel is the per-device channel for server originated events. It is
// not used in M1 and defines the frozen naming for the next milestones.
func (c Config) eventChannel(deviceID string) string {
	return c.EventChannelPrefix + deviceID + ":event"
}

// commandChannel is the per-device channel for server originated commands.
func (c Config) commandChannel(deviceID string) string {
	return c.EventChannelPrefix + deviceID + c.CommandChannelSuffix
}

// commandChannelDevice extracts and validates the device id from a command
// channel. It reports false for any other channel, including event channels.
func (c Config) commandChannelDevice(channel string) (string, bool) {
	if !strings.HasPrefix(channel, c.EventChannelPrefix) || !strings.HasSuffix(channel, c.CommandChannelSuffix) {
		return "", false
	}
	deviceID := strings.TrimPrefix(channel, c.EventChannelPrefix)
	deviceID = strings.TrimSuffix(deviceID, c.CommandChannelSuffix)
	if !validDeviceID(deviceID) {
		return "", false
	}
	return deviceID, true
}
