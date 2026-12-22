package natsbroker

import (
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/stretchr/testify/require"
)

func TestConnectErrorHidesPassword(t *testing.T) {
	for _, url := range []string{"nats://u:s3cret@127.0.0.1:1", "u:s3cret@127.0.0.1:1", "nats://s3cret@127.0.0.1:1", "nats://u:s3cret%zz@127.0.0.1:1", "nats://u:s3cret@127.0.0.1:1,nats://u:s3cret@127.0.0.1:2"} {
		b, err := New(nil, Config{NatsPrefixed: configtypes.NatsPrefixed{URL: url, DialTimeout: configtypes.Duration(time.Second)}})
		require.NoError(t, err)
		err = b.initConnection()
		require.Error(t, err)
		require.NotContains(t, err.Error(), "s3cret")
	}
}
