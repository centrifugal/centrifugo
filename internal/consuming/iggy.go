package consuming

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/api"
	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/centrifugal/centrifugo/v6/internal/logging"
	"github.com/centrifugal/centrifugo/v6/internal/metrics"

	iggyclient "github.com/apache/iggy/foreign/go/client"
	"github.com/apache/iggy/foreign/go/client/reader"
	iggcon "github.com/apache/iggy/foreign/go/contracts"
	ierror "github.com/apache/iggy/foreign/go/errors"
)

type IggyConsumerConfig = configtypes.IggyConsumerConfig

const (
	iggySetupTimeout = 10 * time.Second
	// iggyCommitInterval is how often offsets of handled messages are stored.
	// They are also stored on shutdown and before a rebalance.
	iggyCommitInterval = time.Second
	// iggyBackoffReset is the minimum duration a reader must work before its
	// end resets the recreation backoff.
	iggyBackoffReset = 30 * time.Second
)

// IggyConsumer consumes messages from topics of an Apache Iggy stream.
// Messages of one topic are handled one after another. The offset of a message
// is stored after it was handled, so the delivery is at least once.
type IggyConsumer struct {
	config     IggyConsumerConfig
	dispatcher Dispatcher
	common     *consumerCommon
	topics     []*iggyTopic
	drain      *drain
}

// iggyTopic has a client of its own, since a client is one group member.
type iggyTopic struct {
	name    string
	client  iggcon.Client
	stream  iggcon.Identifier
	topic   iggcon.Identifier
	groupID iggcon.Identifier
}

// NewIggyConsumer connects to Iggy and creates the consumer group in each
// topic where it is missing. It fails when a topic does not exist.
func NewIggyConsumer(
	cfg IggyConsumerConfig,
	dispatcher Dispatcher,
	common *consumerCommon,
) (*IggyConsumer, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	c := &IggyConsumer{
		config:     cfg,
		dispatcher: dispatcher,
		common:     common,
		drain:      newDrain(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), iggySetupTimeout)
	defer cancel()
	for _, name := range cfg.Topics {
		topic, err := c.connectTopic(ctx, name)
		if err != nil {
			c.closeClients()
			return nil, err
		}
		c.topics = append(c.topics, topic)
	}
	return c, nil
}

func (c *IggyConsumer) connectTopic(ctx context.Context, name string) (*iggyTopic, error) {
	t := &iggyTopic{name: name}
	var err error
	if t.stream, err = iggcon.NewIdentifier(c.config.Stream); err != nil {
		return nil, fmt.Errorf("invalid stream %q: %w", c.config.Stream, err)
	}
	if t.topic, err = iggcon.NewIdentifier(name); err != nil {
		return nil, fmt.Errorf("invalid topic %q: %w", name, err)
	}
	if t.groupID, err = iggcon.NewIdentifier(c.config.ConsumerGroup); err != nil {
		return nil, fmt.Errorf("invalid consumer_group %q: %w", c.config.ConsumerGroup, err)
	}
	tcpOptions, err := iggyclient.ParseConnectionString(c.config.ConnectionString)
	if err != nil {
		return nil, fmt.Errorf("invalid connection_string: %w", err)
	}
	if t.client, err = iggyclient.NewIggyClient(iggyclient.WithTcp(tcpOptions...)); err != nil {
		return nil, fmt.Errorf("failed to create Iggy client: %w", err)
	}
	if err = t.client.Connect(ctx); err != nil {
		_ = t.client.Close()
		return nil, fmt.Errorf("failed to connect to Iggy: %w", err)
	}
	if err = c.ensureGroup(ctx, t); err != nil {
		_ = t.client.Close()
		return nil, err
	}
	return t, nil
}

func (c *IggyConsumer) ensureGroup(ctx context.Context, t *iggyTopic) error {
	if _, err := t.client.GetTopic(ctx, t.stream, t.topic); err != nil {
		return fmt.Errorf("failed to get topic %q of stream %q: %w", t.name, c.config.Stream, err)
	}
	if _, err := t.client.GetConsumerGroup(ctx, t.stream, t.topic, t.groupID); err == nil {
		return nil
	}
	_, err := t.client.CreateConsumerGroup(ctx, t.stream, t.topic, c.config.ConsumerGroup)
	// The client keeps an operation with an unknown outcome until it is resolved.
	var uncertain ierror.OperationUncertain
	if errors.As(err, &uncertain) {
		if err = t.client.ResolveOperation(ctx, uncertain.OperationID); err != nil {
			_ = t.client.AbandonOperation(ctx, uncertain.OperationID)
		}
	}
	if err != nil && !errors.Is(err, ierror.ErrConsumerGroupNameAlreadyExists) {
		return fmt.Errorf("failed to create consumer group in topic %q: %w", t.name, err)
	}
	return nil
}

// Run consumes the topics until ctx is cancelled.
func (c *IggyConsumer) Run(ctx context.Context) error {
	finish, ok := c.drain.runStarted()
	if !ok {
		return ctx.Err()
	}
	defer finish()
	var wg sync.WaitGroup
	for _, t := range c.topics {
		wg.Go(func() { c.runTopic(ctx, t) })
	}
	wg.Wait()
	return ctx.Err()
}

// Close waits until ctx is done for Run to return after the message in flight
// was handled and its offset stored, then closes the connections. It may be
// called more than once.
func (c *IggyConsumer) Close(ctx context.Context) error {
	_, err := c.drain.wait(ctx)
	c.closeClients()
	return err
}

func (c *IggyConsumer) closeClients() {
	for _, t := range c.topics {
		_ = t.client.Close()
	}
}

// runTopic reads a topic, and starts a new reader when one cannot go on, for
// example because the topic was deleted and created again.
func (c *IggyConsumer) runTopic(ctx context.Context, t *iggyTopic) {
	retries := 0
	var backoffDuration time.Duration
	for {
		startedAt := time.Now()
		err := c.consumeTopic(ctx, t)
		if ctx.Err() != nil {
			return
		}
		if time.Since(startedAt) > iggyBackoffReset {
			retries = 0
			backoffDuration = 0
		}
		backoffDuration = getNextBackoffDuration(backoffDuration, retries)
		retries++
		metrics.ConsumerErrorsTotal.WithLabelValues(c.common.name).Inc()
		c.common.log.Error().Err(err).Str("topic", t.name).Str("delay", backoffDuration.String()).
			Msg("error consuming topic, starting a new reader")
		if !sleepContext(ctx, backoffDuration) {
			return
		}
	}
}

func (c *IggyConsumer) consumeTopic(ctx context.Context, t *iggyTopic) error {
	setupCtx, cancel := context.WithTimeout(ctx, iggySetupTimeout)
	defer cancel()
	if err := c.ensureGroup(setupCtx, t); err != nil {
		return err
	}
	options := iggcon.WaitPollOptions(time.Second)
	options.Commit = iggcon.AutoCommitPolicy(iggcon.AutoCommit{
		Interval: iggyCommitInterval,
		After:    iggcon.CommitAfterMarked,
	})
	// A partition without a stored offset starts from its first message.
	consumer, err := reader.NewIggyConsumer(
		setupCtx, t.client, t.stream, t.topic, iggcon.NewGroupConsumer(t.groupID),
		reader.WithPollOptions(options),
	)
	if err != nil {
		return fmt.Errorf("failed to start reader: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(c.drain.ctx, iggySetupTimeout)
		defer cancel()
		if err := consumer.Shutdown(shutdownCtx); err != nil {
			c.common.log.Warn().Err(err).Str("topic", t.name).Msg("error closing reader")
		}
	}()
	for {
		msg, err := consumer.Next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err = c.handleReadError(ctx, t, consumer, err); err != nil {
				return err
			}
			continue
		}
		if !c.handleMessage(ctx, t, msg) {
			return ctx.Err()
		}
		if err := consumer.Mark(msg.Checkpoint); err != nil {
			// The partition was reassigned: its new owner handles the message again.
			c.common.log.Debug().Err(err).Str("topic", t.name).Uint32("partition", msg.PartitionID).
				Msg("offset not stored")
		}
	}
}

// handleReadError returns an error when a new reader is required.
func (c *IggyConsumer) handleReadError(
	ctx context.Context, t *iggyTopic, consumer *reader.IggyConsumer, err error,
) error {
	var readErr *reader.ReadError
	if !errors.As(err, &readErr) {
		return err
	}
	if readErr.PartitionID != nil && readErr.Skip != nil {
		metrics.ConsumerErrorsTotal.WithLabelValues(c.common.name).Inc()
		c.common.log.Error().Err(err).Str("topic", t.name).Uint32("partition", *readErr.PartitionID).
			Msg("message can't be decoded, skipping message")
		return consumer.Seek(ctx, *readErr.PartitionID, *readErr.Skip)
	}
	if readErr.PartitionID != nil || iggyResourceNotFound(err) {
		return err
	}
	c.common.log.Warn().Err(err).Str("topic", t.name).Msg("error reading topic, retrying")
	return nil
}

func iggyResourceNotFound(err error) bool {
	return errors.Is(err, ierror.ErrStreamIdNotFound) || errors.Is(err, ierror.ErrStreamNameNotFound) ||
		errors.Is(err, ierror.ErrTopicIdNotFound) || errors.Is(err, ierror.ErrTopicNameNotFound) ||
		errors.Is(err, ierror.ErrConsumerGroupIdNotFound) || errors.Is(err, ierror.ErrConsumerGroupNameNotFound)
}

// handleMessage retries until the message is processed. It returns false when
// ctx was cancelled first, which leaves the message for the next reader.
func (c *IggyConsumer) handleMessage(ctx context.Context, t *iggyTopic, msg reader.ReceivedMessage) bool {
	if logging.Enabled(logging.DebugLevel) {
		c.common.log.Debug().Str("topic", t.name).Uint32("partition", msg.PartitionID).
			Uint64("offset", msg.Checkpoint.Offset()).Msg("received message from topic")
	}
	retries := 0
	var backoffDuration time.Duration
	for {
		// The drain context lets a message in flight finish on shutdown.
		err := c.processMessage(c.drain.ctx, msg.Message)
		if err == nil {
			metrics.ConsumerProcessedTotal.WithLabelValues(c.common.name).Inc()
			return true
		}
		backoffDuration = getNextBackoffDuration(backoffDuration, retries)
		retries++
		metrics.ConsumerErrorsTotal.WithLabelValues(c.common.name).Inc()
		c.common.log.Error().Err(err).Str("topic", t.name).Uint32("partition", msg.PartitionID).
			Uint64("offset", msg.Checkpoint.Offset()).Str("delay", backoffDuration.String()).
			Msg("error processing message, retrying")
		if !sleepContext(ctx, backoffDuration) {
			return false
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (c *IggyConsumer) processMessage(ctx context.Context, msg iggcon.IggyMessage) error {
	headers, err := iggyHeaders(msg)
	if err != nil {
		c.common.log.Error().Err(err).Msg("error reading headers, skipping message")
		return nil
	}
	if !c.config.PublicationDataMode.Enabled {
		return c.dispatcher.DispatchCommand(ctx, headers[c.config.MethodHeader], msg.Payload)
	}
	mode := c.config.PublicationDataMode
	channels := strings.Split(headers[mode.ChannelsHeader], ",")
	if len(channels) == 1 && channels[0] == "" {
		c.common.log.Info().Msg("no channels found, skipping message")
		return nil
	}
	var delta bool
	if value := headers[mode.DeltaHeader]; value != "" {
		if delta, err = strconv.ParseBool(value); err != nil {
			c.common.log.Error().Err(err).Msg("error parsing delta header, skipping message")
			return nil
		}
	}
	var version uint64
	if value := headers[mode.VersionHeader]; value != "" {
		if version, err = strconv.ParseUint(value, 10, 64); err != nil {
			c.common.log.Error().Err(err).Msg("error parsing version header, skipping message")
			return nil
		}
	}
	return c.dispatcher.DispatchPublication(ctx, channels, api.ConsumedPublication{
		Data:           msg.Payload,
		IdempotencyKey: headers[mode.IdempotencyKeyHeader],
		Delta:          delta,
		Tags:           publicationTagsFromIggyHeaders(headers, mode.TagsHeaderPrefix),
		Version:        version,
		VersionEpoch:   headers[mode.VersionEpochHeader],
	})
}

func publicationTagsFromIggyHeaders(headers map[string]string, prefix string) map[string]string {
	var tags map[string]string
	if prefix == "" {
		return tags
	}
	for key, value := range headers {
		if strings.HasPrefix(key, prefix) {
			if tags == nil {
				tags = make(map[string]string)
			}
			tags[strings.TrimPrefix(key, prefix)] = value
		}
	}
	return tags
}

func iggyHeaders(msg iggcon.IggyMessage) (map[string]string, error) {
	if len(msg.UserHeaders) == 0 {
		return nil, nil
	}
	entries, err := iggcon.DeserializeHeaders(msg.UserHeaders)
	if err != nil {
		return nil, err
	}
	headers := make(map[string]string, len(entries))
	for _, entry := range entries {
		headers[string(entry.Key.Value)] = iggyHeaderString(entry.Value)
	}
	return headers, nil
}

// iggyHeaderString formats a header value, which is typed in Iggy, so that a
// producer may send ex. the version as a uint64 and the delta flag as a bool.
func iggyHeaderString(value iggcon.HeaderValue) string {
	data := value.Value
	switch {
	case value.Kind == iggcon.Bool && len(data) == 1:
		return strconv.FormatBool(data[0] != 0)
	case value.Kind == iggcon.Uint8 && len(data) == 1:
		return strconv.FormatUint(uint64(data[0]), 10)
	case value.Kind == iggcon.Uint16 && len(data) == 2:
		return strconv.FormatUint(uint64(binary.LittleEndian.Uint16(data)), 10)
	case value.Kind == iggcon.Uint32 && len(data) == 4:
		return strconv.FormatUint(uint64(binary.LittleEndian.Uint32(data)), 10)
	case value.Kind == iggcon.Uint64 && len(data) == 8:
		return strconv.FormatUint(binary.LittleEndian.Uint64(data), 10)
	case value.Kind == iggcon.Int8 && len(data) == 1:
		return strconv.FormatInt(int64(int8(data[0])), 10)
	case value.Kind == iggcon.Int16 && len(data) == 2:
		return strconv.FormatInt(int64(int16(binary.LittleEndian.Uint16(data))), 10)
	case value.Kind == iggcon.Int32 && len(data) == 4:
		return strconv.FormatInt(int64(int32(binary.LittleEndian.Uint32(data))), 10)
	case value.Kind == iggcon.Int64 && len(data) == 8:
		return strconv.FormatInt(int64(binary.LittleEndian.Uint64(data)), 10)
	default:
		return string(data)
	}
}
