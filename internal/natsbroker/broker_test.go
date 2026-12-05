//go:build integration

package natsbroker

import (
	"context"
	"math/rand"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

func newTestNatsBroker(tb testing.TB) *NatsBroker {
	tb.Helper()
	n, err := centrifuge.New(centrifuge.Config{})
	require.NoError(tb, err)
	b, err := New(n, Config{NatsPrefixed: configtypes.NatsPrefixed{
		Prefix: "centrifugo-test",
	}})
	require.NoError(tb, err)
	n.SetBroker(b)
	require.NoError(tb, n.Run())
	// Node.Shutdown closes the broker, and with it the NATS connection.
	tb.Cleanup(func() { _ = n.Shutdown(context.Background()) })
	return b
}

func BenchmarkNatsEnginePublish(b *testing.B) {
	broker := newTestNatsBroker(b)
	rawData := []byte(`{"bench": true}`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := broker.Publish(context.Background(), "channel", rawData, centrifuge.PublishOptions{})
		if err != nil {
			panic(err)
		}
	}
}

func BenchmarkNatsEnginePublishParallel(b *testing.B) {
	broker := newTestNatsBroker(b)
	rawData := []byte(`{"bench": true}`)
	b.SetParallelism(128)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, err := broker.Publish(context.Background(), "channel", rawData, centrifuge.PublishOptions{})
			if err != nil {
				panic(err)
			}
		}
	})
}

func BenchmarkNatsEngineSubscribe(b *testing.B) {
	broker := newTestNatsBroker(b)
	j := 0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		j++
		err := broker.Subscribe("subscribe" + strconv.Itoa(j))
		if err != nil {
			panic(err)
		}
	}
}

func BenchmarkNatsEngineSubscribeParallel(b *testing.B) {
	broker := newTestNatsBroker(b)
	i := 0
	b.SetParallelism(128)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			i++
			err := broker.Subscribe("subscribe" + strconv.Itoa(i))
			if err != nil {
				panic(err)
			}
		}
	})
}

type natsTest struct {
	Name         string
	BrokerConfig Config
	// Not all configurations support join/leave messages.
	TestJoinLeave bool
	// For WildcardChannel case we subscribe once to a wildcard channel instead of individual channels.
	WildcardChannel bool
}

var natsTests = []natsTest{
	{"default_mode", Config{}, true, false},
	{"raw_mode", Config{RawMode: configtypes.RawModeConfig{Enabled: true}}, false, false},
	{"raw_mode_wildcards", Config{AllowWildcards: true, RawMode: configtypes.RawModeConfig{Enabled: true}}, false, true},
}

var letterRunes = []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")

func randString(n int) string {
	random := rand.New(rand.NewSource(time.Now().UnixNano()))
	b := make([]rune, n)
	for i := range b {
		b[i] = letterRunes[random.Intn(len(letterRunes))]
	}
	return string(b)
}

func getUniquePrefix() string {
	return "centrifugo-test-" + randString(3) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
}

func stopNatsBroker(b *NatsBroker) {
	_ = b.Close(context.Background())
}

func TestNatsPubSubTwoNodes(t *testing.T) {
	for _, tt := range natsTests {
		t.Run(tt.Name, func(t *testing.T) {
			prefix := getUniquePrefix()
			tt.BrokerConfig.Prefix = prefix
			tt.BrokerConfig.RawMode.Prefix = prefix

			node1, err := centrifuge.New(centrifuge.Config{})
			require.NoError(t, err)
			b1, _ := New(node1, tt.BrokerConfig)
			node1.SetBroker(b1)
			defer func() { _ = node1.Shutdown(context.Background()) }()
			defer stopNatsBroker(b1)

			msgNum := 10
			var numPublications int64
			var numJoins int64
			var numLeaves int64
			pubCh := make(chan struct{})
			joinCh := make(chan struct{})
			leaveCh := make(chan struct{})
			brokerEventHandler := &testBrokerEventHandler{
				HandleControlFunc: func(bytes []byte) error {
					return nil
				},
				HandlePublicationFunc: func(ch string, pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error {
					c := atomic.AddInt64(&numPublications, 1)
					if c == int64(msgNum) {
						close(pubCh)
					}
					return nil
				},
				HandleJoinFunc: func(ch string, info *centrifuge.ClientInfo) error {
					c := atomic.AddInt64(&numJoins, 1)
					if c == int64(msgNum) {
						close(joinCh)
					}
					return nil
				},
				HandleLeaveFunc: func(ch string, info *centrifuge.ClientInfo) error {
					c := atomic.AddInt64(&numLeaves, 1)
					if c == int64(msgNum) {
						close(leaveCh)
					}
					return nil
				},
			}
			_ = b1.RegisterControlEventHandler(brokerEventHandler)
			_ = b1.RegisterEventHandler(brokerEventHandler)
			// Join/leave come through the presence manager.
			pm1, err := NewPresenceManager(node1, b1, nil)
			require.NoError(t, err)
			require.NoError(t, pm1.RegisterEventHandler(brokerEventHandler))

			if tt.WildcardChannel {
				require.NoError(t, b1.Subscribe("test.*"))
			} else {
				for i := 0; i < msgNum; i++ {
					require.NoError(t, b1.Subscribe("test."+strconv.Itoa(i)))
					require.NoError(t, pm1.Subscribe("test."+strconv.Itoa(i)))
				}
			}

			node2, _ := centrifuge.New(centrifuge.Config{})

			b2, _ := New(node2, tt.BrokerConfig)
			node2.SetBroker(b2)
			pm2, err := NewPresenceManager(node2, b2, nil)
			require.NoError(t, err)
			node2.SetPresenceManager(pm2)
			_ = node2.Run()
			defer func() { _ = node2.Shutdown(context.Background()) }()
			defer stopNatsBroker(b2)

			for i := 0; i < msgNum; i++ {
				_, err := node2.Publish("test."+strconv.Itoa(i), []byte("123"))
				require.NoError(t, err)
				if tt.TestJoinLeave {
					info := &centrifuge.ClientInfo{ClientID: "c" + strconv.Itoa(i)}
					res, err := pm2.AddPresence(context.Background(), "test."+strconv.Itoa(i), info, centrifuge.AddPresenceOptions{EmitJoin: true})
					require.NoError(t, err)
					require.True(t, res.Joined)
					// A presence update of a present client publishes nothing.
					res, err = pm2.AddPresence(context.Background(), "test."+strconv.Itoa(i), info, centrifuge.AddPresenceOptions{EmitJoin: true})
					require.NoError(t, err)
					require.False(t, res.Joined)
					rres, err := pm2.RemovePresence(context.Background(), "test."+strconv.Itoa(i), info, centrifuge.RemovePresenceOptions{EmitLeave: true})
					require.NoError(t, err)
					require.True(t, rres.Left)
				}
			}

			select {
			case <-pubCh:
			case <-time.After(time.Second):
				require.Fail(t, "timeout waiting for PUB/SUB message")
			}
			if tt.TestJoinLeave {
				select {
				case <-joinCh:
				case <-time.After(time.Second):
					require.Fail(t, "timeout waiting for PUB/SUB join message")
				}
				select {
				case <-leaveCh:
				case <-time.After(time.Second):
					require.Fail(t, "timeout waiting for PUB/SUB leave message")
				}
			}
		})
	}
}

func TestNatsPubSubTwoNodes_ChannelReplacement(t *testing.T) {
	brokerConfig := Config{RawMode: configtypes.RawModeConfig{
		Enabled: true,
	}}
	prefix := getUniquePrefix()
	brokerConfig.Prefix = prefix
	brokerConfig.RawMode.Prefix = prefix
	brokerConfig.RawMode.ChannelReplacements = map[string]string{
		":": ".",
	}
	node1, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	b1, _ := New(node1, brokerConfig)
	node1.SetBroker(b1)
	defer func() { _ = node1.Shutdown(context.Background()) }()
	defer stopNatsBroker(b1)

	msgNum := 10
	var numPublications int64
	pubCh := make(chan struct{})
	brokerEventHandler := &testBrokerEventHandler{
		HandleControlFunc: func(bytes []byte) error {
			return nil
		},
		HandlePublicationFunc: func(ch string, pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error {
			c := atomic.AddInt64(&numPublications, 1)
			if c == int64(msgNum) {
				close(pubCh)
			}
			return nil
		},
		HandleJoinFunc: func(ch string, info *centrifuge.ClientInfo) error {
			return nil
		},
		HandleLeaveFunc: func(ch string, info *centrifuge.ClientInfo) error {
			return nil
		},
	}
	_ = b1.RegisterControlEventHandler(brokerEventHandler)
	_ = b1.RegisterEventHandler(brokerEventHandler)

	for i := 0; i < msgNum; i++ {
		require.NoError(t, b1.Subscribe("test:"+strconv.Itoa(i)))
	}

	node2, _ := centrifuge.New(centrifuge.Config{})

	b2, _ := New(node2, brokerConfig)
	node2.SetBroker(b2)
	_ = node2.Run()
	defer func() { _ = node2.Shutdown(context.Background()) }()
	defer stopNatsBroker(b2)

	for i := 0; i < msgNum; i++ {
		_, err := node2.Publish("test:"+strconv.Itoa(i), []byte("123"))
		require.NoError(t, err)
	}

	select {
	case <-pubCh:
	case <-time.After(3 * time.Second):
		require.Fail(t, "timeout waiting for PUB/SUB message")
	}
}

// PublishWithStreamPosition must deliver the stream position to subscribers
// without exposing the internal epoch tag, and must leave the caller's tags
// untouched: API broadcast shares one tags map between concurrent publishes.
func TestNatsPublishWithStreamPosition(t *testing.T) {
	tests := []struct {
		name     string
		tags     map[string]string
		wantTags map[string]string
	}{
		{"with_tags", map[string]string{"k": "v"}, map[string]string{"k": "v"}},
		{"nil_tags", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node, err := centrifuge.New(centrifuge.Config{})
			require.NoError(t, err)
			b, _ := New(node, Config{NatsPrefixed: configtypes.NatsPrefixed{Prefix: getUniquePrefix()}})
			node.SetBroker(b)
			defer func() { _ = node.Shutdown(context.Background()) }()
			defer stopNatsBroker(b)

			type received struct {
				pub *centrifuge.Publication
				sp  centrifuge.StreamPosition
			}
			recvCh := make(chan received, 1)
			handler := &testBrokerEventHandler{
				HandlePublicationFunc: func(ch string, pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error {
					recvCh <- received{pub: pub, sp: sp}
					return nil
				},
			}
			_ = b.RegisterControlEventHandler(handler)
			_ = b.RegisterEventHandler(handler)
			require.NoError(t, b.Subscribe("test"))

			sp := centrifuge.StreamPosition{Offset: 5, Epoch: "epoch"}
			err = b.PublishWithStreamPosition("test", []byte("123"), centrifuge.PublishOptions{Tags: tt.tags}, sp)
			require.NoError(t, err)
			require.Equal(t, tt.wantTags, tt.tags)

			select {
			case r := <-recvCh:
				require.Equal(t, centrifuge.StreamPosition{Offset: 5, Epoch: "epoch"}, r.sp)
				require.Len(t, r.pub.Tags, len(tt.wantTags))
				for k, v := range tt.wantTags {
					require.Equal(t, v, r.pub.Tags[k])
				}
			case <-time.After(time.Second):
				require.Fail(t, "timeout waiting for publication")
			}
		})
	}
}

type testBrokerEventHandler struct {
	// Publication must register callback func to handle Publications received.
	HandlePublicationFunc func(ch string, pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error
	// Join must register callback func to handle Join messages received.
	HandleJoinFunc func(ch string, info *centrifuge.ClientInfo) error
	// Leave must register callback func to handle Leave messages received.
	HandleLeaveFunc func(ch string, info *centrifuge.ClientInfo) error
	// Control must register callback func to handle Control data received.
	HandleControlFunc func([]byte) error
}

func (b *testBrokerEventHandler) HandlePublication(ch string, pub *centrifuge.Publication, sp centrifuge.StreamPosition, delta bool, prevPub *centrifuge.Publication) error {
	if b.HandlePublicationFunc != nil {
		return b.HandlePublicationFunc(ch, pub, sp, delta, prevPub)
	}
	return nil
}

func (b *testBrokerEventHandler) HandleJoin(ch string, info *centrifuge.ClientInfo) error {
	if b.HandleJoinFunc != nil {
		return b.HandleJoinFunc(ch, info)
	}
	return nil
}

func (b *testBrokerEventHandler) HandleLeave(ch string, info *centrifuge.ClientInfo) error {
	if b.HandleLeaveFunc != nil {
		return b.HandleLeaveFunc(ch, info)
	}
	return nil
}

func (b *testBrokerEventHandler) HandleControl(data []byte) error {
	if b.HandleControlFunc != nil {
		return b.HandleControlFunc(data)
	}
	return nil
}
