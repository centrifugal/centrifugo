package natsbroker

import (
	"testing"

	"github.com/centrifugal/centrifuge"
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
