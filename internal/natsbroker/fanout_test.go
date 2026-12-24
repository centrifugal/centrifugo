package natsbroker

import (
	"testing"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/protocol"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

type fanoutHandler struct {
	centrifuge.BrokerEventHandler
	handle func(pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication)
}

func (h fanoutHandler) HandlePublication(_ string, pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error {
	h.handle(pub, sp, delta, prevPub)
	return nil
}

// What a PostgreSQL broker publishes to its fan-out broker reaches the node whole.
func TestFanoutPublication(t *testing.T) {
	for _, opts := range []centrifuge.PublishOptions{
		{Key: "k", Offset: 5, Epoch: "e", Tags: map[string]string{"a": "2"}, PrevTags: map[string]string{"a": "1"}, UseDelta: true, PrevData: []byte("prev")},
		{Key: "k", Offset: 6, Epoch: "e", Removed: true},
		{Key: "k", Offset: 7, Epoch: "e", Tags: map[string]string{"a": "2"}, PrevTags: map[string]string{}},
		{},
	} {
		data, err := publicationPush("ch", []byte("data"), opts).MarshalCF()
		require.NoError(t, err)
		calls := 0
		b := &NatsBroker{eventHandler: fanoutHandler{handle: func(pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) {
			calls++
			require.Equal(t, centrifuge.StreamPosition{Offset: opts.Offset, Epoch: opts.Epoch}, sp)
			require.Equal(t, opts.Key, pub.Key)
			require.Equal(t, opts.Offset, pub.Offset)
			require.Equal(t, opts.Removed, pub.Removed)
			require.Equal(t, opts.Tags, pub.Tags)
			require.Equal(t, opts.PrevTags, pub.PrevTags)
			require.Equal(t, "data", string(pub.Data))
			require.Equal(t, opts.UseDelta, delta)
			if opts.PrevData == nil {
				require.Nil(t, prevPub)
			} else {
				require.Equal(t, opts.PrevData, prevPub.Data)
			}
		}}}
		b.handleClientMessage("ch", data, &nats.Subscription{Subject: "ch"})
		require.Equal(t, 1, calls)
	}
}

// Nodes of versions up to v6.10.6 take the epoch from a tag: without it a
// subscriber with positioning gets an insufficient state.
func TestFanoutPublicationEpochForOlderNodes(t *testing.T) {
	tags := map[string]string{"a": "1"}
	for _, opts := range []centrifuge.PublishOptions{{Offset: 5, Epoch: "e"}, {Offset: 5, Epoch: "e", Tags: tags}} {
		require.Equal(t, "e", publicationPush("ch", []byte("data"), opts).Pub.Tags[epochTagsKey])
	}
	require.Equal(t, map[string]string{"a": "1"}, tags, "belongs to the caller")
	require.Nil(t, publicationPush("ch", []byte("data"), centrifuge.PublishOptions{}).Pub.Tags)
}

// The previous data only saves traffic: it must not make a publication too large
// for NATS.
func TestFanoutPublicationMaxPayload(t *testing.T) {
	opts := centrifuge.PublishOptions{Key: "k", Offset: 5, Epoch: "e", UseDelta: true, PrevData: make([]byte, 600)}
	for limit, withPrev := range map[int64]bool{1000: false, 2000: true, 0: true} {
		msg, err := encodePublication("ch", make([]byte, 600), opts, limit)
		require.NoError(t, err)
		var push protocol.Push
		require.NoError(t, push.UnmarshalCF(msg))
		require.Len(t, push.Pub.Data, 600)
		require.Equal(t, withPrev, len(push.Pub.PrevData) > 0)
	}
}
