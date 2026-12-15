package pgstreambroker

import (
	"context"
	"testing"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

// The presence manager keeps the join times of channels with ordered presence.
func TestPresenceManagerOrdered(t *testing.T) {
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	pm, err := NewPresenceManager(node, &PostgresStreamBroker{}, func(ch string) bool { return ch == "ordered" })
	require.NoError(t, err)
	for _, ch := range []string{"ordered", "plain"} {
		res, err := pm.AddPresence(context.Background(), ch, &centrifuge.ClientInfo{ClientID: "c1", UserID: "u1"}, centrifuge.AddPresenceOptions{})
		require.NoError(t, err)
		require.Equal(t, ch == "ordered", res.JoinedAt > 0)
	}
	res, err := pm.Presence(context.Background(), "ordered", centrifuge.PresenceOptions{Ordered: true})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	require.Equal(t, "c1", res.Items[0].Info.ClientID)
	_, err = pm.Presence(context.Background(), "plain", centrifuge.PresenceOptions{Ordered: true})
	require.ErrorIs(t, err, centrifuge.ErrorBadRequest)
}
