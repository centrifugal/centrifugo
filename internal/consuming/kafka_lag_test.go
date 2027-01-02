package consuming

import (
	"context"
	"strconv"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/api"
	"github.com/centrifugal/centrifugo/v6/internal/metrics"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

const kafkaPartitionLagMetricName = "centrifugo_consumers_kafka_partition_lag"

// lagTestDispatcher counts dispatched records; it never fails unless err is set.
type lagTestDispatcher struct {
	dispatched int
	err        error
}

func (d *lagTestDispatcher) DispatchCommand(_ context.Context, _ string, _ []byte) error {
	d.dispatched++
	return d.err
}

func (d *lagTestDispatcher) DispatchPublication(_ context.Context, _ []string, _ api.ConsumedPublication) error {
	d.dispatched++
	return d.err
}

func newLagTestRegistry(t *testing.T) *prometheus.Registry {
	t.Helper()
	registry := prometheus.NewRegistry()
	require.NoError(t, metrics.Init(metrics.Config{Registerer: registry}))
	return registry
}

func newLagTestClient(t *testing.T) *kgo.Client {
	t.Helper()
	// No broker is contacted: this test only marks records and resumes fetches.
	cl, err := kgo.NewClient(kgo.SeedBrokers("127.0.0.1:9092"))
	require.NoError(t, err)
	t.Cleanup(cl.Close)
	return cl
}

func newLagTestConsumer(t *testing.T, cl *kgo.Client, dispatcher Dispatcher) (*KafkaConsumer, *partitionConsumer) {
	t.Helper()
	common := &consumerCommon{name: "test", log: zerolog.Nop()}
	consumer := &KafkaConsumer{
		name:       "test",
		dispatcher: dispatcher,
		common:     common,
		consumers:  make(map[topicPartition]*partitionConsumer),
		doneCh:     make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return consumer, newPartitionConsumer(ctx, cancel, consumer, cl, "test-topic", 3)
}

func kafkaFetch(topic string, partition int32, highWatermark int64, offsets ...int64) kgo.FetchTopicPartition {
	fetch := kgo.FetchTopicPartition{
		Topic: topic,
		FetchPartition: kgo.FetchPartition{
			Partition:     partition,
			HighWatermark: highWatermark,
		},
	}
	for _, offset := range offsets {
		fetch.Records = append(fetch.Records, &kgo.Record{Topic: topic, Partition: partition, Offset: offset})
	}
	return fetch
}

// kafkaLagValue returns the lag published for the given series, and whether the
// series exists at all.
func kafkaLagValue(t *testing.T, registry *prometheus.Registry, consumerName, topic string, partition int32) (float64, bool) {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	wantPartition := strconv.FormatInt(int64(partition), 10)
	for _, family := range families {
		if family.GetName() != kafkaPartitionLagMetricName {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := make(map[string]string, len(metric.GetLabel()))
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["consumer_name"] == consumerName && labels["topic"] == topic && labels["partition"] == wantPartition {
				return metric.GetGauge().GetValue(), true
			}
		}
	}
	return 0, false
}

func requireKafkaLag(t *testing.T, registry *prometheus.Registry, expected float64) {
	t.Helper()
	lag, ok := kafkaLagValue(t, registry, "test", "test-topic", 3)
	require.True(t, ok, "lag series must exist")
	require.Equal(t, expected, lag)
}

func TestKafkaPartitionLagCalculation(t *testing.T) {
	registry := newLagTestRegistry(t)
	cl := newLagTestClient(t)
	dispatcher := &lagTestDispatcher{}
	_, pc := newLagTestConsumer(t, cl, dispatcher)

	// Before the first fetch the partition position is unknown, so no series.
	_, ok := kafkaLagValue(t, registry, "test", "test-topic", 3)
	require.False(t, ok)
	pc.publishLag()
	_, ok = kafkaLagValue(t, registry, "test", "test-topic", 3)
	require.False(t, ok, "no lag can be reported without a fetch")

	// First fetch: the position is seeded from the first fetched record.
	pc.observeFetch(kafkaFetch("test-topic", 3, 100, 90, 91))
	requireKafkaLag(t, registry, 10)

	// Processing the batch moves the next offset to process.
	pc.processRecords([]*kgo.Record{
		{Topic: "test-topic", Partition: 3, Offset: 90},
		{Topic: "test-topic", Partition: 3, Offset: 91},
	})
	require.Equal(t, 2, dispatcher.dispatched)
	requireKafkaLag(t, registry, 8)

	// A partition error carries no usable high watermark and changes nothing.
	pc.observeFetch(kgo.FetchTopicPartition{
		Topic:          "test-topic",
		FetchPartition: kgo.FetchPartition{Partition: 3, HighWatermark: -1},
	})
	requireKafkaLag(t, registry, 8)

	// An empty fetch means the partition is at the high watermark of that fetch.
	pc.observeFetch(kafkaFetch("test-topic", 3, 105))
	requireKafkaLag(t, registry, 13)

	// The high watermark may move back on a recreated partition; lag clamps to 0.
	pc.observeFetch(kafkaFetch("test-topic", 3, 92))
	requireKafkaLag(t, registry, 0)

	// Draining the partition reports no lag.
	pc.nextOffset.Store(105)
	pc.publishLag()
	requireKafkaLag(t, registry, 0)
}

func TestKafkaPartitionLagSeedsFromEmptyFirstFetch(t *testing.T) {
	registry := newLagTestRegistry(t)
	cl := newLagTestClient(t)
	_, pc := newLagTestConsumer(t, cl, &lagTestDispatcher{})

	// A consumer assigned to a partition at its end still reports lag 0 instead
	// of reporting nothing.
	pc.observeFetch(kafkaFetch("test-topic", 3, 50))
	requireKafkaLag(t, registry, 0)

	// Records produced afterwards are lag from the seeded position.
	pc.observeFetch(kafkaFetch("test-topic", 3, 52, 50, 51))
	requireKafkaLag(t, registry, 2)

	pc.processRecords([]*kgo.Record{
		{Topic: "test-topic", Partition: 3, Offset: 50},
		{Topic: "test-topic", Partition: 3, Offset: 51},
	})
	requireKafkaLag(t, registry, 0)
}

func TestKafkaPartitionLagMetricRegistration(t *testing.T) {
	registry := newLagTestRegistry(t)
	cl := newLagTestClient(t)
	_, pc := newLagTestConsumer(t, cl, &lagTestDispatcher{})
	pc.observeFetch(kafkaFetch("test-topic", 3, 100, 90))

	families, err := registry.Gather()
	require.NoError(t, err)
	var found bool
	for _, f := range families {
		if f.GetName() != kafkaPartitionLagMetricName {
			continue
		}
		found = true
		require.Equal(t, "GAUGE", f.GetType().String())
		require.Contains(t, f.GetHelp(), "Kafka consumer partition")
		require.Len(t, f.GetMetric(), 1)
		var labelNames []string
		for _, label := range f.GetMetric()[0].GetLabel() {
			labelNames = append(labelNames, label.GetName())
		}
		// Prometheus sorts labels by name in gathered output.
		require.Equal(t, []string{"consumer_name", "partition", "topic"}, labelNames)
	}
	require.True(t, found, "metric %s must be registered", kafkaPartitionLagMetricName)
}

func TestKafkaConsumersDropLagOnRevoke(t *testing.T) {
	registry := newLagTestRegistry(t)
	cl := newLagTestClient(t)
	consumer, pc := newLagTestConsumer(t, cl, &lagTestDispatcher{})
	otherCtx, otherCancel := context.WithCancel(context.Background())
	t.Cleanup(otherCancel)
	other := newPartitionConsumer(otherCtx, otherCancel, consumer, cl, "test-topic", 4)
	consumer.consumers[topicPartition{"test-topic", 3}] = pc
	consumer.consumers[topicPartition{"test-topic", 4}] = other
	go pc.consume()
	go other.consume()

	pc.observeFetch(kafkaFetch("test-topic", 3, 100, 90))
	other.observeFetch(kafkaFetch("test-topic", 4, 200, 190))
	requireKafkaLag(t, registry, 10)
	_, ok := kafkaLagValue(t, registry, "test", "test-topic", 4)
	require.True(t, ok)

	// A rebalance revokes both partitions: the series must not outlive them.
	consumer.killConsumers(map[string][]int32{"test-topic": {3, 4}})

	require.Empty(t, consumer.consumers)
	_, ok = kafkaLagValue(t, registry, "test", "test-topic", 3)
	require.False(t, ok, "revoked partition must not keep its lag series")
	_, ok = kafkaLagValue(t, registry, "test", "test-topic", 4)
	require.False(t, ok, "revoked partition must not keep its lag series")
}
