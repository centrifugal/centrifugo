//go:build integration

package consuming

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/api"

	iggyclient "github.com/apache/iggy/foreign/go/client"
	iggcon "github.com/apache/iggy/foreign/go/contracts"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

const testIggyConnectionString = "iggy://iggy:iggy@localhost:8090"

type iggyTestEnv struct {
	client iggcon.Client
	stream string
	topic  string
}

func newIggyTestEnv(t *testing.T, partitions uint32) *iggyTestEnv {
	t.Helper()
	options, err := iggyclient.ParseConnectionString(testIggyConnectionString)
	require.NoError(t, err)
	client, err := iggyclient.NewIggyClient(iggyclient.WithTcp(options...))
	require.NoError(t, err)
	require.NoError(t, client.Connect(t.Context()))
	e := &iggyTestEnv{client: client, stream: "test-" + uuid.NewString(), topic: "topic"}
	_, err = client.CreateStream(t.Context(), e.stream, nil)
	require.NoError(t, err)
	e.createTopic(t, partitions)
	t.Cleanup(func() {
		_ = client.DeleteStream(context.Background(), e.ident(e.stream))
		_ = client.Close()
	})
	return e
}

func (e *iggyTestEnv) ident(name string) iggcon.Identifier {
	id, err := iggcon.NewIdentifier(name)
	if err != nil {
		panic(err)
	}
	return id
}

func (e *iggyTestEnv) createTopic(t *testing.T, partitions uint32) {
	t.Helper()
	_, err := e.client.CreateTopic(t.Context(), e.ident(e.stream), e.topic,
		&iggcon.TopicOptions{PartitionsCount: &partitions})
	require.NoError(t, err)
}

func (e *iggyTestEnv) send(t *testing.T, partition uint32, payload string, headers map[string]iggcon.HeaderValue) {
	t.Helper()
	var entries []iggcon.HeaderEntry
	for name, value := range headers {
		key, err := iggcon.NewHeaderKeyString(name)
		require.NoError(t, err)
		entries = append(entries, iggcon.HeaderEntry{Key: key, Value: value})
	}
	var opts []iggcon.IggyMessageOpt
	if len(entries) > 0 {
		opts = append(opts, iggcon.WithUserHeaders(entries))
	}
	msg, err := iggcon.NewIggyMessage([]byte(payload), opts...)
	require.NoError(t, err)
	_, err = e.client.SendMessages(t.Context(), e.ident(e.stream), e.ident(e.topic),
		iggcon.PartitionId(partition), []iggcon.IggyMessage{msg})
	require.NoError(t, err)
}

func (e *iggyTestEnv) config() IggyConsumerConfig {
	return IggyConsumerConfig{
		ConnectionString: testIggyConnectionString,
		Stream:           e.stream,
		Topics:           []string{e.topic},
		ConsumerGroup:    "centrifugo",
		MethodHeader:     "centrifugo-method",
	}
}

// startIggyConsumer runs a consumer and returns a function that stops it.
func startIggyConsumer(t *testing.T, cfg IggyConsumerConfig, dispatcher Dispatcher) func() {
	t.Helper()
	consumer, err := NewIggyConsumer(cfg, dispatcher, testCommon(prometheus.NewRegistry()))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumer.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()
		require.NoError(t, consumer.Close(closeCtx))
		require.ErrorIs(t, <-done, context.Canceled)
	})
	t.Cleanup(stop)
	return stop
}

type iggyRecorder struct {
	mu       sync.Mutex
	payloads []string
}

func (r *iggyRecorder) dispatcher() *MockDispatcher {
	return &MockDispatcher{onDispatchCommand: func(_ context.Context, _ string, data []byte) error {
		r.add(string(data))
		return nil
	}}
}

func (r *iggyRecorder) add(payload string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.payloads = append(r.payloads, payload)
}

func (r *iggyRecorder) get() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.payloads)
}

func (r *iggyRecorder) wait(t *testing.T, want ...string) {
	t.Helper()
	require.Eventually(t, func() bool { return len(r.get()) >= len(want) }, 20*time.Second, 20*time.Millisecond,
		"want %v", want)
	require.ElementsMatch(t, want, r.get())
}

func iggyString(value string) iggcon.HeaderValue {
	return iggcon.HeaderValue{Kind: iggcon.String, Value: []byte(value)}
}

func TestIggyConsumer_CommandMode(t *testing.T) {
	t.Parallel()
	e := newIggyTestEnv(t, 1)
	type command struct{ method, data string }
	commands := make(chan command, 1)
	startIggyConsumer(t, e.config(), &MockDispatcher{
		onDispatchCommand: func(_ context.Context, method string, data []byte) error {
			commands <- command{method, string(data)}
			return nil
		},
	})
	e.send(t, 0, `{"channel":"test"}`, map[string]iggcon.HeaderValue{"centrifugo-method": iggyString("publish")})
	select {
	case got := <-commands:
		require.Equal(t, command{"publish", `{"channel":"test"}`}, got)
	case <-time.After(20 * time.Second):
		t.Fatal("timeout waiting for message")
	}
}

func TestIggyConsumer_PublicationDataMode(t *testing.T) {
	t.Parallel()
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("typed_headers_%v", typed), func(t *testing.T) {
			t.Parallel()
			e := newIggyTestEnv(t, 1)
			cfg := e.config()
			cfg.PublicationDataMode.Enabled = true
			cfg.PublicationDataMode.ChannelsHeader = "channels"
			cfg.PublicationDataMode.IdempotencyKeyHeader = "key"
			cfg.PublicationDataMode.DeltaHeader = "delta"
			cfg.PublicationDataMode.VersionHeader = "version"
			cfg.PublicationDataMode.VersionEpochHeader = "epoch"
			cfg.PublicationDataMode.TagsHeaderPrefix = "tag-"

			type publication struct {
				channels []string
				pub      api.ConsumedPublication
			}
			publications := make(chan publication, 10)
			startIggyConsumer(t, cfg, &MockDispatcher{
				onDispatchPublication: func(_ context.Context, channels []string, pub api.ConsumedPublication) error {
					publications <- publication{channels, pub}
					return nil
				},
			})
			delta, version := iggyString("true"), iggyString("42")
			if typed {
				delta = iggcon.HeaderValue{Kind: iggcon.Bool, Value: []byte{1}}
				version = iggcon.HeaderValue{Kind: iggcon.Uint64, Value: binary.LittleEndian.AppendUint64(nil, 42)}
			}
			// Messages which can't be published are skipped.
			e.send(t, 0, "no channels", nil)
			e.send(t, 0, "bad version", map[string]iggcon.HeaderValue{
				"channels": iggyString("a"), "version": iggyString("x"),
			})
			e.send(t, 0, `{"a":1}`, map[string]iggcon.HeaderValue{
				"channels": iggyString("a,b"), "key": iggyString("k1"), "delta": delta,
				"version": version, "epoch": iggyString("e1"), "tag-x": iggyString("y"),
			})
			select {
			case got := <-publications:
				require.Equal(t, []string{"a", "b"}, got.channels)
				require.Equal(t, api.ConsumedPublication{
					Data: []byte(`{"a":1}`), IdempotencyKey: "k1", Delta: true,
					Version: 42, VersionEpoch: "e1", Tags: map[string]string{"x": "y"},
				}, got.pub)
			case <-time.After(20 * time.Second):
				t.Fatal("timeout waiting for publication")
			}
		})
	}
}

// Two nodes share the partitions: each message is handled by one of them.
func TestIggyConsumer_GroupSharesPartitions(t *testing.T) {
	t.Parallel()
	e := newIggyTestEnv(t, 4)
	var first, second iggyRecorder
	startIggyConsumer(t, e.config(), first.dispatcher())
	startIggyConsumer(t, e.config(), second.dispatcher())
	time.Sleep(3 * time.Second) // Let the group rebalance.
	var want []string
	for i := range 40 {
		payload := fmt.Sprintf("m%d", i)
		want = append(want, payload)
		e.send(t, uint32(i%4), payload, nil)
	}
	require.Eventually(t, func() bool { return len(first.get())+len(second.get()) >= 40 }, 20*time.Second, 20*time.Millisecond)
	time.Sleep(500 * time.Millisecond)
	require.ElementsMatch(t, want, append(first.get(), second.get()...))
	require.NotEmpty(t, first.get())
	require.NotEmpty(t, second.get())
}

func TestIggyConsumer_RetriesInOrder(t *testing.T) {
	t.Parallel()
	e := newIggyTestEnv(t, 1)
	var recorder iggyRecorder
	failures := 0
	startIggyConsumer(t, e.config(), &MockDispatcher{
		onDispatchCommand: func(_ context.Context, _ string, data []byte) error {
			if string(data) == "m1" && failures < 3 {
				failures++
				return errors.New("boom")
			}
			recorder.add(string(data))
			return nil
		},
	})
	for _, payload := range []string{"m0", "m1", "m2"} {
		e.send(t, 0, payload, nil)
	}
	recorder.wait(t, "m0", "m1", "m2")
	require.Equal(t, []string{"m0", "m1", "m2"}, recorder.get())
}

// Handled messages are not delivered again, and a message which was not
// handled before shutdown is.
func TestIggyConsumer_ResumesFromStoredOffset(t *testing.T) {
	t.Parallel()
	e := newIggyTestEnv(t, 1)
	var first, second iggyRecorder
	failed := make(chan struct{}, 100)
	stop := startIggyConsumer(t, e.config(), &MockDispatcher{
		onDispatchCommand: func(_ context.Context, _ string, data []byte) error {
			if string(data) == "m1" {
				failed <- struct{}{}
				return errors.New("boom")
			}
			first.add(string(data))
			return nil
		},
	})
	e.send(t, 0, "m0", nil)
	e.send(t, 0, "m1", nil)
	<-failed
	stop()
	require.Equal(t, []string{"m0"}, first.get())
	e.send(t, 0, "m2", nil)
	startIggyConsumer(t, e.config(), second.dispatcher())
	second.wait(t, "m1", "m2")
}

// Close waits for the message in flight and stores its offset.
func TestIggyConsumer_DrainsOnClose(t *testing.T) {
	t.Parallel()
	e := newIggyTestEnv(t, 1)
	started := make(chan struct{})
	consumer, err := NewIggyConsumer(e.config(), &MockDispatcher{
		onDispatchCommand: func(ctx context.Context, _ string, _ []byte) error {
			close(started)
			time.Sleep(time.Second)
			return ctx.Err()
		},
	}, testCommon(prometheus.NewRegistry()))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = consumer.Run(ctx) }()
	e.send(t, 0, "m0", nil)
	<-started
	cancel()
	require.NoError(t, consumer.Close(context.Background()))
	require.NoError(t, consumer.Close(context.Background()))

	var recorder iggyRecorder
	startIggyConsumer(t, e.config(), recorder.dispatcher())
	e.send(t, 0, "m1", nil)
	recorder.wait(t, "m1")
}

// A new group starts from messages sent before it existed.
func TestIggyConsumer_NewGroupReadsFromStart(t *testing.T) {
	t.Parallel()
	e := newIggyTestEnv(t, 1)
	e.send(t, 0, "old", nil)
	var recorder iggyRecorder
	startIggyConsumer(t, e.config(), recorder.dispatcher())
	e.send(t, 0, "new", nil)
	recorder.wait(t, "old", "new")
}

func TestIggyConsumer_TopicRecreated(t *testing.T) {
	t.Parallel()
	e := newIggyTestEnv(t, 1)
	var recorder iggyRecorder
	startIggyConsumer(t, e.config(), recorder.dispatcher())
	e.send(t, 0, "m0", nil)
	recorder.wait(t, "m0")
	require.NoError(t, e.client.DeleteTopic(t.Context(), e.ident(e.stream), e.ident(e.topic)))
	time.Sleep(2 * time.Second)
	e.createTopic(t, 1)
	e.send(t, 0, "m1", nil)
	recorder.wait(t, "m0", "m1")
}

func TestIggyConsumer_SetupErrors(t *testing.T) {
	t.Parallel()
	e := newIggyTestEnv(t, 1)
	cfg := e.config()
	cfg.Topics = []string{e.topic, "missing"}
	_, err := NewIggyConsumer(cfg, &MockDispatcher{}, testCommon(prometheus.NewRegistry()))
	require.ErrorContains(t, err, `failed to get topic "missing"`)

	cfg = e.config()
	cfg.ConnectionString = "iggy://iggy:wrong@localhost:8090"
	_, err = NewIggyConsumer(cfg, &MockDispatcher{}, testCommon(prometheus.NewRegistry()))
	require.ErrorContains(t, err, "failed to connect to Iggy")
}
