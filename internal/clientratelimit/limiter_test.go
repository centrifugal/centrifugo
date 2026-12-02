package clientratelimit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/centrifugal/centrifugo/v6/internal/tools"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/protocol"
	"github.com/stretchr/testify/require"
)

func rateLimit(action string, buckets ...configtypes.Bucket) configtypes.RateLimit {
	return configtypes.RateLimit{
		Action: action,
		ClientCommand: configtypes.ClientCommandRateLimit{
			Enabled: true,
			Total:   configtypes.BucketContainer{Enabled: true, Buckets: buckets},
		},
	}
}

func perInterval(rate int64, interval time.Duration) configtypes.Bucket {
	return configtypes.Bucket{Interval: configtypes.Duration(interval), Rate: rate}
}

func TestNew(t *testing.T) {
	require.Nil(t, New(configtypes.RateLimit{}), "nothing configured")

	cfg := rateLimit("", perInterval(10, time.Second))
	cfg.ClientCommand.Enabled = false
	require.Nil(t, New(cfg), "client_command disabled")

	cfg = rateLimit("", perInterval(10, time.Second))
	cfg.ClientCommand.Total.Enabled = false
	require.Nil(t, New(cfg), "total disabled")

	require.Nil(t, New(rateLimit("")), "no buckets")

	require.False(t, New(rateLimit("", perInterval(10, time.Second))).disconnect, "rejects by default")
	require.True(t, New(rateLimit(configtypes.RateLimitActionDisconnect, perInterval(10, time.Second))).disconnect)

	cfg = rateLimit(configtypes.RateLimitActionDisconnect, perInterval(10, time.Second))
	cfg.ClientCommand.Total.Action = configtypes.RateLimitActionReject
	require.False(t, New(cfg).disconnect, "the limit's own action wins")
}

// The buckets decide like token buckets which start full: each holds rate
// tokens and refills at rate per interval, and the smallest one is the burst.
func TestTakeBurstAndRefill(t *testing.T) {
	l := New(rateLimit("", perInterval(3, time.Second), perInterval(5, time.Minute)))
	s := &state{tats: make([]int64, len(l.buckets))}
	now := int64(time.Hour)

	for i := 0; i < 3; i++ {
		require.True(t, s.take(l.buckets, now), "within the burst: %d", i)
	}
	require.False(t, s.take(l.buckets, now), "the per-second bucket is empty")

	now += int64(time.Second / 3)
	require.True(t, s.take(l.buckets, now), "one token refilled")
	require.False(t, s.take(l.buckets, now))

	now += int64(time.Second)
	require.True(t, s.take(l.buckets, now), "the fifth token of the minute")
	require.False(t, s.take(l.buckets, now), "the per-minute bucket is empty, the per-second one is not")

	now += int64(time.Minute)
	require.True(t, s.take(l.buckets, now), "refilled")
}

// A refusal by one bucket takes from none: a command which is not allowed does
// not use up the limit.
func TestTakeAllOrNothing(t *testing.T) {
	l := New(rateLimit("", perInterval(100, time.Second), perInterval(1, time.Minute)))
	s := &state{tats: make([]int64, len(l.buckets))}
	now := int64(time.Hour)
	require.True(t, s.take(l.buckets, now))
	before := append([]int64(nil), s.tats...)
	require.False(t, s.take(l.buckets, now))
	require.Equal(t, before, s.tats)
}

func newClient(t *testing.T, node *centrifuge.Node) *centrifuge.Client {
	t.Helper()
	c, closeFn, err := centrifuge.NewClient(context.Background(), node, tools.NewTestTransport())
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	return c
}

func read(cmd *protocol.Command) centrifuge.CommandReadEvent {
	return centrifuge.CommandReadEvent{Command: cmd}
}

var (
	publish     = &protocol.Command{Id: 1, Publish: &protocol.PublishRequest{Channel: "x"}}
	connect     = &protocol.Command{Id: 1, Connect: &protocol.ConnectRequest{}}
	unsubscribe = &protocol.Command{Id: 1, Unsubscribe: &protocol.UnsubscribeRequest{Channel: "x"}}
	untrack     = &protocol.Command{Id: 1, SubRefresh: &protocol.SubRefreshRequest{Channel: "x", Type: subRefreshTypeUntrack}}
)

func TestOnCommandReadReject(t *testing.T) {
	node := tools.NodeWithMemoryEngine()
	t.Cleanup(func() { _ = node.Shutdown(context.Background()) })
	l := New(rateLimit("", perInterval(2, time.Minute)))
	c := newClient(t, node)

	for i := 0; i < 5; i++ {
		require.NoError(t, l.OnCommandRead(c, read(connect)), "connect is not counted")
	}
	require.NoError(t, l.OnCommandRead(c, read(publish)))
	require.NoError(t, l.OnCommandRead(c, read(publish)))
	require.Equal(t, centrifuge.ErrorTooManyRequests, l.OnCommandRead(c, read(publish)))

	require.NoError(t, l.OnCommandRead(c, read(unsubscribe)), "unsubscribe is never rejected")
	require.NoError(t, l.OnCommandRead(c, read(untrack)), "untrack is never rejected")

	other := newClient(t, node)
	require.NoError(t, l.OnCommandRead(other, read(publish)), "every connection has its own limit")

	// Send is not counted: Centrifugo does not support it, and centrifuge
	// disconnects a client sending it whatever the limit says. Answered with an
	// error, it would get a reply without an ID, which SDKs read as a ping.
	send := &protocol.Command{Send: &protocol.SendRequest{Data: []byte(`{}`)}}
	require.NoError(t, l.OnCommandRead(c, read(send)))
}

func TestOnCommandReadDisconnect(t *testing.T) {
	node := tools.NodeWithMemoryEngine()
	t.Cleanup(func() { _ = node.Shutdown(context.Background()) })
	l := New(rateLimit(configtypes.RateLimitActionDisconnect, perInterval(1, time.Minute)))

	c := newClient(t, node)
	require.NoError(t, l.OnCommandRead(c, read(publish)))
	require.Equal(t, centrifuge.DisconnectTooManyRequests, l.OnCommandRead(c, read(publish)))

	// Unsubscribe and untrack, never rejected, disconnect past a limit which
	// disconnects: otherwise a client could flood them past it.
	c = newClient(t, node)
	require.NoError(t, l.OnCommandRead(c, read(unsubscribe)))
	require.Equal(t, centrifuge.DisconnectTooManyRequests, l.OnCommandRead(c, read(unsubscribe)))
	c = newClient(t, node)
	require.NoError(t, l.OnCommandRead(c, read(publish)))
	require.Equal(t, centrifuge.DisconnectTooManyRequests, l.OnCommandRead(c, read(untrack)))
}

// recordingTransport keeps what the server writes and how it closes.
type recordingTransport struct {
	*tools.TestTransport
	mu         sync.Mutex
	written    [][]byte
	disconnect *centrifuge.Disconnect
}

func (r *recordingTransport) Write(message []byte) error { return r.WriteMany(message) }

func (r *recordingTransport) WriteMany(messages ...[]byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range messages {
		r.written = append(r.written, append([]byte(nil), m...))
	}
	return nil
}

func (r *recordingTransport) Close(d centrifuge.Disconnect) error {
	r.mu.Lock()
	r.disconnect = &d
	r.mu.Unlock()
	return r.TestTransport.Close(d)
}

func (r *recordingTransport) errorCodes(t *testing.T) []uint32 {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var codes []uint32
	for _, m := range r.written {
		scanner := bufio.NewScanner(bytes.NewReader(m))
		for scanner.Scan() {
			var reply protocol.Reply
			require.NoError(t, json.Unmarshal(scanner.Bytes(), &reply))
			if reply.Error != nil {
				codes = append(codes, reply.Error.Code)
			}
		}
	}
	return codes
}

func (r *recordingTransport) publishReplies(t *testing.T) int {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, m := range r.written {
		scanner := bufio.NewScanner(bytes.NewReader(m))
		for scanner.Scan() {
			var reply protocol.Reply
			require.NoError(t, json.Unmarshal(scanner.Bytes(), &reply))
			if reply.Publish != nil {
				n++
			}
		}
	}
	return n
}

func (r *recordingTransport) closedWith() *centrifuge.Disconnect {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.disconnect
}

// Through command dispatch: a rejected command gets error 111 and the
// connection stays, a limit which disconnects closes it with 3013.
func TestThroughDispatch(t *testing.T) {
	for _, tt := range []struct {
		action     string
		wantCodes  []uint32
		disconnect bool
	}{
		{configtypes.RateLimitActionReject, []uint32{centrifuge.ErrorTooManyRequests.Code}, false},
		{configtypes.RateLimitActionDisconnect, nil, true},
	} {
		t.Run(tt.action, func(t *testing.T) {
			node := tools.NodeWithMemoryEngineNoHandlers()
			t.Cleanup(func() { _ = node.Shutdown(context.Background()) })
			node.OnConnecting(func(context.Context, centrifuge.ConnectEvent) (centrifuge.ConnectReply, error) {
				return centrifuge.ConnectReply{Credentials: &centrifuge.Credentials{UserID: "u"}}, nil
			})
			node.OnConnect(func(c *centrifuge.Client) {
				c.OnPublish(func(_ centrifuge.PublishEvent, cb centrifuge.PublishCallback) {
					cb(centrifuge.PublishReply{}, nil)
				})
			})
			node.OnCommandRead(New(rateLimit(tt.action, perInterval(2, time.Minute))).OnCommandRead)

			transport := &recordingTransport{TestTransport: tools.NewTestTransport()}
			c, closeFn, err := centrifuge.NewClient(context.Background(), node, transport)
			require.NoError(t, err)
			t.Cleanup(func() { _ = closeFn() })

			frame := func(cmd *protocol.Command) {
				data, err := protocol.NewJSONCommandEncoder().Encode(cmd)
				require.NoError(t, err)
				centrifuge.HandleReadFrame(c, bytes.NewReader(data), 1<<20)
			}
			frame(&protocol.Command{Id: 1, Connect: &protocol.ConnectRequest{}})
			for id := uint32(2); id <= 4; id++ {
				frame(&protocol.Command{Id: id, Publish: &protocol.PublishRequest{Channel: "x", Data: []byte(`{}`)}})
			}

			if tt.wantCodes != nil {
				// Replies go out through the client's writer, not inline.
				require.Eventually(t, func() bool { return len(transport.errorCodes(t)) == len(tt.wantCodes) }, time.Second, 10*time.Millisecond)
			}
			require.Equal(t, tt.wantCodes, transport.errorCodes(t), "two publishes within the limit, the third over it")
			require.Eventually(t, func() bool { return transport.publishReplies(t) == 2 }, time.Second, 10*time.Millisecond,
				"the two publishes within the limit are answered")
			if tt.disconnect {
				require.Eventually(t, func() bool { return transport.closedWith() != nil }, time.Second, 10*time.Millisecond)
				require.Equal(t, centrifuge.DisconnectTooManyRequests.Code, transport.closedWith().Code)
			} else {
				require.Nil(t, transport.closedWith(), "a rejection keeps the connection")
			}
		})
	}
}

// Send over a limit which rejects gets no error reply: centrifuge disconnects
// the client as Centrifugo does not support send.
func TestSendThroughDispatch(t *testing.T) {
	node := tools.NodeWithMemoryEngineNoHandlers()
	t.Cleanup(func() { _ = node.Shutdown(context.Background()) })
	node.OnConnecting(func(context.Context, centrifuge.ConnectEvent) (centrifuge.ConnectReply, error) {
		return centrifuge.ConnectReply{Credentials: &centrifuge.Credentials{UserID: "u"}}, nil
	})
	node.OnConnect(func(c *centrifuge.Client) {
		c.OnPublish(func(_ centrifuge.PublishEvent, cb centrifuge.PublishCallback) {
			cb(centrifuge.PublishReply{}, nil)
		})
	})
	node.OnCommandRead(New(rateLimit(configtypes.RateLimitActionReject, perInterval(1, time.Minute))).OnCommandRead)

	transport := &recordingTransport{TestTransport: tools.NewTestTransport()}
	c, closeFn, err := centrifuge.NewClient(context.Background(), node, transport)
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	frame := func(cmd *protocol.Command) {
		data, err := protocol.NewJSONCommandEncoder().Encode(cmd)
		require.NoError(t, err)
		centrifuge.HandleReadFrame(c, bytes.NewReader(data), 1<<20)
	}
	frame(&protocol.Command{Id: 1, Connect: &protocol.ConnectRequest{}})
	frame(&protocol.Command{Id: 2, Publish: &protocol.PublishRequest{Channel: "x", Data: []byte(`{}`)}})
	frame(&protocol.Command{Send: &protocol.SendRequest{Data: []byte(`{}`)}})

	require.Eventually(t, func() bool { return transport.closedWith() != nil }, time.Second, 10*time.Millisecond)
	require.Equal(t, centrifuge.DisconnectNotAvailable.Code, transport.closedWith().Code)
	require.Empty(t, transport.errorCodes(t))
}

// refBucket is a token bucket counting its level in nanoseconds of refill:
// capacity tokens of emission each, starting full.
type refBucket struct {
	emission, capacity, level, last int64
}

func (b *refBucket) refill(now int64) {
	b.level = min(b.capacity, b.level+(now-b.last))
	b.last = now
}

// The timestamps make exactly the decisions of token buckets which start full,
// taking from all of them or from none, over random rates and arrival times.
func TestTakeMatchesTokenBuckets(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	for round := 0; round < 200; round++ {
		var cfgBuckets []configtypes.Bucket
		for n := 1 + rnd.IntN(3); n > 0; n-- {
			interval := time.Duration(1+rnd.IntN(3600)) * time.Second
			cfgBuckets = append(cfgBuckets, perInterval(1+rnd.Int64N(1000), interval))
		}
		l := New(rateLimit("", cfgBuckets...))
		s := &state{tats: make([]int64, len(l.buckets))}
		now := int64(time.Hour)
		ref := make([]refBucket, len(l.buckets))
		for i, b := range l.buckets {
			ref[i] = refBucket{emission: b.emission, capacity: b.tolerance, level: b.tolerance, last: now}
		}
		for step := 0; step < 2000; step++ {
			now += rnd.Int64N(int64(2 * time.Second))
			allowed := true
			for i := range ref {
				ref[i].refill(now)
				if ref[i].level < ref[i].emission {
					allowed = false
				}
			}
			if allowed {
				for i := range ref {
					ref[i].level -= ref[i].emission
				}
			}
			require.Equal(t, allowed, s.take(l.buckets, now), "round %d step %d", round, step)
		}
	}
}
