package natsbroker

import (
	"context"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/centrifugal/centrifuge"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

// In raw mode a channel must not reach the subjects nodes use to exchange
// control messages, whatever the prefix and the replacements are.
func TestRawModeInternalSubjects(t *testing.T) {
	raw := configtypes.RawModeConfig{Enabled: true}
	replaced := configtypes.RawModeConfig{Enabled: true, ChannelReplacements: map[string]string{":": "."}}
	samePrefix := configtypes.RawModeConfig{Enabled: true, Prefix: "centrifugo."}
	otherPrefix := configtypes.RawModeConfig{Enabled: true, Prefix: "raw."}
	tests := []struct {
		name      string
		raw       configtypes.RawModeConfig
		channel   string
		supported bool
	}{
		{"control", raw, "centrifugo.control", false},
		{"node", raw, "centrifugo.node.some-id", false},
		{"control_replacement", replaced, "centrifugo:control", false},
		{"node_replacement", replaced, "centrifugo:node:some-id", false},
		{"control_prefix", samePrefix, "control", false},
		{"node_prefix", samePrefix, "node.some-id", false},
		{"other_channel", raw, "news", true},
		{"below_control", raw, "centrifugo.control.news", true},
		{"similar_to_control", raw, "centrifugo.controls", true},
		{"similar_to_node", raw, "centrifugo.nodes.news", true},
		{"separated_by_prefix", otherPrefix, "centrifugo.control", true},
		{"not_raw_mode", configtypes.RawModeConfig{}, "centrifugo.control", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, allowWildcards := range []bool{false, true} {
				b, err := New(nil, Config{
					NatsPrefixed:   configtypes.NatsPrefixed{Prefix: "centrifugo"},
					AllowWildcards: allowWildcards,
					RawMode:        tt.raw,
				})
				require.NoError(t, err)
				require.Equal(t, tt.supported, b.IsSupportedPublishChannel(tt.channel))
				require.Equal(t, tt.supported, b.IsSupportedSubscribeChannel(tt.channel))
				if !tt.supported {
					_, err = b.Publish(context.Background(), tt.channel, []byte("{}"), centrifuge.PublishOptions{})
					require.ErrorIs(t, err, centrifuge.ErrorBadRequest)
					require.ErrorIs(t, b.Subscribe(tt.channel), centrifuge.ErrorBadRequest)
				}
			}
		})
	}
}

// A wildcard subscription which matches internal subjects gets everything but
// control messages.
func TestRawModeWildcardSkipsInternalSubjects(t *testing.T) {
	for _, wildcard := range []string{">", "*.>", "centrifugo.>"} {
		t.Run(wildcard, func(t *testing.T) {
			handler := &testEventHandler{}
			sub := &nats.Subscription{Subject: wildcard}
			b, err := New(nil, Config{
				NatsPrefixed:   configtypes.NatsPrefixed{Prefix: "centrifugo"},
				AllowWildcards: true,
				RawMode:        configtypes.RawModeConfig{Enabled: true},
			})
			require.NoError(t, err)
			b.eventHandler = handler
			b.subs[channelID(wildcard)] = subWrapper{sub: sub, origChannel: wildcard}
			require.True(t, b.IsSupportedSubscribeChannel(wildcard))

			b.handleClientMessage("centrifugo.control", []byte("control"), sub)
			b.handleClientMessage("centrifugo.node.some-id", []byte("control"), sub)
			require.Empty(t, handler.publications)

			b.handleClientMessage("centrifugo.news", []byte("{}"), sub)
			require.Len(t, handler.publications, 1)
			require.Equal(t, "centrifugo.news", handler.publications[0].Channel)
		})
	}
}
